package cli_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
)

func TestWorkstreamAIReviewerAliasesFlag(t *testing.T) {
	e := clienv.NewEnv(t)
	check := func(want map[string][]string, source string) {
		t.Helper()
		if view := e.Board().Workstreams[0]; !reflect.DeepEqual(view.Review.AIReviewerAliases, want) || view.Sources["review.ai_reviewer_aliases"] != source {
			t.Fatalf("want %v from %q: %+v", want, source, view)
		}
	}
	check(nil, flow.SettingSourceBuiltIn)
	e.OK("operator", "workstream", "set", "default", "--ai-reviewer-aliases", "Acme-Reviewer[bot]=reviewer-bot, other-login;second=login")
	check(map[string][]string{"acme-reviewer": {"other-login", "reviewer-bot"}, "second": {"login"}}, flow.SettingSourceWorkstream)
	for _, value := range []string{"acme-reviewer", "acme-reviewer=acme-reviewer", "acme-reviewer=", "acme-reviewer=a;acme-reviewer=b", "acme-reviewer=reviewer-bot;second=reviewer-bot", "acme-reviewer=second;second=login"} {
		if out, code := e.Run("operator", "workstream", "set", "default", "--ai-reviewer-aliases", value); code == 0 {
			t.Fatal(value, out)
		}
	}
	e.OK("operator", "workstream", "set", "default", "--ai-reviewer-aliases", "")
	check(nil, flow.SettingSourceWorkstream)
	e.OK("operator", "workstream", "set", "default", "--ai-reviewer-aliases", "acme-reviewer=reviewer-bot")
	e.OK("operator", "workstream", "set", "default", "--inherit", "review.ai_reviewer_aliases")
	check(nil, flow.SettingSourceBuiltIn)
	if out := e.OK("pat", "help"); !strings.Contains(out, "--ai-reviewer-aliases") {
		t.Fatal(out)
	}
}
