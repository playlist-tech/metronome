package flow_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
)

func TestRetrySliceCreateEmitsForwardOnlyEvent(t *testing.T) {
	h := newHarness(t, nil)
	c, _ := parkedHeldSlice(t, h)
	result := h.ok(h.eng.RetrySliceCreate(ctx(), "pat", "retry", c.SliceID, "create_failed", "  ADO accepts the title now  "))
	wantEventTypes(t, result, flow.EvSliceCreateRetried)
	var payload struct {
		SliceIDs     []string `json:"slice_ids"`
		PreviousCode string   `json:"previous_code"`
		Reason       string   `json:"reason"`
	}
	if err := json.Unmarshal(result.Events[0].Data, &payload); err != nil || len(payload.SliceIDs) != 1 || payload.SliceIDs[0] != c.SliceID || payload.PreviousCode != "create_failed" || payload.Reason != "ADO accepts the title now" || result.Events[0].Actor != "pat" {
		t.Fatal(payload, err)
	}
	if again := h.ok(h.eng.RetrySliceCreate(ctx(), "pat", "retry", c.SliceID, "create_failed", "ADO accepts the title now")); !again.Duplicate {
		t.Fatal("repeated request id was not a duplicate")
	}
	if countEvents(h, flow.EvSliceCreateRetried) != 1 {
		t.Fatal("repeat appended a second event")
	}
}

func TestRetrySliceCreateRefusals(t *testing.T) {
	h := newHarness(t, nil)
	c, _ := parkedHeldSlice(t, h)
	for name, call := range map[string]func() error{
		"stranger": func() error { _, err := h.eng.RetrySliceCreate(ctx(), "outsider", "", c.SliceID, "", "go"); return err },
		"run token": func() error {
			_, err := h.eng.RetrySliceCreate(flow.WithRunGrant(ctx(), flow.RunGrant{}), "pat", "", c.SliceID, "", "go")
			return err
		},
		"empty":      func() error { _, err := h.eng.RetrySliceCreate(ctx(), "pat", "", c.SliceID, "", " "); return err },
		"multi-line": func() error { _, err := h.eng.RetrySliceCreate(ctx(), "pat", "", c.SliceID, "", "a\nb"); return err },
		"long": func() error {
			_, err := h.eng.RetrySliceCreate(ctx(), "pat", "", c.SliceID, "", strings.Repeat("a", 501))
			return err
		},
		"bad code": func() error { _, err := h.eng.RetrySliceCreate(ctx(), "pat", "", c.SliceID, "bound", "go"); return err },
		"unknown":  func() error { _, err := h.eng.RetrySliceCreate(ctx(), "pat", "", "I9.9", "", "go"); return err },
		"bulk owner": func() error {
			_, err := h.eng.RetrySliceCreates(ctx(), "pat", "", "default", "src", "create_failed", "go")
			return err
		},
	} {
		if err := call(); err == nil {
			t.Fatal(name, "was accepted")
		}
	}
	if countEvents(h, flow.EvSliceCreateRetried) != 0 {
		t.Fatal("refusals appended events")
	}
}

func TestRetrySliceCreateAsLogTipLetsPublisherAdvanceAndSurvivesReplay(t *testing.T) {
	h := newHarness(t, nil)
	c, _ := parkedHeldSlice(t, h)
	retry := h.ok(h.eng.RetrySliceCreate(ctx(), "pat", "retry", c.SliceID, "", "ADO accepts the title now"))
	seq := retry.Events[0].Seq
	// The retry is the newest event: the publisher's cursor must be able to reach it.
	h.ok(h.eng.AdvancePublisher(ctx(), "pat", "default", "board", 0, seq, nil))
	_, err := h.eng.AdvancePublisher(ctx(), "pat", "default", "board", seq, seq+10, nil)
	wantCode(t, err, flow.CodeInvalid)

	// Replay a log whose tip is the retry event and advance across it again.
	h2 := newHarness(t, nil)
	c2, _ := parkedHeldSlice(t, h2)
	retry2 := h2.ok(h2.eng.RetrySliceCreate(ctx(), "pat", "retry", c2.SliceID, "", "ADO accepts the title now"))
	var before []byte
	h2.eng.View(func(s *flow.State) { before, _ = json.Marshal(s) })
	reloaded := h2.reload()
	var after []byte
	reloaded.View(func(s *flow.State) { after, _ = json.Marshal(s) })
	if string(before) != string(after) {
		t.Fatal("state differs after replaying a log that ends in the retry event")
	}
	if _, err := reloaded.AdvancePublisher(ctx(), "pat", "default", "board", 0, retry2.Events[0].Seq, nil); err != nil {
		t.Fatal("replayed engine lost the retry event's sequence:", err)
	}
	// The retry request id is remembered across replay, so a repeat is still a duplicate.
	if again, err := reloaded.RetrySliceCreate(ctx(), "pat", "retry", c2.SliceID, "", "ADO accepts the title now"); err != nil || !again.Duplicate {
		t.Fatal("replay forgot the retry event", again, err)
	}
}

