package flow_test

import (
	"encoding/json"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
)

func TestLogWithReworkFromNowIgnoredCommentsReplaysToIdenticalState(t *testing.T) {
	h := newHarness(t, nil)
	h.ok(h.eng.SetReviewSettings(ctx(), "operator", "", "default", flow.PartialReviewSettings{
		TrustedBots: &[]string{"example-bot"}, CICommandPrefixes: &[]string{"/retest"}, NoFindingsPatterns: &[]string{"Nothing to flag"},
	}))
	h.backlog(1)
	h.approvedItem("I1", 1)
	id := h.claim("default").SliceID
	h.toReview(id)
	comments := []flow.ReviewComment{
		{Kind: "conversation", ID: "ci", Author: "pat", Text: "/retest"},
		{Kind: "conversation", ID: "clear", Author: "example-bot[bot]", Text: "Nothing to flag. No issues found."},
	}
	h.ok(h.eng.ReviewRework(ctx(), "github", "older-poller-rework", id, "sha-"+id, "comments", "", comments))
	snapshot := func(eng *flow.Engine) string {
		t.Helper()
		var data []byte
		eng.View(func(s *flow.State) {
			var err error
			if data, err = json.Marshal(struct {
				State       *flow.State
				Workstreams []flow.WorkstreamView
			}{s, s.WorkstreamViews()}); err != nil {
				t.Fatal(err)
			}
		})
		return string(data)
	}
	want := snapshot(h.eng)
	replayed := h.reload()
	if got := snapshot(replayed); got != want {
		t.Fatalf("log with rework recorded from now-ignored comments replayed to a different state:\n got %s\nwant %s", got, want)
	}
	var sl flow.Slice
	replayed.View(func(s *flow.State) { sl = *s.Slices[id] })
	if sl.Status != flow.SliceQueued || !sl.Rework || len(sl.ReviewComments) != 2 || sl.ReviewComments[0].ID != "ci" || sl.ReviewComments[1].ID != "clear" {
		t.Fatalf("replay re-judged recorded review comments: %+v", sl)
	}
}
