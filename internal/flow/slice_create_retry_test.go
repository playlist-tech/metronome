package flow_test

import (
	"encoding/json"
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
