package cli_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/cli"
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
	client, _, _ := startStoredLoopService(t, db, config, data, cli.Deps{Self: []string{os.Args[0], "metronome"}})
	runLoopCLI(t, client, 0, "source", "add", "default", "tracker", "--command", "feed", "--every", "1h")
	runLoopCLI(t, client, 0, "source", "add", "default", "checkout-watch", "--command", "feed", "--every", "1h",
		"--watch-component", "checkout", "--watch-dedupe-key", "fingerprint", "--watch-owner", "owner")
	waitFor(t, func() bool {
		var board api.Board
		if err := client.Get(t.Context(), "/v1/board", &board); err != nil {
			t.Fatal(err)
		}
		watchers := map[string]bool{}
		for _, loop := range board.Loops {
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
	client, log, _ := startStoredLoopService(t, db, config, data, cli.Deps{Self: []string{os.Args[0], "metronome"}})
	runLoopCLI(t, client, 2, "source", "add", "default", "checkout-watch", "--command", "watch", "--watch-component", "checkout")
	runLoopCLI(t, client, 0, "source", "add", "default", "checkout-watch", "--command", "watch", "--every", "50ms",
		"--watch-component", "checkout", "--watch-dedupe-key", "fingerprint", "--watch-owner", "owner", "--watch-window", "1h", "--watch-rate-limit", "2")
	waitFor(t, func() bool {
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
