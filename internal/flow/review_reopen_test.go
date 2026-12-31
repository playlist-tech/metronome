package flow_test

import (
	"strings"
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
	if got := h.slice(id).ThreadReopens["T1"]; got.Count != 2 || got.AskFlagID != "" {
		t.Fatalf("settled ask not forgotten: %+v", got)
	}
	before := h.eng.LastSeq()
	if _, err := h.eng.ReviewReopenAskCleared(ctx(), "github", "again", flow.ReviewReopenAskClearedRequest{SliceID: id, Repo: sl.PR.Repo, Number: sl.PR.Number, ThreadID: "T1"}); err != nil {
		t.Fatal(err)
	}
	if h.eng.LastSeq() != before {
		t.Fatal("a second clear recorded events")
	}
	h.eng = h.reload()
	if got := h.slice(id).ThreadReopens["T1"]; got.Count != 2 || got.AskFlagID != "" {
		t.Fatalf("replayed state %+v", got)
	}
}

func TestThreadReopenCapAskClearsOnAnswer(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 2)
	id := h.claim("runner").SliceID
	h.toReview(id)
	sl := h.slice(id)
	reopen := func(comment string, capped bool) {
		t.Helper()
		if _, err := h.eng.ReviewThreadReopened(ctx(), "github", "", flow.ReviewThreadReopenedRequest{SliceID: id, Repo: sl.PR.Repo, Number: sl.PR.Number, ThreadID: "T1", CommentID: comment, Capped: capped}); err != nil {
			t.Fatal(err)
		}
	}
	reopen("C1", false)
	reopen("C2", false)
	reopen("C3", true)
	first := h.slice(id).ThreadReopens["T1"].AskFlagID
	if first == "" {
		t.Fatal("no cap ask recorded")
	}
	var owner string
	h.eng.View(func(s *flow.State) { owner = s.Flags[first].Owner })
	if _, err := h.eng.ResolveFlag(ctx(), owner, "", first, "leave it as is"); err != nil {
		t.Fatal(err)
	}
	if got := h.slice(id).ThreadReopens["T1"]; got.Count != 2 || got.AskFlagID != "" {
		t.Fatalf("answered ask not forgotten: %+v", got)
	}
	reopen("C4", true)
	second := h.slice(id).ThreadReopens["T1"].AskFlagID
	if second == "" || second == first {
		t.Fatalf("later pushback raised no new ask: first %q second %q", first, second)
	}
	h.eng.View(func(s *flow.State) {
		if f := s.Flags[second]; f == nil || f.Closed || f.Ask != flow.AskDecide {
			t.Fatalf("flag %+v", f)
		}
	})
	h.eng = h.reload()
	if got := h.slice(id).ThreadReopens["T1"]; got.Count != 2 || got.AskFlagID != second {
		t.Fatalf("replayed state %+v", got)
	}
}

func TestSliceViewCopiesThreadReopens(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 2)
	id := h.claim("runner").SliceID
	h.toReview(id)
	sl := h.slice(id)
	reopen := func(thread, comment string) {
		t.Helper()
		if _, err := h.eng.ReviewThreadReopened(ctx(), "github", "", flow.ReviewThreadReopenedRequest{SliceID: id, Repo: sl.PR.Repo, Number: sl.PR.Number, ThreadID: thread, CommentID: comment}); err != nil {
			t.Fatal(err)
		}
	}
	reopen("T1", "C1")
	var view flow.Slice
	h.eng.View(func(s *flow.State) { view = s.SliceView(id) })
	reopen("T1", "C2")
	reopen("T2", "C3")
	if len(view.ThreadReopens) != 1 || view.ThreadReopens["T1"].Count != 1 {
		t.Fatalf("a later reopening changed an earlier copy: %+v", view.ThreadReopens)
	}
	view.ThreadReopens["T9"] = flow.ThreadReopen{Count: 7}
	if _, ok := h.slice(id).ThreadReopens["T9"]; ok {
		t.Fatal("writing the copy changed live state")
	}
}

func TestThreadReopenCapAskNamesTheResolverOnlyUnderPoller(t *testing.T) {
	for mode, metronome := range map[string]bool{flow.ResolvedRepliesPoller: true, flow.ResolvedRepliesAny: false} {
		h := newHarness(t, func(cfg *flow.Config) { cfg.WorkstreamDefaults.Review.ResolvedReplies = new(mode) })
		h.backlog(1)
		h.approvedItem("I1", 2)
		id := h.claim("runner").SliceID
		h.toReview(id)
		sl := h.slice(id)
		reopen := func(comment string, capped bool) {
			t.Helper()
			if _, err := h.eng.ReviewThreadReopened(ctx(), "github", "", flow.ReviewThreadReopenedRequest{SliceID: id, Repo: sl.PR.Repo, Number: sl.PR.Number, ThreadID: "T1", CommentID: comment, Capped: capped}); err != nil {
				t.Fatal(err)
			}
		}
		reopen("C1", false)
		reopen("C2", false)
		reopen("C3", true)
		flagID := h.slice(id).ThreadReopens["T1"].AskFlagID
		h.eng.View(func(s *flow.State) {
			question := s.Flags[flagID].Question
			if got := strings.Contains(question, "Metronome resolved it"); got != metronome {
				t.Fatalf("under %s the cap ask claims Metronome resolved the thread = %v: %q", mode, got, question)
			}
			if !strings.Contains(question, "was reopened 2 times") || !strings.Contains(question, "will not start more rework") {
				t.Fatalf("under %s the cap ask lost its wording: %q", mode, question)
			}
		})
	}
}

func TestThreadReopenAnsweredCapAskIsNotRaisedAgainForTheSamePushback(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 2)
	id := h.claim("runner").SliceID
	h.toReview(id)
	sl := h.slice(id)
	reopen := func(comment string, capped bool) {
		t.Helper()
		if _, err := h.eng.ReviewThreadReopened(ctx(), "github", "", flow.ReviewThreadReopenedRequest{SliceID: id, Repo: sl.PR.Repo, Number: sl.PR.Number, ThreadID: "T1", CommentID: comment, Capped: capped}); err != nil {
			t.Fatal(err)
		}
	}
	reopen("C1", false)
	reopen("C2", false)
	reopen("C3", true)
	first := h.slice(id).ThreadReopens["T1"].AskFlagID
	var owner string
	h.eng.View(func(s *flow.State) { owner = s.Flags[first].Owner })
	if _, err := h.eng.ResolveFlag(ctx(), owner, "", first, "leave it as is"); err != nil {
		t.Fatal(err)
	}
	if got := h.slice(id).ThreadReopens["T1"]; got.AskFlagID != "" || got.AskCommentID != "C3" {
		t.Fatalf("answered ask state %+v, want the ask cleared and C3 remembered", got)
	}
	seq := h.eng.LastSeq()
	reopen("C3", true)
	if got := h.slice(id).ThreadReopens["T1"]; got.AskFlagID != "" || h.eng.LastSeq() != seq {
		t.Fatalf("the covered pushback raised the ask again: %+v, seq %d to %d", got, seq, h.eng.LastSeq())
	}
	reopen("C4", true)
	second := h.slice(id).ThreadReopens["T1"]
	if second.AskFlagID == "" || second.AskFlagID == first || second.AskCommentID != "C4" {
		t.Fatalf("a new pushback raised no fresh ask: %+v", second)
	}
	h.eng = h.reload()
	if got := h.slice(id).ThreadReopens["T1"]; got != second {
		t.Fatalf("replayed state %+v, want %+v", got, second)
	}
}
