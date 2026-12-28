package clirun_test

import (
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
)

func TestOutcomeRecordCommand(t *testing.T) {
	e := clienv.NewEnv(t)
	clienv.SeedRelease(e)
	ref := e.Board().Items[0].DecisionOutcomes[0].Decision
	args := func(extra ...string) []string {
		return append([]string{"outcome", "record", "I1", "--kind", "rolled_back", "--ask", ref.AskID,
			"--revision", strconv.FormatInt(ref.Revision, 10), "--resolution-seq", strconv.FormatInt(ref.ResolutionSeq, 10)}, extra...)
	}
	for _, refused := range []struct {
		as   string
		args []string
		want string
	}{
		{"pat", args(), "--reason is required"},
		{"pat", args("--reason", "   "), "--reason is required"},
		{"pat", []string{"outcome", "record", "I1", "--kind", "rolled_back", "--reason", "why"}, "usage: outcome record"},
		{"pat", []string{"outcome", "record", "I1", "--kind", "undone", "--ask", ref.AskID, "--resolution-seq", strconv.FormatInt(ref.ResolutionSeq, 10), "--reason", "why"}, "unknown outcome kind"},
		{"pat", []string{"outcome", "record", "I1", "--kind", "reverted", "--ask", ref.AskID, "--revision", strconv.FormatInt(ref.Revision, 10), "--resolution-seq", strconv.FormatInt(ref.ResolutionSeq+1, 10), "--reason", "why"}, "no recorded decision"},
		{"outsider", args("--reason", "why"), "only the item owner"},
	} {
		if out, code := e.Run(refused.as, refused.args...); code == 0 || !strings.Contains(out, refused.want) {
			t.Fatalf("metronome %s as %s: exit %d, want %q:\n%s", strings.Join(refused.args, " "), refused.as, code, refused.want, out)
		}
	}
	if links := e.Board().Items[0].OutcomeLinks; len(links) != 0 {
		t.Fatalf("refused records wrote links: %+v", links)
	}
	e.OK("pat", args("--reason", "the rollout was rolled back in production")...)
	item := e.Board().Items[0]
	want := flow.OutcomeLink{Kind: flow.OutcomeRolledBack, Source: flow.OutcomeHandRecorded, Decision: ref, By: "pat", Reason: "the rollout was rolled back in production"}
	if !reflect.DeepEqual(item.OutcomeLinks, []flow.OutcomeLink{want}) {
		t.Fatalf("links = %+v, want %+v", item.OutcomeLinks, want)
	}
	if outcome := item.DecisionOutcomes[0]; outcome.Outcome != flow.OutcomeRecorded || !reflect.DeepEqual(outcome.Links, []flow.OutcomeLink{want}) {
		t.Fatalf("decision outcome = %+v", outcome)
	}
	if help := e.OK("pat", "help"); !strings.Contains(help, "outcome record ITEM --kind KIND") {
		t.Fatal(help)
	}
}
