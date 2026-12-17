package flow_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
)

func itemFlag(h *harness, id string) flow.Flag {
	h.t.Helper()
	var out flow.Flag
	h.eng.View(func(s *flow.State) { out = *s.Flags[id] })
	return out
}

func planningAskTimedOut(h *harness) string {
	h.t.Helper()
	claim, _ := flow.PlanClaimFrom(h.ok(h.eng.ClaimPlan(ctx(), "planner", "", "laptop", "", "")))
	h.ok(h.eng.FlagRun(ctx(), "planner", "", claim.RunID, flow.AskAnswer, "Which format?", "pat"))
	h.clock.advance(h.cfg.AskTimeout)
	return "F1"
}

func amendAskTimedOut(h *harness) string {
	h.t.Helper()
	decideAmend(h, "", 2, "XML")
	claim, _ := claimAmend(h, "planner", "", "I1")
	h.ok(h.eng.FlagRun(ctx(), "planner", "", claim.RunID, flow.AskAnswer, "Which example?", "pat"))
	var id string
	h.eng.View(func(s *flow.State) {
		for _, f := range s.Flags {
			if f.Subject.Kind == flow.SubjectItem && f.Ask == flow.AskAnswer {
				id = f.ID
			}
		}
	})
	h.clock.advance(h.cfg.AskTimeout)
	return id
}

func wantItemHeld(h *harness, id string, event string) {
	h.t.Helper()
	f := itemFlag(h, id)
	if f.Closed || f.Outcome != "" || f.ParkedAt.IsZero() {
		h.t.Fatalf("flag = %+v, want open and parked", f)
	}
	if h.item("I1").HoldsPlan || h.usage().Plan != 0 {
		h.t.Fatalf("item = %+v, want no Plan slot", h.item("I1"))
	}
	if n := countEvents(h, event); n != 1 {
		h.t.Fatalf("%s events = %d", event, n)
	}
	if _, err := h.eng.ClaimPlan(ctx(), "planner", "", "laptop", "", "I1"); err == nil {
		h.t.Fatal("explicit plan claim took a held item")
	}
	if _, err := h.eng.ClaimPlanAssigned(ctx(), "planner", "", "laptop", "", "I1"); err == nil {
		h.t.Fatal("assigned plan claim took a held item")
	}
}

// wantNoPlainClaimOfHeld runs last: a plain claim may take another backlog item, which then stalls on its own.
func wantNoPlainClaimOfHeld(h *harness) {
	h.t.Helper()
	if result, err := h.eng.ClaimPlan(ctx(), "planner", "", "laptop", "", ""); err == nil {
		if claim, _ := flow.PlanClaimFrom(result); claim.ItemID == "I1" {
			h.t.Fatal("plain plan claim took a held item")
		}
	}
}

func TestPlanningAskTimeoutParksAndKeepsHolding(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	id := planningAskTimedOut(h)
	result := h.ok(h.eng.Tick(ctx()))
	wantEventTypes(t, result, flow.EvItemParkedHeld)
	list, _ := h.eng.Transitions(flow.DefaultWorkstream, result.Events[0].Seq-1, 10)
	if len(list) == 0 || list[len(list)-1].Transition != "ask_timed_out" {
		t.Fatalf("transitions = %+v", list)
	}
	if item := h.item("I1"); item.Status != flow.ItemReady || !item.Front || item.PlanResume != flow.ResumeAskTimedOut {
		t.Fatalf("item = %+v", item)
	}
	wantItemHeld(h, id, flow.EvItemParkedHeld)
	parkedAt := itemFlag(h, id).ParkedAt
	flags := len(h.flagsCopy())
	for range 3 {
		h.clock.advance(h.cfg.AskTimeout + h.cfg.StallTimeout)
		wantEventTypes(t, h.ok(h.eng.Tick(ctx())))
		h.eng = h.reload()
		wantEventTypes(t, h.ok(h.eng.Tick(ctx())))
	}
	wantItemHeld(h, id, flow.EvItemParkedHeld)
	if !itemFlag(h, id).ParkedAt.Equal(parkedAt) || len(h.flagsCopy()) != flags {
		t.Fatal("hold changed across ticks and restart")
	}
	wantNoPlainClaimOfHeld(h)
	if n := countEvents(h, flow.EvFlagTimedOut) + countEvents(h, flow.EvItemParked); n != 0 {
		t.Fatalf("timed-out or plain park events = %d", n)
	}
}

