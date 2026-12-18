package cli_test

import (
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
)

func TestSliceRetryLiftsTheParkedHold(t *testing.T) {
	clock := clienv.NewRunClock()
	e := clienv.NewBriefEnvWithClock(t, clock)
	e.OK("laptop", "next", "--runner", "laptop")
	e.OK("laptop", "ask", "--run", "R1", "--type", "answer", "--question", "CSV or JSON?")
	clock.Advance(flow.DefaultConfig().AskTimeout + 30*time.Minute)
	e.OK("pat", "tick")
	var ask flow.Flag
	for _, f := range e.Board().Flags {
		if f.Ask == flow.AskAnswer {
			ask = f
		}
	}
	if ask.ID == "" || ask.ParkedAt.IsZero() {
		t.Fatal("no parked-held ask")
	}

	for _, test := range []struct {
		name, actor string
		args        []string
		code        int
		message     string
	}{
		{"missing ID", "pat", []string{"slice", "retry", "--reason", "go"}, 2, "argument"},
		{"missing reason", "pat", []string{"slice", "retry", "I1.1"}, 2, "--reason"},
		{"blank reason", "pat", []string{"slice", "retry", "I1.1", "--reason", "  "}, 2, "--reason"},
		{"forbidden", "lee", []string{"slice", "retry", "I1.1", "--reason", "go"}, 1, "only the item owner or an operator"},
		{"multi-line reason", "pat", []string{"slice", "retry", "I1.1", "--reason", "go\nnow"}, 1, "invalid retry reason"},
		{"not held", "pat", []string{"slice", "retry", "I1.2", "--reason", "go"}, 1, "not parked and held"},
	} {
		t.Run(test.name, func(t *testing.T) {
			if out, code := e.Run(test.actor, test.args...); code != test.code || !strings.Contains(out, test.message) {
				t.Fatal(code, out)
			}
		})
	}
	if out, code := e.Run("cloud", "next", "--runner", "cloud", "--slice", "I1.1"); code == 0 || !strings.Contains(out, "I1.1 held: "+ask.ID) {
		t.Fatalf("next while held exited %d:\n%s", code, out)
	}

	if out := e.OK("pat", "slice", "retry", "I1.1", "--reason", "the owner is away; use CSV"); !strings.Contains(out, flow.EvSliceRetried) {
		t.Fatal(out)
	}
	for _, f := range e.Board().Flags {
		if f.ID == ask.ID {
			t.Fatalf("retried ask still open: %+v", f)
		}
	}
	if out := e.OK("cloud", "next", "--runner", "cloud", "--slice", "I1.1"); !strings.Contains(out, "claimed slice I1.1") {
		t.Fatalf("next after the retry:\n%s", out)
	}
}
