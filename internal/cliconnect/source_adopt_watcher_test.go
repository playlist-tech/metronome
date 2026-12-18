package cliconnect_test

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/cli"
	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
)

func TestSourceAdoptRefusesAWatcherSourceThatRepliesWithFindings(t *testing.T) {
	t.Setenv("GORACE", "atexit_sleep_ms=0")
	dir := t.TempDir()
	db, config := filepath.Join(dir, "test.db"), filepath.Join(dir, "config.json")
	report := `{"findings":[{"summary":"timeouts rose","attributes":{"fingerprint":"E1"}}]}`
	data := map[string]any{
		"version": 1, "actor": "owner", "operators": []string{"owner"},
		"commands":    []any{map[string]any{"name": "watch", "kind": "intake", "command": []string{"printf", "%s", report}}},
		"workstreams": []any{map[string]any{"name": "default", "owners": []string{"owner"}}},
	}
	client, _, _ := clienv.StartStoredLoopService(t, db, config, data, cli.Deps{Self: []string{os.Args[0], "metronome"}})
	notionPost(t, client, "/v1/backlog/sync", api.BacklogRequest{Items: []flow.BacklogItem{{Ref: "example-1", Title: "Adopt me", Owner: "owner"}}})
	clienv.RunLoopCLI(t, client, 0, "source", "add", "default", "checkout-watch", "--command", "watch", "--every", "1h",
		"--watch-component", "checkout", "--watch-dedupe-key", "fingerprint", "--watch-owner", "owner")
	clienv.RunLoopCLI(t, client, 0, "source", "add", "default", "plain", "--command", "watch", "--every", "1h")
	events := func() []flow.Event { return notionGet[[]flow.Event](t, client, "/v1/events") }
	clienv.WaitFor(t, func() bool {
		polled := 0
		for _, loop := range clienv.ConfigLoops(notionGet[api.Board](t, client, "/v1/board")) {
			if (loop.Target == "checkout-watch" || loop.Target == "plain") && !loop.Running && !loop.LastRunAt.IsZero() {
				polled++
			}
		}
		return polled == 2
	})
	before := events()

	for _, args := range [][]string{{"example-1"}, {"--dry-run", "example-1"}} {
		out := clienv.RunLoopCLI(t, client, 1, append([]string{"source", "adopt", "default", "checkout-watch"}, args...)...)
		if !strings.Contains(out, `source "checkout-watch" is a watcher`) {
			t.Fatalf("watcher adoption was not refused clearly: %s", out)
		}
	}
	if out := clienv.RunLoopCLI(t, client, 1, "source", "adopt", "default", "plain", "example-1"); !strings.Contains(out, `source query did not return item "example-1"`) {
		t.Fatalf("findings-only reply was not read as an empty item list: %s", out)
	}
	if after := events(); !reflect.DeepEqual(before, after) {
		t.Fatalf("refused adoption wrote events: %d -> %d", len(before), len(after))
	}
}
