package cliserve_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/cli"
	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/supervise"
)

func TestServeMarksOnlyWatcherSourcesAsWatchersInLoopHealth(t *testing.T) {
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	dir := t.TempDir()
	db, config := filepath.Join(dir, "test.db"), filepath.Join(dir, "config.json")
	data := map[string]any{
		"version": 1, "actor": "owner", "operators": []string{"owner"},
		"commands":    []any{map[string]any{"name": "feed", "kind": "intake", "command": []string{"printf", "%s", `{"items":[]}`}}},
		"workstreams": []any{map[string]any{"name": "default", "owners": []string{"owner"}}},
	}
	client, _, _ := clienv.StartStoredLoopService(t, db, config, data, cli.Deps{Self: []string{os.Args[0], "metronome"}})
	clienv.RunLoopCLI(t, client, 0, "source", "add", "default", "tracker", "--command", "feed", "--every", "1h")
	clienv.RunLoopCLI(t, client, 0, "source", "add", "default", "checkout-watch", "--command", "feed", "--every", "1h",
		"--watch-component", "checkout", "--watch-dedupe-key", "fingerprint", "--watch-owner", "owner")
	clienv.WaitFor(t, func() bool {
		var board api.Board
		if err := client.Get(t.Context(), "/v1/board", &board); err != nil {
			t.Fatal(err)
		}
		watchers := map[string]bool{}
		for _, loop := range clienv.ConfigLoops(board) {
			if loop.Kind == "intake" && loop.Workstream == "default" {
				watchers[loop.Target] = loop.Watcher
			}
		}
		return len(watchers) == 2 && watchers["checkout-watch"] && !watchers["tracker"]
	})
}

func TestServeRunsAStoredWatcherIntoBacklog(t *testing.T) {
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	dir := t.TempDir()
	db, config := filepath.Join(dir, "test.db"), filepath.Join(dir, "config.json")
	report := `{"findings":[{"summary":"timeouts rose","attributes":{"fingerprint":"E1"},"evidence":["https://example.com/graphs/1"]}]}`
	data := map[string]any{
		"version": 1, "actor": "owner", "operators": []string{"owner"},
		"commands":    []any{map[string]any{"name": "watch", "kind": "intake", "command": []string{"printf", "%s", report}}},
		"workstreams": []any{map[string]any{"name": "default", "owners": []string{"owner"}}},
	}
	client, log, _ := clienv.StartStoredLoopService(t, db, config, data, cli.Deps{Self: []string{os.Args[0], "metronome"}})
	clienv.RunLoopCLI(t, client, 2, "source", "add", "default", "checkout-watch", "--command", "watch", "--watch-component", "checkout")
	clienv.RunLoopCLI(t, client, 0, "source", "add", "default", "checkout-watch", "--command", "watch", "--every", "50ms",
		"--watch-component", "checkout", "--watch-dedupe-key", "fingerprint", "--watch-owner", "owner", "--watch-window", "1h", "--watch-rate-limit", "2")
	clienv.WaitFor(t, func() bool {
		var board api.Board
		if err := client.Get(t.Context(), "/v1/board", &board); err != nil {
			t.Fatal(err)
		}
		if len(board.Items) > 1 {
			t.Fatalf("findings with one dedupe key opened %d items: %s", len(board.Items), log.String())
		}
		if len(board.Items) == 0 || board.Items[0].Watch == nil {
			return false
		}
		w := board.Items[0].Watch
		if len(w.Findings) > 0 && len(w.Findings[0].Evidence) > 0 {
			t.Fatalf("board carried finding evidence: %+v", w.Findings[0])
		}
		if w.Key != "E1" || w.Count != 2 || len(w.Findings) != 2 || w.Dropped == 0 {
			return false
		}
		var full api.Board
		if err := client.Get(t.Context(), "/v1/board?findings=full", &full); err != nil {
			t.Fatal(err)
		}
		return len(full.Items) == 1 && full.Items[0].Watch != nil && full.Items[0].Watch.Findings[0].Evidence[0] == "https://example.com/graphs/1"
	})
}