func TestRetrySliceCreateRefusesDoneAndDroppedItemsAndDroppedSlices(t *testing.T) {
	for name, status := range map[string]flow.ItemStatus{"done": flow.ItemDone, "dropped": flow.ItemDropped} {
		t.Run(name+" item", func(t *testing.T) {
			h := newHarness(t, nil)
			c, _ := parkedHeldSlice(t, h)
			h.eng.View(func(s *flow.State) { s.Items["I1"].Status = status })
			_, err := h.eng.RetrySliceCreate(ctx(), "pat", "", c.SliceID, "", "go")
			wantCode(t, err, flow.CodeConflict)
			if err == nil || !strings.Contains(err.Error(), string(status)) {
				t.Fatalf("refusal does not name the item state %q: %v", status, err)
			}
			if countEvents(h, flow.EvSliceCreateRetried) != 0 {
				t.Fatal("refusal appended an event")
			}
		})
	}
	h := newHarness(t, nil)
	c, _ := parkedHeldSlice(t, h)
	h.eng.View(func(s *flow.State) { s.Slices[c.SliceID].Status = flow.SliceDropped })
	_, err := h.eng.RetrySliceCreate(ctx(), "pat", "", c.SliceID, "", "go")
	wantCode(t, err, flow.CodeConflict)
	if err == nil || !strings.Contains(err.Error(), string(flow.SliceDropped)) {
		t.Fatal("refusal does not name the slice state", err)
	}
}

func TestRetrySliceCreatesBulkFansOutToEligibleSlicesOnly(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(3)
	h.approvedItem("I1", 1)
	h.approvedItem("I2", 1)
	h.approvedItem("I3", 1)
	h.eng.View(func(s *flow.State) {
		for _, id := range []string{"I1", "I2", "I3"} {
			s.Items[id].Source = "src"
		}
		s.Items["I2"].Status = flow.ItemDone
	})
	result := h.ok(h.eng.RetrySliceCreates(ctx(), "operator", "bulk", "default", "src", "create_failed", "ADO is back"))
	wantEventTypes(t, result, flow.EvSliceCreateRetried)
	var payload struct {
		SliceIDs     []string `json:"slice_ids"`
		Source       string   `json:"source"`
		PreviousCode string   `json:"previous_code"`
	}
	if err := json.Unmarshal(result.Events[0].Data, &payload); err != nil || payload.Source != "src" || payload.PreviousCode != "create_failed" ||
		strings.Join(payload.SliceIDs, ",") != "I1.1,I3.1" {
		t.Fatalf("bulk event = %+v, %v", payload, err)
	}
	if _, err := h.eng.RetrySliceCreates(ctx(), "operator", "none", "default", "other", "create_failed", "go"); flow.CodeOf(err) != flow.CodeConflict {
		t.Fatal("a source with no live slices was accepted", err)
	}
	h.ok(h.eng.AdvancePublisher(ctx(), "pat", "default", "board", 0, result.Events[0].Seq, nil))
}

func TestRetrySliceCreateReusedRequestIDWithDifferentCodeConflicts(t *testing.T) {
	h := newHarness(t, nil)
	c, _ := parkedHeldSlice(t, h)
	h.ok(h.eng.RetrySliceCreate(ctx(), "pat", "retry", c.SliceID, "create_failed", "ADO accepts the title now"))
	for _, code := range []string{"create_config", ""} {
		result, err := h.eng.RetrySliceCreate(ctx(), "pat", "retry", c.SliceID, code, "ADO accepts the title now")
		wantCode(t, err, flow.CodeConflict)
		if result.Duplicate {
			t.Fatalf("code %q replayed as a duplicate", code)
		}
	}
	if countEvents(h, flow.EvSliceCreateRetried) != 1 {
		t.Fatal("a conflicting repeat appended an event")
	}
	h.eng.View(func(s *flow.State) { s.Items["I1"].Source = "src" })
	h.ok(h.eng.RetrySliceCreates(ctx(), "operator", "bulk", "default", "src", "create_failed", "ADO is back"))
	result, err := h.eng.RetrySliceCreates(ctx(), "operator", "bulk", "default", "src", "create_config", "ADO is back")
	wantCode(t, err, flow.CodeConflict)
	if result.Duplicate || countEvents(h, flow.EvSliceCreateRetried) != 2 {
		t.Fatal("bulk repeat with a different code was not a conflict")
	}
}