func (h *harness) flagsCopy() map[string]flow.Flag {
	out := map[string]flow.Flag{}
	h.eng.View(func(s *flow.State) {
		for k, f := range s.Flags {
			out[k] = *f
		}
	})
	return out
}

func TestPlanningHoldLiftsWhenAnswered(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	id := planningAskTimedOut(h)
	h.ok(h.eng.Tick(ctx()))
	h.ok(h.eng.ResolveFlag(ctx(), "pat", "", id, "CSV"))
	next, _ := flow.PlanClaimFrom(h.ok(h.eng.ClaimPlan(ctx(), "planner", "", "laptop", "", "")))
	h.eng.View(func(s *flow.State) {
		history := s.Runs[next.RunID].PlanHistory
		if history.Reason != flow.ResumeAskTimedOut || len(history.Asks) != 1 || history.Asks[0].Answer != "CSV" {
			t.Fatalf("history = %+v", history)
		}
	})
}

func TestPlanningAskTimingOutAfterCriteriaChangeParksClaimable(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	id := planningAskTimedOut(h)
	h.clock.advance(-1)
	h.ok(h.eng.ReviseCriteria(ctx(), "pat", "", criteriaRequest("I1", 0, "the v2 endpoint is used")))
	h.clock.advance(1)
	wantEventTypes(t, h.ok(h.eng.Tick(ctx())), flow.EvFlagTimedOut, flow.EvItemParked)
	if f := itemFlag(h, id); !f.Closed || f.Outcome != "timed_out" || !f.ParkedAt.IsZero() {
		t.Fatal(f)
	}
	h.ok(h.eng.ClaimPlan(ctx(), "planner", "", "laptop", "", ""))
}

func TestStallOnlyPlanParkStaysClaimable(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	claim, _ := flow.PlanClaimFrom(h.ok(h.eng.ClaimPlan(ctx(), "planner", "", "laptop", "", "")))
	h.ok(h.eng.ReleaseRun(ctx(), "planner", "", claim.RunID))
	h.clock.advance(h.cfg.StallTimeout)
	wantEventTypes(t, h.ok(h.eng.Tick(ctx())), flow.EvItemParked)
	h.ok(h.eng.ClaimPlan(ctx(), "planner", "", "laptop", "", ""))
}

func TestAmendAskTimeoutParksAndKeepsHolding(t *testing.T) {
	h := amendHarness(t, false, false)
	id := amendAskTimedOut(h)
	wantEventTypes(t, h.ok(h.eng.Tick(ctx())), flow.EvAmendParkedHeld)
	if it := h.item("I1"); it.Amend == nil || it.Amend.Phase != "queued" || !it.Amend.Front {
		t.Fatalf("item = %+v", it)
	}
	wantItemHeld(h, id, flow.EvAmendParkedHeld)
	for range 3 {
		h.clock.advance(h.cfg.AskTimeout + h.cfg.StallTimeout)
		wantEventTypes(t, h.ok(h.eng.Tick(ctx())))
		h.eng = h.reload()
		wantEventTypes(t, h.ok(h.eng.Tick(ctx())))
	}
	wantItemHeld(h, id, flow.EvAmendParkedHeld)
	h.ok(h.eng.ResolveFlag(ctx(), "pat", "", id, "Use a record"))
	next, _ := claimAmend(h, "planner", "", "I1")
	h.eng.View(func(s *flow.State) {
		history := s.Runs[next.RunID].PlanHistory
		if history.Reason != "amend" || len(history.Asks) != 1 || history.Asks[0].Answer != "Use a record" {
			t.Fatalf("history = %+v", history)
		}
	})
}

func TestAmendHoldLiftsWhenThePlanChanges(t *testing.T) {
	h := amendHarness(t, false, false)
	id := amendAskTimedOut(h)
	h.ok(h.eng.Tick(ctx()))
	h.ok(h.eng.ReviseCriteria(ctx(), "pat", "", criteriaRequest("I1", 0, "the v2 endpoint is used")))
	wantEventTypes(t, h.ok(h.eng.Tick(ctx())), flow.EvFlagResolved)
	if f := itemFlag(h, id); !f.Closed || !strings.Contains(f.Answer, "criteria or plan changed") {
		t.Fatal(f)
	}
	claimAmend(h, "planner", "", "I1")
}