func TestServeNotifiesThroughRegisteredNotifiersAndRecordsFailuresOnHealth(t *testing.T) {
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	dir := t.TempDir()
	db, config, sent := filepath.Join(dir, "test.db"), filepath.Join(dir, "config.json"), filepath.Join(dir, "sent.jsonl")
	report := `{"findings":[{"summary":"timeouts rose","tier":2,"attributes":{"fingerprint":"E1"}},{"summary":"error rate rose","attributes":{"fingerprint":"E2"}}]}`
	data := map[string]any{
		"version": 1, "actor": "owner", "operators": []string{"owner"}, "board_url": "https://board.example.com",
		"commands": []any{
			map[string]any{"name": "watch", "kind": "intake", "command": []string{"printf", "%s", report}},
			map[string]any{"name": "chat", "kind": "notify", "command": []string{"sh", "-c", `cat >> "$0"; echo >> "$0"`, sent}},
			map[string]any{"name": "broken", "kind": "notify", "command": []string{"sh", "-c", "exit 3"}},
		},
		"workstreams": []any{map[string]any{"name": "default", "owners": []string{"owner"}}},
	}
	client, log, _ := clienv.StartStoredLoopService(t, db, config, data, cli.Deps{Self: []string{os.Args[0], "metronome"}})
	clienv.RunLoopCLI(t, client, 1, "source", "add", "default", "checkout-watch", "--command", "watch", "--every", "50ms",
		"--watch-component", "checkout", "--watch-dedupe-key", "fingerprint", "--watch-owner", "owner", "--watch-notify", "missing=#checkout")
	clienv.RunLoopCLI(t, client, 0, "source", "add", "default", "checkout-watch", "--command", "watch", "--every", "50ms",
		"--watch-component", "checkout", "--watch-dedupe-key", "fingerprint", "--watch-owner", "owner", "--watch-window", "1h",
		"--watch-notify", "chat=#checkout", "--watch-notify", "broken=team-oncall@both")
	var watcher supervise.LoopStatus
	clienv.WaitFor(t, func() bool {
		var board api.Board
		if err := client.Get(t.Context(), "/v1/board", &board); err != nil {
			t.Fatal(err)
		}
		for _, loop := range clienv.ConfigLoops(board) {
			if loop.Watcher && loop.Target == "checkout-watch" {
				watcher = loop
			}
		}
		return len(board.Items) == 2 && watcher.Notices != nil && watcher.Notices.Sent == 2 && watcher.Notices.Failed == 2 && watcher.Summary != ""
	})
	if watcher.State == "failing" || watcher.Notices.LastError != "notifier broken for team-oncall: exited 3" {
		t.Fatalf("watcher health = %+v: %s", watcher, log.String())
	}
	want := []flow.NotifyTarget{
		{Notifier: "chat", Destination: "#checkout", On: []flow.NotifyTrigger{flow.NotifyNewCluster}},
		{Notifier: "broken", Destination: "team-oncall", On: []flow.NotifyTrigger{flow.NotifyNewCluster, flow.NotifyEscalation}},
	}
	if !reflect.DeepEqual(watcher.Notify, want) {
		t.Fatalf("health notify targets = %+v", watcher.Notify)
	}
	body, err := os.ReadFile(sent)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(body)), "\n")
	if len(lines) != 2 {
		t.Fatalf("chat notifier got %d notifications: %s", len(lines), body)
	}
	var first map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &first); err != nil {
		t.Fatal(err)
	}
	if first["component"] != "checkout" || first["title"] != "timeouts rose" || first["tier"] != float64(2) || first["item_id"] != "I1" ||
		first["opened_item"] != true || first["link"] != "https://board.example.com/items/I1" || first["destination"] != "#checkout" || first["watcher"] != "checkout-watch" {
		t.Fatalf("notification = %s", lines[0])
	}
}