func retryTransition(t *testing.T, h *harness, sliceID string) flow.Transition {
	t.Helper()
	batch, err := h.eng.PublisherBatchWithOptions("default", "example", 1000, flow.BatchOptions{SliceLifecycle: true})
	if err != nil {
		t.Fatal(err)
	}
	for i := len(batch.Transitions) - 1; i >= 0; i-- {
		if r := batch.Transitions[i]; r.Transition == flow.TransitionSliceCreateRetried && r.SliceID == sliceID {
			return r
		}
	}
	t.Fatal("no slice_create_retried transition for", sliceID)
	return flow.Transition{}
}

func wantPassed(t *testing.T, r flow.Transition, want ...string) {
	t.Helper()
	if !slices.Equal(r.SlicePassed, want) {
		t.Fatalf("slice %s carries passed transitions %q, want %q", r.SliceID, r.SlicePassed, want)
	}
}

func TestRetrySliceCreateTransitionCarriesCurrentStateAndPR(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	h.ok(h.eng.RetrySliceCreate(ctx(), "pat", "queued", "I1.1", "", "go"))
	r := retryTransition(t, h, "I1.1")
	if r.SliceState != "" || r.PR != nil {
		t.Fatalf("a queued slice carries no later state: %+v", r)
	}
	wantPassed(t, r)
	c := h.claim("laptop")
	h.ok(h.eng.RetrySliceCreate(ctx(), "pat", "running", c.SliceID, "", "go"))
	wantPassed(t, retryTransition(t, h, c.SliceID), "claimed")
	h.ok(h.eng.Submit(ctx(), "runner", "", c.RunID, "metronome/"+c.SliceID))
	h.ok(h.eng.RetrySliceCreate(ctx(), "pat", "submitted", c.SliceID, "", "go"))
	r = retryTransition(t, h, c.SliceID)
	if r.SliceState != "submitted" || r.PR != nil {
		t.Fatalf("submitted slice: %+v", r)
	}
	wantPassed(t, r, "claimed", "submitted")
	h.ok(h.eng.PROpened(ctx(), "github", "", c.SliceID, "acme/app", 10, "sha-1"))
	status := h.slice(c.SliceID).Status
	h.ok(h.eng.RetrySliceCreate(ctx(), "pat", "pr", c.SliceID, "", "go"))
	r = retryTransition(t, h, c.SliceID)
	if r.SliceState != string(status) || r.PR == nil || r.PR.Repo != "acme/app" || r.PR.Number != 10 || r.PR.Head != "sha-1" {
		t.Fatalf("slice with a PR (%s): %+v %+v", status, r, r.PR)
	}
	wantPassed(t, r, "claimed", "submitted", "pr_open")
}

func TestRetrySliceCreateTransitionCarriesPassedTransitionsInOrder(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	id := h.claim("laptop").SliceID
	h.toReview(id)
	h.ok(h.eng.RetrySliceCreate(ctx(), "pat", "in-review", id, "", "go"))
	r := retryTransition(t, h, id)
	if r.SliceState != "in_review" {
		t.Fatalf("in_review slice: %+v", r)
	}
	wantPassed(t, r, "claimed", "submitted", "pr_open", "in_review")
	h.ok(h.eng.PRChangesRequested(ctx(), "github", "", id, "rev"))
	h.ok(h.eng.RetrySliceCreate(ctx(), "pat", "rework", id, "", "go"))
	r = retryTransition(t, h, id)
	if r.SliceState != "rework" {
		t.Fatalf("rework slice: %+v", r)
	}
	wantPassed(t, r, "claimed", "submitted", "pr_open", "in_review", "rework")
	sl := h.slice(id)
	c := h.claim("laptop")
	if c.SliceID != id {
		t.Fatalf("claimed %s, want the rework slice %s (%s)", c.SliceID, id, sl.Status)
	}
	h.ok(h.eng.RetrySliceCreate(ctx(), "pat", "rework-running", id, "", "go"))
	wantPassed(t, retryTransition(t, h, id), "claimed", "submitted", "pr_open", "in_review", "rework", "claimed")
	h.toReview(id)
	h.ok(h.eng.PRApproved(ctx(), "github", "", id, "sha-"+id, "rev"))
	h.ok(h.eng.RetrySliceCreate(ctx(), "pat", "approved", id, "", "go"))
	wantPassed(t, retryTransition(t, h, id), "claimed", "submitted", "pr_open", "in_review", "approved")
	h.ok(h.eng.PRMerged(ctx(), "github", "", id, "pat"))
	h.ok(h.eng.RetrySliceCreate(ctx(), "pat", "merged", id, "", "go"))
	r = retryTransition(t, h, id)
	if r.SliceState != "merged" {
		t.Fatalf("merged slice: %+v", r)
	}
	wantPassed(t, r, "claimed", "submitted", "pr_open", "in_review", "approved", "merged")
}

