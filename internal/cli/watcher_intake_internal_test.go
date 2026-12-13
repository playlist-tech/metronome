package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/instance"
	"github.com/jystringfellow/metronome/internal/store"
)

func TestWatcherSourceRoundRecordsFindingsAndSeesReactions(t *testing.T) {
	ctx := t.Context()
	registry, err := (instance.Config{Commands: []instance.RegisteredCommand{{Name: "watch", Kind: "intake", Command: []string{"true"}, Actor: "pat"}}}).LoopPolicy(nil)
	if err != nil {
		t.Fatal(err)
	}
	cfg := flow.DefaultConfig()
	cfg.Loops = registry
	cfg.Operators = []string{"pat"}
	engine, err := flow.NewEngine(ctx, cfg, store.NewMemory(), nil)
	if err != nil {
		t.Fatal(err)
	}
	watch := flow.WatchSpec{Component: "checkout", DedupeKey: "fingerprint", Window: "1h", RateLimit: 3, Owner: "pat"}
	if _, err := engine.AddSource(ctx, "pat", "", "default", flow.SourceSpec{Name: "checkout-watch", Command: "watch", Every: "1m", Watch: &watch}); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	local := &app{client: &api.Client{BaseURL: "http://example.com", Actor: "pat", HTTP: api.LocalHTTP(api.Handler(engine))}, out: &output, errOut: &output, now: time.Now}
	dir := t.TempDir()
	findings := filepath.Join(dir, "findings.json")
	snapshot := filepath.Join(dir, "snapshot.json")
	report := `{"findings":[
		{"summary":"timeouts rose","attributes":{"fingerprint":"E1"},"evidence":["https://example.com/graphs/1"]},
		{"summary":"timeouts still high","attributes":{"fingerprint":"E1"}},
		{"summary":"error rate rose","attributes":{"fingerprint":"E2"}},
		{"summary":"timeouts again","attributes":{"fingerprint":"E1"}}]}`
	if err := os.WriteFile(findings, []byte(report), 0o600); err != nil {
		t.Fatal(err)
	}
	command := []string{"sh", "-c", `cp "$METRONOME_ITEMS" "$1" && cat "$2"`, "sh", snapshot, findings}
	if err := local.intakeOnce(ctx, "default", "", "", command, intakeOptions{source: "checkout-watch"}); err != nil {
		t.Fatal(err, output.String())
	}
	engine.View(func(s *flow.State) {
		first, second := s.Items["I1"], s.Items["I2"]
		if first == nil || second == nil || len(first.Watch.Findings) != 2 || first.Watch.Dropped != 1 || len(second.Watch.Findings) != 1 {
			t.Fatalf("items after one round: %+v %+v", first, second)
		}
	})
	if _, err := engine.ReactToFinding(ctx, "pat", "", "I1", "I1.F1", flow.ReactionMute); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(findings, []byte(`{"findings":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := local.intakeOnce(ctx, "default", "", "", command, intakeOptions{source: "checkout-watch"}); err != nil {
		t.Fatal(err, output.String())
	}
	data, err := os.ReadFile(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	var seen intakeSnapshot
	if err := json.Unmarshal(data, &seen); err != nil {
		t.Fatal(err)
	}
	if len(seen.Items) != 2 || seen.Items[0].Watch == nil || len(seen.Items[0].Watch.Findings[0].Reactions) != 1 ||
		seen.Items[0].Watch.Findings[0].Reactions[0].Reaction != flow.ReactionMute || seen.Items[0].Watch.Dropped != 1 {
		t.Fatalf("watcher snapshot = %s", data)
	}

	if err := os.WriteFile(findings, []byte(`{"items":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := local.intakeOnce(ctx, "default", "", "", command, intakeOptions{source: "checkout-watch"}); err == nil || !strings.Contains(err.Error(), "watcher") {
		t.Fatalf("a watcher's backlog snapshot was accepted: %v", err)
	}
}