func TestServeHoldsNotifyTargetsToTheOperatorDestinationPatternAndKeepsDefaultsOnNoNotifyFalse(t *testing.T) {
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	dir := t.TempDir()
	db, config := filepath.Join(dir, "test.db"), filepath.Join(dir, "config.json")
	data := map[string]any{
		"version": 1, "actor": "owner", "operators": []string{"owner"},
		"commands": []any{
			map[string]any{"name": "feed", "kind": "intake", "command": []string{"printf", "%s", `{"findings":[]}`}},
			map[string]any{"name": "chat", "kind": "notify", "command": []string{"true"}, "destination_pattern": "#checkout(-[a-z]+)?"},
		},
		"workstreams": []any{map[string]any{"name": "default", "owners": []string{"owner"}}},
	}
	client, _, _ := clienv.StartStoredLoopService(t, db, config, data, cli.Deps{Self: []string{os.Args[0], "metronome"}})
	defaults := func() []flow.NotifyTarget {
		t.Helper()
		var board api.Board
		if err := client.Get(t.Context(), "/v1/board", &board); err != nil {
			t.Fatal(err)
		}
		for _, ws := range board.Workstreams {
			if ws.Name == "default" {
				return ws.Notify
			}
		}
		t.Fatal("no default workstream")
		return nil
	}
	if out := clienv.RunLoopCLI(t, client, 1, "workstream", "set", "default", "--notify", "chat=#payments-oncall"); !strings.Contains(out, "does not accept destination") {
		t.Fatalf("destination outside the pattern: %s", out)
	}
	clienv.RunLoopCLI(t, client, 1, "source", "add", "default", "checkout-watch", "--command", "feed", "--every", "1h",
		"--watch-component", "checkout", "--watch-dedupe-key", "fingerprint", "--watch-owner", "owner", "--watch-notify", "chat=https://example.com/hook")
	clienv.RunLoopCLI(t, client, 0, "workstream", "set", "default", "--notify", "chat=#checkout-oncall")
	want := []flow.NotifyTarget{{Notifier: "chat", Destination: "#checkout-oncall", On: []flow.NotifyTrigger{flow.NotifyNewCluster}}}
	if got := defaults(); !reflect.DeepEqual(got, want) {
		t.Fatalf("defaults = %+v", got)
	}
	clienv.RunLoopCLI(t, client, 0, "workstream", "set", "default", "--no-notify=false")
	if got := defaults(); !reflect.DeepEqual(got, want) {
		t.Fatalf("--no-notify=false changed defaults to %+v", got)
	}
	clienv.RunLoopCLI(t, client, 0, "workstream", "set", "default", "--no-notify=true")
	if got := defaults(); len(got) != 0 {
		t.Fatalf("--no-notify=true left defaults %+v", got)
	}
}

