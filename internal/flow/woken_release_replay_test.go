package flow_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

func TestWokenReleaseSlotGrantReplaysAndPreChangeLogIsUnchanged(t *testing.T) {
	h := newHarness(t, func(c *flow.Config) { c.Limits.Release = 1 })
	h.mergedReleases(2)
	h.reportWaitingAt("I1", h.clock.Now().Add(30*time.Minute))
	h.clock.advance(31 * time.Minute)
	res := h.ok(h.eng.ReleaseDone(ctx(), "pat", "", "I2"))
	grant := -1
	for i, e := range res.Events {
		var ref struct {
			ItemID string `json:"item_id"`
		}
		if err := json.Unmarshal(e.Data, &ref); err != nil || ref.ItemID != "I1" {
			continue
		}
		if e.Type == flow.EvReleaseSlotHeld {
			t.Fatalf("the woken release took a slice-gate hold: %+v", e)
		}
		if e.Type == flow.EvReleaseSlotTaken {
			grant = i
		}
	}
	if grant < 0 {
		t.Fatalf("finishing I2 did not grant the woken I1 a slot: %+v", res.Events)
	}
	granted := h.item("I1")
	if !granted.HoldsRelease || granted.Status != flow.ItemReleasing || granted.SliceReleaseSlot {
		t.Fatalf("granted item: %+v", granted)
	}

	events, err := h.store.Load(ctx())
	if err != nil {
		t.Fatal(err)
	}
	h.eng = h.reload()
	if replayed, _ := json.Marshal(h.item("I1")); string(replayed) != string(mustJSON(t, granted)) {
		t.Fatalf("granted slot did not replay:\n%s\n%s", replayed, mustJSON(t, granted))
	}

	grantID := res.Events[grant].ID
	var preChange []flow.Event
	for _, e := range events {
		if e.ID != grantID {
			preChange = append(preChange, e)
		}
	}
	h.store = store.NewMemory()
	if _, err := h.store.Append(ctx(), preChange); err != nil {
		t.Fatal(err)
	}
	h.eng = h.reload()
	old := h.item("I1")
	if old.HoldsRelease || old.Status != flow.ItemReleasing || old.ReleaseWake.IsZero() || h.usage().Release != 0 {
		t.Fatalf("pre-change log did not replay to the unclaimed woken release: %+v, %+v", old, h.usage())
	}
	h.eng = h.reload()
	if again := h.item("I1"); string(mustJSON(t, again)) != string(mustJSON(t, old)) {
		t.Fatal("pre-change log replayed to a different state on a second load")
	}
	h.ok(h.eng.Tick(ctx()))
	if it := h.item("I1"); !it.HoldsRelease || h.usage().Release != 1 {
		t.Fatalf("a tick after the pre-change log did not offer the free slot to the woken release: %+v", it)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
