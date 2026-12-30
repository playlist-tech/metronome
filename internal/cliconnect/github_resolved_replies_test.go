package cliconnect_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
)

func TestWorkstreamResolvedRepliesCLI(t *testing.T) {
	env := clienv.NewEnv(t)
	shown := func(want, source string) {
		t.Helper()
		if text := env.OK("operator", "workstream", "show", "default"); !strings.Contains(text, "Resolved replies: "+want+" ("+source+")\n") {
			t.Fatal(text)
		}
		var view flow.WorkstreamView
		if err := json.Unmarshal([]byte(env.OK("operator", "workstream", "show", "default", "--json")), &view); err != nil ||
			view.Review.ResolvedRepliesMode() != want || view.Sources["review.resolved_replies"] != source {
			t.Fatalf("show --json: %v %q %q", err, view.Review.ResolvedReplies, view.Sources["review.resolved_replies"])
		}
		var views []flow.WorkstreamView
		if err := json.Unmarshal([]byte(env.OK("operator", "workstream", "list", "--json")), &views); err != nil || len(views) != 1 ||
			views[0].Review.ResolvedRepliesMode() != want || views[0].Sources["review.resolved_replies"] != source {
			t.Fatalf("list --json: %v %+v", err, views)
		}
	}
	shown(flow.ResolvedRepliesIgnore, flow.SettingSourceBuiltIn)
	if text := env.OK("operator", "workstream", "list"); strings.Contains(text, "resolved-replies:") {
		t.Fatalf("the ignore default is listed: %s", text)
	}
	for _, mode := range []string{flow.ResolvedRepliesPoller, flow.ResolvedRepliesAny} {
		env.OK("operator", "workstream", "set", "default", "--resolved-replies", mode)
		if text := env.OK("operator", "workstream", "list"); !strings.Contains(text, "resolved-replies:"+mode) {
			t.Fatal(text)
		}
		shown(mode, flow.SettingSourceWorkstream)
	}
	if out, code := env.Run("operator", "workstream", "set", "default", "--resolved-replies", "always"); code == 0 || !strings.Contains(out, "resolved_replies must be ignore, poller or any") {
		t.Fatalf("an unknown resolved-replies value was accepted: %d %s", code, out)
	}
	shown(flow.ResolvedRepliesAny, flow.SettingSourceWorkstream)
	env.OK("operator", "workstream", "set", "default", "--inherit", "review.resolved_replies")
	shown(flow.ResolvedRepliesIgnore, flow.SettingSourceBuiltIn)
	if out, _ := env.Run("operator", "help"); !strings.Contains(out, "--resolved-replies ignore|poller|any") {
		t.Fatal(out)
	}
}
