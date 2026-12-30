package flow_test

import (
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
)

func TestReopenCapSettingRange(t *testing.T) {
	if flow.DefaultReviewSettings().ReopenCap != 2 {
		t.Fatal("default reopen cap is not 2")
	}
	for _, value := range []int{0, 21, -1} {
		if _, err := (flow.PartialReviewSettings{ReopenCap: &value}).Merge(flow.DefaultReviewSettings()); err == nil {
			t.Fatalf("reopen_cap %d accepted", value)
		}
	}
	for _, value := range []int{1, 20} {
		got, err := (flow.PartialReviewSettings{ReopenCap: &value}).Merge(flow.DefaultReviewSettings())
		if err != nil || got.ReopenCap != value {
			t.Fatalf("reopen_cap %d: %v %d", value, err, got.ReopenCap)
		}
	}
}

func TestThreadReopenCapRaisesOneAskAndClears(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 2)
	id := h.claim("runner").SliceID
	h.toReview(id)
	sl := h.slice(id)
	reopen := func(thread, comment string, capped bool) error {
		_, err := h.eng.ReviewThreadReopened(ctx(), "github", "", flow.ReviewThreadReopenedRequest{SliceID: id, Repo: sl.PR.Repo, Number: sl.PR.Number, ThreadID: thread, CommentID: comment, Capped: capped})
		return err
	}
	if err := reopen("T1", "C1", true); err == nil {
		t.Fatal("ask raised below the cap")
	}
	for _, comment := range []string{"C1", "C1", "C2"} {
		if err := reopen("T1", comment, false); err != nil {
			t.Fatal(err)
		}
	}
	if got := h.slice(id).ThreadReopens["T1"].Count; got != 2 {
		t.Fatalf("count %d, want 2", got)
	}
	if err := reopen("T1", "C3", false); err == nil {
		t.Fatal("reopened past the cap")
	}
	for range 2 {
		if err := reopen("T1", "C3", true); err != nil {
			t.Fatal(err)
		}
	}
	flagID := h.slice(id).ThreadReopens["T1"].AskFlagID
	if flagID == "" {
		t.Fatal("no cap ask recorded")
	}
	h.eng.View(func(s *flow.State) {
		if f := s.Flags[flagID]; f == nil || f.Closed || f.Ask != flow.AskDecide {
			t.Fatalf("flag %+v", f)
		}
	})
	if _, err := h.eng.ReviewReopenAskCleared(ctx(), "github", "", flow.ReviewReopenAskClearedRequest{SliceID: id, Repo: sl.PR.Repo, Number: sl.PR.Number, ThreadID: "T1"}); err != nil {
		t.Fatal(err)
	}
	h.eng.View(func(s *flow.State) {
		if !s.Flags[flagID].Closed {
			t.Fatal("ask not cleared")
		}
	})
	h.eng = h.reload()
	if got := h.slice(id).ThreadReopens["T1"]; got.Count != 2 || got.AskFlagID != flagID {
		t.Fatalf("replayed state %+v", got)
	}
}