func TestServeRefusesCredentialShapedNotifyDestinationsLikeSourceParams(t *testing.T) {
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	const secretName, secret = "EXAMPLE_HOOK_SECRET", "example-hook-secret-4821"
	clienv.ServeSecretFile(t, secretName, secret)
	dir := t.TempDir()
	db, config, sent := filepath.Join(dir, "test.db"), filepath.Join(dir, "config.json"), filepath.Join(dir, "sent.jsonl")
	report := `{"findings":[{"summary":"timeouts rose","attributes":{"fingerprint":"E1"}}]}`
	data := map[string]any{
		"version": 1, "actor": "owner", "operators": []string{"owner"},
		"commands": []any{
			map[string]any{"name": "feed", "kind": "intake", "command": []string{"printf", "%s", report}, "params": []any{map[string]any{"name": "set", "pattern": ".+"}}},
			map[string]any{"name": "hook", "kind": "notify", "command": []string{"sh", "-c", `cat >> "$0"; echo >> "$0"`, sent}},
		},
		"workstreams": []any{map[string]any{"name": "default", "owners": []string{"owner"}}},
	}
	client, _, stop := clienv.StartStoredLoopService(t, db, config, data, cli.Deps{Self: []string{os.Args[0], "metronome"}}, "--secret-file", secretName)
	watch := []string{"--watch-component", "checkout", "--watch-dedupe-key", "fingerprint", "--watch-owner", "owner"}
	for name, value := range map[string]string{
		"tokenised webhook URL": "https://hooks.example.com/services/ghs_" + strings.Repeat("a", 30),
		"secret-file value":     "https://hooks.example.com/services/" + secret,
	} {
		t.Run(name, func(t *testing.T) {
			out := clienv.RunLoopCLI(t, client, 1, "source", "add", "default", "plain", "--command", "feed", "--every", "1h", "--param", "set="+value)
			if !strings.Contains(out, "invalid parameter set") || strings.Contains(out, value) {
				t.Errorf("source param: %s", out)
			}
			out = clienv.RunLoopCLI(t, client, 1, "workstream", "set", "default", "--notify", "hook="+value)
			if !strings.Contains(out, "notifier hook has an invalid destination") || strings.Contains(out, value) {
				t.Errorf("workstream notify: %s", out)
			}
			out = clienv.RunLoopCLI(t, client, 1, append([]string{"source", "add", "default", "watcher", "--command", "feed", "--every", "1h", "--watch-notify", "hook=" + value}, watch...)...)
			if !strings.Contains(out, "notifier hook has an invalid destination") || strings.Contains(out, value) {
				t.Errorf("watcher notify: %s", out)
			}
		})
	}

	const rotated = "example-rotated-secret-9035"
	stale := "https://hooks.example.com/services/" + rotated
	clienv.RunLoopCLI(t, client, 0, append([]string{"source", "add", "default", "checkout-watch", "--command", "feed", "--every", "50ms", "--param", "set=checkout",
		"--watch-notify", "hook=" + stale, "--watch-notify", "hook=#checkout"}, watch...)...)
	stop()

	clienv.ServeSecretFile(t, "EXAMPLE_ROTATED_SECRET", rotated)
	client, log, _ := clienv.StartStoredLoopService(t, db, config, data, cli.Deps{Self: []string{os.Args[0], "metronome"}},
		"--secret-file", secretName, "--secret-file", "EXAMPLE_ROTATED_SECRET")
	var watcher supervise.LoopStatus
	clienv.WaitFor(t, func() bool {
		var board api.Board
		if err := client.Get(t.Context(), "/v1/board", &board); err != nil {
			t.Fatal(err)
		}
		for _, loop := range clienv.ConfigLoops(board) {
			if loop.Watcher && loop.Target == "checkout-watch" {
				watcher = loop
			}
		}
		return watcher.Notices != nil && watcher.Notices.Sent == 1 && watcher.Notices.Failed == 1
	})
	want := []flow.NotifyTarget{{Notifier: "hook", Destination: "#checkout", On: []flow.NotifyTrigger{flow.NotifyNewCluster}}}
	if !reflect.DeepEqual(watcher.Notify, want) {
		t.Fatalf("health notify targets = %+v", watcher.Notify)
	}
	if !strings.Contains(watcher.Notices.LastError, "invalid destination") || strings.Contains(watcher.Notices.LastError, rotated) {
		t.Fatalf("last notify error = %q: %s", watcher.Notices.LastError, log.String())
	}
	body, err := os.ReadFile(sent)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), rotated) || strings.Count(strings.TrimSpace(string(body)), "\n") != 0 {
		t.Fatalf("hook notifier received %s", body)
	}
}

