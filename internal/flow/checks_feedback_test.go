package flow_test

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

func checksFeedbackComments(at time.Time) []flow.ReviewComment {
	return []flow.ReviewComment{
		{Kind: "thread", ID: "T9", Author: "rev", Path: "app.go", Line: 9, Text: "rev: Close the file", CreatedAt: at},
		{Kind: "conversation", ID: "C9", Author: "rev", Text: "Log the retry", CreatedAt: at},
		{Kind: "review", ID: "R9", Author: "rev", Text: "Rename the flag", CreatedAt: at},
	}
}

func (h *harness) carryChecksFeedback(sliceID, head string, comments []flow.ReviewComment, overflow flow.ReviewOverflow) (flow.Result, error) {
	return h.eng.ReviewReworkFenced(ctx(), "github", "", flow.ReviewReworkRequest{SliceID: sliceID, Repo: "acme/app", Number: 10, HeadSHA: head,
		Trigger: flow.ReviewTriggerChecks, Comments: comments, Overflow: overflow.Entries, OverflowOmitted: overflow.Omitted})
}

func TestChecksFailedReworkCarriesReviewComments(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	id := h.claim("laptop").SliceID
	h.toReview(id)
	head := h.slice(id).PR.HeadSHA
	comments := checksFeedbackComments(h.clock.Now())
	_, err := h.carryChecksFeedback(id, head, comments, flow.ReviewOverflow{})
	wantCode(t, err, flow.CodeConflict)

	h.clock.advance(time.Minute)
	h.ok(h.eng.ChecksCompleted(ctx(), "github", "", id, head, false))
	queued := h.slice(id)
	if queued.Status != flow.SliceStalled || queued.ReworkReason != flow.ResumeChecksFailed || len(queued.ReviewComments) != 0 || !queued.WaitsOnChecksRework() {
		t.Fatalf("checks failure: %+v", queued)
	}
	_, err = h.carryChecksFeedback(id, "other-head", comments, flow.ReviewOverflow{})
	wantCode(t, err, flow.CodeConflict)
	_, err = h.carryChecksFeedback(id, head, []flow.ReviewComment{{Kind: "unknown", ID: "X"}}, flow.ReviewOverflow{})
	wantCode(t, err, flow.CodeInvalid)

	h.ok(h.carryChecksFeedback(id, head, comments[:1], flow.ReviewOverflow{}))
	h.clock.advance(time.Minute)
	overflow := flow.ReviewOverflow{Entries: []flow.ReviewComment{{Kind: "conversation", ID: "O1", Text: "Overflow"}}, Omitted: 2}
	h.ok(h.carryChecksFeedback(id, head, comments, overflow))
	carried := h.slice(id)
	if carried.Status != flow.SliceStalled || !carried.Rework || carried.ReworkReason != flow.ResumeChecksFailed || carried.Resume != flow.ResumeChecksFailed ||
		carried.FailedHead != head || !carried.ReworkAt.Equal(queued.ReworkAt) || carried.ReviewTrigger != "" || carried.ReworkBy != "" ||
		!reflect.DeepEqual(carried.ReviewComments, comments) || carried.Version <= queued.Version {
		t.Fatalf("carried slice: %+v", carried)
	}

	run := h.claim("laptop")
	history := h.history(run.RunID)
	if history.Reason != flow.ResumeChecksFailed || history.ReworkReason != flow.ResumeChecksFailed || history.FailedHead != head || !history.Rework ||
		!reflect.DeepEqual(history.ReviewComments, comments) || !reflect.DeepEqual(history.Overflow, overflow.Entries) ||
		history.ReviewCommentsUnstored != 2 || history.ReviewCommentsOmitted != 3 || history.ReviewPages != 2 {
		t.Fatalf("claimed history: %+v", history)
	}
	late := append(checksFeedbackComments(h.clock.Now()), flow.ReviewComment{Kind: "conversation", ID: "late", Text: "After the claim"})
	_, err = h.carryChecksFeedback(id, head, late, flow.ReviewOverflow{})
	wantCode(t, err, flow.CodeConflict)
	if after := h.history(run.RunID); !reflect.DeepEqual(after, history) {
		t.Fatalf("claimed brief changed after the claim: %+v", after)
	}

	before := h.slice(id)
	h.eng = h.reload()
	if !reflect.DeepEqual(before, h.slice(id)) || !reflect.DeepEqual(history, h.history(run.RunID)) {
		t.Fatal("carried comments changed on replay")
	}
	for _, event := range h.eng.EventsAfter(0, 1000) {
		if !flow.KnownEventType(event.Type) {
			t.Fatalf("unknown event type %s", event.Type)
		}
	}
}