func TestStallOnlyAmendParkStaysClaimable(t *testing.T) {
	h := amendHarness(t, false, false)
	decideAmend(h, "", 2, "XML")
	claim, _ := claimAmend(h, "planner", "", "I1")
	h.ok(h.eng.ReleaseRun(ctx(), "planner", "", claim.RunID))
	h.clock.advance(h.cfg.StallTimeout)
	wantEventTypes(t, h.ok(h.eng.Tick(ctx())), flow.EvAmendParked)
	claimAmend(h, "planner", "", "I1")
}

func TestAmendHeldItemIsNotPulledByAPlainClaim(t *testing.T) {
	h := amendHarness(t, false, false)
	amendAskTimedOut(h)
	h.ok(h.eng.Tick(ctx()))
	wantNoPlainClaimOfHeld(h)
}

// The fixtures are event logs recorded on main before item_parked_held and amend_parked_held existed: an
// answer ask raised while planning (or amending) that timed out, closing the ask and parking the work.
func TestLogBeforeItemParkedHeldReplaysUnchanged(t *testing.T) {
	for _, c := range []struct{ name, park string }{
		{"pre_item_parked_held", flow.EvItemParked},
		{"pre_amend_parked_held", flow.EvAmendParked},
	} {
		t.Run(c.name, func(t *testing.T) {
			file, err := os.Open("testdata/" + c.name + ".jsonl")
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			state := flow.NewState()
			var types []string
			scanner := bufio.NewScanner(file)
			scanner.Buffer(make([]byte, 0, 1<<20), 1<<20)
			for scanner.Scan() {
				var event flow.Event
				if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
					t.Fatal(err)
				}
				if err := state.Apply(event); err != nil {
					t.Fatal(err)
				}
				types = append(types, event.Type)
			}
			if err := scanner.Err(); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(strings.Join(types, ","), flow.EvFlagTimedOut+","+c.park) {
				t.Fatalf("fixture lacks the old timeout park: %v", types)
			}
			got, err := json.MarshalIndent(state, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			want, err := os.ReadFile("testdata/" + c.name + ".golden.json")
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(append(got, '\n'), want) {
				t.Fatalf("old log replayed to a different state:\n%s", got)
			}
			for _, f := range state.Flags {
				if f.Subject.Kind == flow.SubjectItem && f.Ask == flow.AskAnswer && (!f.Closed || f.Outcome != "timed_out" || !f.ParkedAt.IsZero()) {
					t.Fatalf("flag = %+v", f)
				}
			}
		})
	}
}

func TestPlanStartDoesNotTakeAHeldItem(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(2)
	id := planningAskTimedOut(h)
	h.ok(h.eng.Tick(ctx()))
	if _, err := h.eng.StartPlan(ctx(), "pat", "", "", "I1"); flow.CodeOf(err) != flow.CodeConflict || !strings.Contains(err.Error(), id) {
		t.Fatalf("explicit plan start of a held item = %v", err)
	}
	h.ok(h.eng.StartPlan(ctx(), "pat", "", "", ""))
	if it := h.item("I1"); it.Status != flow.ItemReady || it.HoldsPlan {
		t.Fatalf("held item = %+v", it)
	}
	if it := h.item("I2"); it.Status != flow.ItemPlanning {
		t.Fatalf("plain plan start took %+v, want I2", it)
	}
	h.ok(h.eng.ResolveFlag(ctx(), "pat", "", id, "CSV"))
	h.ok(h.eng.StartPlan(ctx(), "pat", "", "", "I1"))
}

func TestPlanningHoldLiftsWhenTheCriteriaChange(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	id := planningAskTimedOut(h)
	h.ok(h.eng.Tick(ctx()))
	h.ok(h.eng.ReviseCriteria(ctx(), "pat", "", criteriaRequest("I1", 0, "the v2 endpoint is used")))
	wantEventTypes(t, h.ok(h.eng.Tick(ctx())), flow.EvFlagResolved)
	if f := itemFlag(h, id); !f.Closed || !strings.Contains(f.Answer, "criteria or plan changed") {
		t.Fatal(f)
	}
	h.ok(h.eng.ClaimPlan(ctx(), "planner", "", "laptop", "", "I1"))
}

func TestReadyItemCriteriaStayFixedWithoutAHold(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	if _, err := h.eng.ReviseCriteria(ctx(), "pat", "", criteriaRequest("I1", 0, "the v2 endpoint is used")); flow.CodeOf(err) != flow.CodeConflict {
		t.Fatalf("revising a ready item's criteria = %v", err)
	}
}