func TestServeLetsOwnersEditWatchersWhoseStoredNotifyTargetsWentStale(t *testing.T) {
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	dir := t.TempDir()
	db, config, sent, report := filepath.Join(dir, "test.db"), filepath.Join(dir, "config.json"), filepath.Join(dir, "sent.jsonl"), filepath.Join(dir, "report.json")
	writeReport := func(body string) {
		t.Helper()
		if err := os.WriteFile(report, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	writeReport(`{"findings":[]}`)
	feed := map[string]any{"name": "feed", "kind": "intake", "command": []string{"cat", report}}
	chat := []string{"sh", "-c", `cat >> "$0"; echo >> "$0"`, sent}
	data := map[string]any{
		"version": 1, "actor": "owner", "operators": []string{"owner"},
		"commands": []any{
			feed,
			map[string]any{"name": "chat", "kind": "notify", "command": chat, "destination_pattern": "#checkout(-[a-z]+)?"},
			map[string]any{"name": "pager", "kind": "notify", "command": []string{"true"}},
		},
		"workstreams": []any{map[string]any{"name": "default", "owners": []string{"owner"}}},
	}
	client, _, stop := clienv.StartStoredLoopService(t, db, config, data, cli.Deps{Self: []string{os.Args[0], "metronome"}})
	clienv.RunLoopCLI(t, client, 0, "workstream", "set", "default", "--notify", "chat=#checkout", "--notify", "chat=#checkout-oncall", "--notify", "pager=team-oncall")
	clienv.RunLoopCLI(t, client, 0, "source", "add", "default", "checkout-watch", "--command", "feed", "--every", "1h",
		"--watch-component", "checkout", "--watch-dedupe-key", "fingerprint", "--watch-owner", "owner")
	stop()

	data["commands"] = []any{
		feed,
		map[string]any{"name": "chat", "kind": "notify", "command": chat, "destination_pattern": "#checkout"},
	}
	client, log, _ := clienv.StartStoredLoopService(t, db, config, data, cli.Deps{Self: []string{os.Args[0], "metronome"}})
	clienv.RunLoopCLI(t, client, 0, "source", "set", "default", "checkout-watch", "--watch-rate-limit", "10")
	clienv.RunLoopCLI(t, client, 0, "source", "set", "default", "checkout-watch", "--every", "50ms")
	clienv.RunLoopCLI(t, client, 1, "source", "set", "default", "checkout-watch", "--watch-notify", "chat=#checkout-oncall")
	out := clienv.RunLoopCLI(t, client, 0, "source", "add", "default", "billing-watch", "--command", "feed", "--every", "1h",
		"--watch-component", "billing", "--watch-dedupe-key", "fingerprint", "--watch-owner", "owner")
	for _, skipped := range []string{"chat=#checkout-oncall", "pager=team-oncall"} {
		if !strings.Contains(out, "note watcher billing-watch skipped workstream default notification target "+skipped) {
			t.Fatalf("source add output does not name skipped default %s: %s", skipped, out)
		}
	}
	if strings.Contains(out, "target chat=#checkout:") {
		t.Fatalf("source add output named a still-valid default: %s", out)
	}

	writeReport(`{"findings":[{"summary":"timeouts rose","attributes":{"fingerprint":"E1"}}]}`)
	var watchers map[string]supervise.LoopStatus
	clienv.WaitFor(t, func() bool {
		var board api.Board
		if err := client.Get(t.Context(), "/v1/board", &board); err != nil {
			t.Fatal(err)
		}
		watchers = map[string]supervise.LoopStatus{}
		for _, loop := range clienv.ConfigLoops(board) {
			if loop.Watcher {
				watchers[loop.Target] = loop
			}
		}
		w := watchers["checkout-watch"]
		return w.Notices != nil && w.Notices.Sent+w.Notices.Failed == 3
	})
	edited, added := watchers["checkout-watch"], watchers["billing-watch"]
	if edited.Notices.Sent != 1 || edited.Notices.Failed != 2 || edited.Notices.LastError != "notifier pager for team-oncall: notifier pager is not registered" {
		t.Fatalf("stale targets on send: %+v: %s", edited.Notices, log.String())
	}
	want := []flow.NotifyTarget{{Notifier: "chat", Destination: "#checkout", On: []flow.NotifyTrigger{flow.NotifyNewCluster}}}
	if !reflect.DeepEqual(added.Notify, want) {
		t.Fatalf("new watcher notify targets = %+v, want %+v", added.Notify, want)
	}
	body, err := os.ReadFile(sent)
	if err != nil {
		t.Fatal(err)
	}
	var edits []string
	for _, line := range strings.Split(strings.TrimSpace(string(body)), "\n") {
		if strings.Contains(line, `"watcher":"checkout-watch"`) {
			edits = append(edits, line)
		}
	}
	if len(edits) != 1 || !strings.Contains(edits[0], `"destination":"#checkout"`) {
		t.Fatalf("chat notifier got for checkout-watch: %s", body)
	}
}

func TestServeWithholdsCredentialDestinationsFromWatcherDefaultSkipNotes(t *testing.T) {
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	const secretName, secret = "EXAMPLE_DEFAULT_SECRET", "Zq7Xv93Kwm4821"
	dir := t.TempDir()
	db, config := filepath.Join(dir, "test.db"), filepath.Join(dir, "config.json")
	feed := map[string]any{"name": "feed", "kind": "intake", "command": []string{"printf", "%s", `{"findings":[]}`}}
	data := map[string]any{
		"version": 1, "actor": "owner", "operators": []string{"owner"},
		"commands": []any{
			feed,
			map[string]any{"name": "chat", "kind": "notify", "command": []string{"true"}, "destination_pattern": "#checkout(-[a-z]+)?"},
			map[string]any{"name": "hook", "kind": "notify", "command": []string{"true"}},
		},
		"workstreams": []any{map[string]any{"name": "default", "owners": []string{"owner"}}},
	}
	client, _, stop := clienv.StartStoredLoopService(t, db, config, data, cli.Deps{Self: []string{os.Args[0], "metronome"}})
	clienv.RunLoopCLI(t, client, 0, "workstream", "set", "default", "--notify", "hook="+secret, "--notify", "chat=#checkout-oncall")
	stop()

	// The destination became a secret the instance holds, and the chat pattern tightened, after both defaults were stored.
	clienv.ServeSecretFile(t, secretName, secret)
	data["commands"] = []any{
		feed,
		map[string]any{"name": "chat", "kind": "notify", "command": []string{"true"}, "destination_pattern": "#checkout"},
		map[string]any{"name": "hook", "kind": "notify", "command": []string{"true"}},
	}
	client, _, _ = clienv.StartStoredLoopService(t, db, config, data, cli.Deps{Self: []string{os.Args[0], "metronome"}}, "--secret-file", secretName)

	assertNote := func(t *testing.T, surface, text string) {
		t.Helper()
		for start := 0; start+4 <= len(secret); start++ {
			for end := start + 4; end <= len(secret); end++ {
				if strings.Contains(text, secret[start:end]) {
					t.Errorf("%s leaks %q of the secret: %s", surface, secret[start:end], text)
				}
			}
		}
		if !strings.Contains(text, "target hook (destination withheld): notifier hook has an invalid destination") {
			t.Errorf("%s does not name the notifier and reason for the secret default: %s", surface, text)
		}
		if !strings.Contains(text, "target chat=#checkout-oncall: ") || !strings.Contains(text, `does not accept destination "#checkout-oncall"`) {
			t.Errorf("%s does not name the destination outside the pattern: %s", surface, text)
		}
	}
	out := clienv.RunLoopCLI(t, client, 0, "source", "add", "default", "cli-watch", "--command", "feed", "--every", "1h",
		"--watch-component", "checkout", "--watch-dedupe-key", "fingerprint", "--watch-owner", "owner")
	assertNote(t, "CLI output", out)

	var result map[string]any
	spec := flow.SourceSpec{Name: "http-watch", Command: "feed", Every: "1h", Watch: &flow.WatchSpec{Component: "billing", DedupeKey: "fingerprint", Owner: "owner"}}
	if err := client.Post(t.Context(), "/v1/workstreams/default/sources", "", spec, &result); err != nil {
		t.Fatal(err)
	}
	raw, ok := result["notes"].([]any)
	if !ok || len(raw) == 0 {
		t.Fatalf("HTTP result has no notes field: %v", result)
	}
	var notes []string
	for _, n := range raw {
		notes = append(notes, n.(string))
	}
	assertNote(t, "HTTP notes", strings.Join(notes, "\n"))
}

func TestServeWithholdsCredentialDestinationsOfRemovedOrRekindedNotifiers(t *testing.T) {
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	const secretName, secret = "EXAMPLE_STALE_NOTIFIER_SECRET", "Hw5Rt82Jqp6170"
	dir := t.TempDir()
	db, config := filepath.Join(dir, "test.db"), filepath.Join(dir, "config.json")
	feed := map[string]any{"name": "feed", "kind": "intake", "command": []string{"printf", "%s", `{"findings":[]}`}}
	data := map[string]any{
		"version": 1, "actor": "owner", "operators": []string{"owner"},
		"commands": []any{
			feed,
			map[string]any{"name": "gone", "kind": "notify", "command": []string{"true"}},
			map[string]any{"name": "relay", "kind": "notify", "command": []string{"true"}},
			map[string]any{"name": "chat", "kind": "notify", "command": []string{"true"}},
		},
		"workstreams": []any{map[string]any{"name": "default", "owners": []string{"owner"}}},
	}
	client, _, stop := clienv.StartStoredLoopService(t, db, config, data, cli.Deps{Self: []string{os.Args[0], "metronome"}})
	clienv.RunLoopCLI(t, client, 0, "workstream", "set", "default", "--notify", "gone="+secret, "--notify", "relay="+secret, "--notify", "chat=#checkout-oncall")
	stop()

	// The destination became an instance secret, gone was removed and relay and chat were re-kinded, after the defaults were stored.
	clienv.ServeSecretFile(t, secretName, secret)
	data["commands"] = []any{
		feed,
		map[string]any{"name": "relay", "kind": "intake", "command": []string{"true"}},
		map[string]any{"name": "chat", "kind": "intake", "command": []string{"true"}},
	}
	client, _, _ = clienv.StartStoredLoopService(t, db, config, data, cli.Deps{Self: []string{os.Args[0], "metronome"}}, "--secret-file", secretName)

	assertNote := func(t *testing.T, surface, text string) {
		t.Helper()
		for start := 0; start+4 <= len(secret); start++ {
			for end := start + 4; end <= len(secret); end++ {
				if strings.Contains(text, secret[start:end]) {
					t.Errorf("%s leaks %q of the secret: %s", surface, secret[start:end], text)
				}
			}
		}
		if !strings.Contains(text, "target gone (destination withheld): notifier gone is not registered") {
			t.Errorf("%s does not withhold the secret default of the removed notifier: %s", surface, text)
		}
		if !strings.Contains(text, "target relay (destination withheld): command relay is not registered for notify") {
			t.Errorf("%s does not withhold the secret default of the re-kinded notifier: %s", surface, text)
		}
		if !strings.Contains(text, "target chat=#checkout-oncall: command chat is not registered for notify") {
			t.Errorf("%s does not name the destination of the re-kinded notifier: %s", surface, text)
		}
	}
	out := clienv.RunLoopCLI(t, client, 0, "source", "add", "default", "cli-watch", "--command", "feed", "--every", "1h",
		"--watch-component", "checkout", "--watch-dedupe-key", "fingerprint", "--watch-owner", "owner")
	assertNote(t, "CLI output", out)

	var result map[string]any
	spec := flow.SourceSpec{Name: "http-watch", Command: "feed", Every: "1h", Watch: &flow.WatchSpec{Component: "billing", DedupeKey: "fingerprint", Owner: "owner"}}
	if err := client.Post(t.Context(), "/v1/workstreams/default/sources", "", spec, &result); err != nil {
		t.Fatal(err)
	}
	raw, ok := result["notes"].([]any)
	if !ok || len(raw) == 0 {
		t.Fatalf("HTTP result has no notes field: %v", result)
	}
	var notes []string
	for _, n := range raw {
		notes = append(notes, n.(string))
	}
	assertNote(t, "HTTP notes", strings.Join(notes, "\n"))
}