func TestChecksFailedAfterApprovalCarriesReviewComments(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	id := h.claim("laptop").SliceID
	h.toReview(id)
	head := h.slice(id).PR.HeadSHA
	h.ok(h.eng.PRApproved(ctx(), "github", "", id, head, "rev"))
	h.ok(h.eng.ChecksCompleted(ctx(), "github", "", id, head, false))
	h.ok(h.eng.PRRework(ctx(), "github", "", id, head, flow.ResumeChecksFailedAfterApproval, "red", flow.ReworkOutcome{}))
	queued := h.slice(id)
	if queued.Status != flow.SliceQueued || queued.ReworkReason != flow.ResumeChecksFailedAfterApproval || !queued.WaitsOnChecksRework() {
		t.Fatalf("approval rework: %+v", queued)
	}
	comments := checksFeedbackComments(h.clock.Now())
	h.ok(h.carryChecksFeedback(id, head, comments, flow.ReviewOverflow{}))
	carried := h.slice(id)
	if carried.Status != flow.SliceQueued || carried.ReworkReason != flow.ResumeChecksFailedAfterApproval || carried.ReworkEvent != queued.ReworkEvent ||
		!reflect.DeepEqual(carried.ReviewComments, comments) {
		t.Fatalf("carried slice: %+v", carried)
	}
	history := h.history(h.claim("laptop").RunID)
	if history.ReworkReason != flow.ResumeChecksFailedAfterApproval || !reflect.DeepEqual(history.ReviewComments, comments) {
		t.Fatalf("claimed history: %+v", history)
	}
}

func TestChecksFailedReworkWithoutCommentsIsUnchanged(t *testing.T) {
	want := loadChecksFeedbackFixture(t)
	h := newHarness(t, nil)
	_, checksRun, approvalRun := h.preChecksFeedbackScenario()
	got, err := h.store.Load(ctx())
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) {
		t.Fatalf("scenario wrote %d events, the pre-change log has %d", len(got), len(want))
	}
	withoutToken := func(data json.RawMessage) []byte {
		var payload map[string]json.RawMessage
		if err := json.Unmarshal(data, &payload); err != nil {
			t.Fatal(err)
		}
		delete(payload, "token_hash")
		out, _ := json.Marshal(payload)
		return out
	}
	for index := range want {
		if got[index].Type != want[index].Type || got[index].Actor != want[index].Actor || !got[index].At.Equal(want[index].At) ||
			!bytes.Equal(withoutToken(got[index].Data), withoutToken(want[index].Data)) {
			t.Fatalf("event %d differs from the pre-change log:\n%s %s\n%s %s", index+1, got[index].Type, got[index].Data, want[index].Type, want[index].Data)
		}
	}
	for _, run := range []string{checksRun, approvalRun} {
		history := h.history(run)
		if len(history.ReviewComments) != 0 || len(history.Overflow) != 0 || history.ReviewCommentsOmitted != 0 || history.ReviewTrigger != "" {
			t.Fatalf("failed-checks brief without comments changed: %+v", history)
		}
	}
	if history := h.history(checksRun); history.ReworkReason != flow.ResumeChecksFailed || history.FailedHead != "head-2" {
		t.Fatalf("checks_failed brief: %+v", history)
	}
}

func TestPreChecksFeedbackLogReplaysUnchanged(t *testing.T) {
	events := loadChecksFeedbackFixture(t)
	for _, event := range events {
		if !flow.KnownEventType(event.Type) {
			t.Fatalf("pre-change event type %s is no longer known", event.Type)
		}
		if strings.Contains(string(event.Data), `"trigger":"`+flow.ReviewTriggerChecks+`"`) {
			t.Fatal("fixture is not a pre-change log")
		}
	}
	h := newHarness(t, nil)
	h.store = store.NewMemory()
	if _, err := h.store.Append(ctx(), events); err != nil {
		t.Fatal(err)
	}
	h.eng = h.reload()
	var got []byte
	h.eng.View(func(s *flow.State) { got, _ = json.MarshalIndent(s, "", "  ") })
	want, err := os.ReadFile("testdata/pre_checks_feedback.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	if string(append(got, '\n')) != string(want) {
		t.Fatalf("pre-change log replayed to a different state:\n%s", got)
	}
}