func TestRetrySliceCreateStalledReworkCarriesClaimedOnlyOnceReClaimed(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	id := h.claim("laptop").SliceID
	h.toReview(id)
	h.ok(h.eng.ChecksCompleted(ctx(), "github", "", id, "sha-"+id, false))
	if sl := h.slice(id); sl.Status != flow.SliceStalled || !sl.Rework {
		t.Fatalf("failed checks leave slice %s %s rework=%v, want stalled for rework", id, sl.Status, sl.Rework)
	}
	h.ok(h.eng.RetrySliceCreate(ctx(), "pat", "stalled-rework", id, "", "go"))
	r := retryTransition(t, h, id)
	if r.SliceState != "rework" {
		t.Fatalf("stalled rework slice: %+v", r)
	}
	wantPassed(t, r, "claimed", "submitted", "pr_open", "in_review", "rework")
	wantPassed(t, r, mirrored(t, h, id)...)
	c := h.claim("laptop")
	if c.SliceID != id {
		t.Fatalf("claimed %s, want the rework slice %s", c.SliceID, id)
	}
	h.ok(h.eng.ReleaseRun(ctx(), "laptop", "", c.RunID))
	if sl := h.slice(id); sl.Status != flow.SliceStalled || !sl.Rework {
		t.Fatalf("released rework run leaves slice %s %s rework=%v, want stalled for rework", id, sl.Status, sl.Rework)
	}
	h.ok(h.eng.RetrySliceCreate(ctx(), "pat", "re-claimed-stalled", id, "", "go"))
	r = retryTransition(t, h, id)
	wantPassed(t, r, "claimed", "submitted", "pr_open", "in_review", "rework", "claimed", "stalled")
	wantPassed(t, r, mirrored(t, h, id)...)
}

// mirrored is the slice state transitions a continuously mirrored child of the slice was sent, in order.
func mirrored(t *testing.T, h *harness, sliceID string) []string {
	t.Helper()
	batch, err := h.eng.PublisherBatchWithOptions("default", "example", 1000, flow.BatchOptions{SliceLifecycle: true})
	if err != nil {
		t.Fatal(err)
	}
	var sent []string
	for _, r := range batch.Transitions {
		if r.SliceID == sliceID && slices.Contains([]string{"claimed", "submitted", "pr_open", "in_review", "approved", "rework", "stalled", "flagged", "merged"}, r.Transition) {
			sent = append(sent, r.Transition)
		}
	}
	return sent
}

func TestRetrySliceCreateChecksFailedAfterApprovalCarriesReworkLast(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	id := h.claim("laptop").SliceID
	h.toReview(id)
	head := h.slice(id).PR.HeadSHA
	h.ok(h.eng.PRApproved(ctx(), "github", "", id, head, "rev"))
	h.ok(h.eng.ChecksCompleted(ctx(), "github", "", id, head, false))
	h.ok(h.eng.PRRework(ctx(), "github", "", id, head, flow.ResumeChecksFailedAfterApproval, "red", flow.ReworkOutcome{}))
	sl := h.slice(id)
	if !sl.Rework || sl.ReworkReason != flow.ResumeChecksFailedAfterApproval {
		t.Fatalf("slice %s %s rework=%v reason=%q, want rework for checks failed after approval", id, sl.Status, sl.Rework, sl.ReworkReason)
	}
	h.ok(h.eng.RetrySliceCreate(ctx(), "pat", "red-after-approval", id, "", "go"))
	r := retryTransition(t, h, id)
	if r.SliceState != "rework" {
		t.Fatalf("checks failed after approval slice: %+v", r)
	}
	wantPassed(t, r, "claimed", "submitted", "pr_open", "in_review", "approved", "rework")
}
