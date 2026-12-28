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