func loadChecksFeedbackFixture(t *testing.T) []flow.Event {
	t.Helper()
	raw, err := os.ReadFile("testdata/pre_checks_feedback.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	var events []flow.Event
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		var event flow.Event
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			t.Fatal(err)
		}
		events = append(events, event)
	}
	return events
}

func (h *harness) preChecksFeedbackScenario() (reviewRun, checksRun, approvalRun string) {
	h.t.Helper()
	h.backlog(1)
	h.approvedItem("I1", 2)
	first := h.claim("laptop")
	h.toReview(first.SliceID)
	sl := h.slice(first.SliceID)
	h.clock.advance(time.Minute)
	comments := []flow.ReviewComment{{Kind: "thread", ID: "T1", Author: "rev", Path: "app.go", Line: 3, Text: "rev: Handle nil", CreatedAt: h.clock.Now()}, {Kind: "conversation", ID: "C1", Author: "rev", Text: "Check the edge case", CreatedAt: h.clock.Now()}}
	h.ok(h.eng.ReviewRework(ctx(), "github", "", sl.ID, sl.PR.HeadSHA, "comments", "rev", comments))
	review := h.claim("laptop")
	h.ok(h.eng.Submit(ctx(), "laptop", "", review.RunID, "metronome/"+sl.ID, []flow.ReviewReply{{Comment: "T1", Addressed: true}, {Comment: "C1", Addressed: true}}))
	h.clock.advance(time.Minute)
	h.newHead(sl.ID, "head-2")
	h.ok(h.eng.ReviewRepliesPosted(ctx(), "github", "", flow.ReviewRepliesRequest{SliceID: sl.ID, RunID: review.RunID, Replied: []string{"T1", "C1"}, Posted: []string{"P1", "P2"}}))
	h.clock.advance(time.Minute)
	h.ok(h.eng.ChecksCompleted(ctx(), "github", "", sl.ID, "head-2", false))
	checks := h.claim("laptop")

	second := h.claim("desk")
	h.toReview(second.SliceID)
	h.ok(h.eng.PRApproved(ctx(), "github", "", second.SliceID, "sha-"+second.SliceID, "rev"))
	h.clock.advance(time.Minute)
	h.ok(h.eng.ChecksCompleted(ctx(), "github", "", second.SliceID, "sha-"+second.SliceID, false))
	h.ok(h.eng.PRRework(ctx(), "github", "", second.SliceID, "sha-"+second.SliceID, flow.ResumeChecksFailedAfterApproval, "red", flow.ReworkOutcome{}))
	approval := h.claim("desk")
	return review.RunID, checks.RunID, approval.RunID
}

func TestChecksFailedCarriedRunWithoutCommitStaysGuarded(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	id := h.claim("laptop").SliceID
	h.toReview(id)
	head := strings.Repeat("a", 40)
	h.newHead(id, head)
	h.clock.advance(time.Minute)
	h.ok(h.eng.ChecksCompleted(ctx(), "github", "", id, head, false))
	comments := checksFeedbackComments(h.clock.Now())
	h.ok(h.carryChecksFeedback(id, head, comments, flow.ReviewOverflow{}))
	run := h.claim("laptop")
	h.clock.advance(time.Minute)
	h.ok(h.eng.SubmitHead(ctx(), "laptop", "", run.RunID, h.history(run.RunID).Branch, head,
		[]flow.ReviewReply{{Comment: "C9", Reason: "the failing check is unrelated to this comment"}}, flow.LiveReplies{}))
	sl := h.slice(id)
	if r := h.run(run.RunID); !r.Closed || r.ClosedReason != flow.CloseReleased {
		t.Fatalf("a no-commit run at the failed head must be released to the loop guard: %+v", r)
	}
	if sl.Status != flow.SliceStalled || !sl.ReworkGuardPending() || sl.ReworkReason != flow.ResumeChecksFailed {
		t.Fatalf("slice not held by the loop guard: %+v", sl)
	}
	if len(sl.PendingReplies) != 1 {
		t.Fatalf("pending replies: %+v", sl.PendingReplies)
	}
	pending := sl.PendingReplies[0]
	if pending.RunID != run.RunID || pending.Head != head || pending.StartHead != head || len(pending.Replies) != len(comments) {
		t.Fatalf("pending replies: %+v", pending)
	}
	before := h.slice(id)
	h.eng = h.reload()
	if !reflect.DeepEqual(before, h.slice(id)) {
		t.Fatal("guarded carry changed on replay")
	}
}
