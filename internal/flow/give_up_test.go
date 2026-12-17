package flow_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
)

func (h *harness) run(id string) flow.Run {
	h.t.Helper()
	var out flow.Run
	h.eng.View(func(s *flow.State) { out = *s.Runs[id] })
	return out
}

func TestReleaseRecordsGiveUpReasonAndActNext(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	c := h.claim("laptop")
	h.ok(h.eng.ReleaseRunGivingUp(ctx(), "laptop", "", c.RunID, false, false, flow.GiveUp{Reason: "  Needs repo access  ", ActNext: flow.ActNextOperator}))
	if r := h.run(c.RunID); !r.Closed || r.ClosedReason != flow.CloseReleased || r.GiveUpReason != "Needs repo access" || r.ActNext != flow.ActNextOperator {
		t.Fatalf("give-up not recorded: %+v", r)
	}
	again := h.claim("laptop")
	h.ok(h.eng.ReleaseRun(ctx(), "laptop", "", again.RunID))
	if r := h.run(again.RunID); r.GiveUpReason != "" || r.ActNext != flow.ActNextRunner {
		t.Fatalf("a release without a reason must record an empty reason and act_next runner: %+v", r)
	}
	h.eng = h.reload()
	if r := h.run(c.RunID); r.GiveUpReason != "Needs repo access" || r.ActNext != flow.ActNextOperator {
		t.Fatalf("give-up lost on reload: %+v", r)
	}
}

func TestReleaseRejectsInvalidGiveUp(t *testing.T) {
	token := flow.RunTokenPrefix + "R1_" + strings.Repeat("a", 43)
	cases := map[string]flow.GiveUp{
		"over-long":      {Reason: strings.Repeat("x", flow.GiveUpReasonLimit+1)},
		"newline":        {Reason: "first line\nsecond line"},
		"control":        {Reason: "bell\a"},
		"line separator": {Reason: "one\u2028two"},
		"invalid utf-8":  {Reason: "bad \xff"},
		"run token":      {Reason: "use " + token},
		"github token":   {Reason: "token ghp_" + strings.Repeat("A", 36)},
		"unsafe":         {Reason: "mentions opaque-example"},
		"act_next":       {Reason: "fine", ActNext: "reviewer"},
	}
	for name, giveUp := range cases {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, func(cfg *flow.Config) {
				cfg.SafeIdentity = func(value string) bool { return !strings.Contains(value, "opaque-example") }
			})
			h.backlog(1)
			h.approvedItem("I1", 1)
			c := h.claim("laptop")
			_, err := h.eng.ReleaseRunGivingUp(ctx(), "laptop", "", c.RunID, false, false, giveUp)
			wantCode(t, err, flow.CodeInvalid)
			if giveUp.Reason != "" && strings.Contains(err.Error(), giveUp.Reason) {
				t.Fatalf("rejection reflected the reason: %v", err)
			}
			if r := h.run(c.RunID); r.Closed {
				t.Fatalf("rejected give-up closed the run: %+v", r)
			}
			h.ok(h.eng.ReleaseRunGivingUp(ctx(), "laptop", "", c.RunID, false, false, flow.GiveUp{Reason: "retry with a clean reason"}))
			if r := h.run(c.RunID); !r.Closed || r.GiveUpReason != "retry with a clean reason" {
				t.Fatalf("retry after rejection: %+v", r)
			}
		})
	}
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	c := h.claim("laptop")
	h.ok(h.eng.ReleaseRunGivingUp(ctx(), "laptop", "", c.RunID, false, false, flow.GiveUp{Reason: " " + strings.Repeat("y", flow.GiveUpReasonLimit) + " ", ActNext: flow.ActNextOwner}))
	if r := h.run(c.RunID); len(r.GiveUpReason) != flow.GiveUpReasonLimit || r.ActNext != flow.ActNextOwner {
		t.Fatalf("a %d-byte reason after trimming must be accepted: %d %q", flow.GiveUpReasonLimit, len(r.GiveUpReason), r.ActNext)
	}
}

func TestGiveUpReasonIsInformationOnly(t *testing.T) {
	scenario := func(giveUp flow.GiveUp) *harness {
		h := newHarness(t, nil)
		h.backlog(2)
		h.approvedItem("I1", 2)
		first := h.claim("laptop")
		h.ok(h.eng.ReleaseRunGivingUp(ctx(), "laptop", "", first.RunID, false, false, giveUp))
		resumed := h.claim("laptop")
		if resumed.SliceID != first.SliceID {
			h.t.Fatalf("dropped slice was not resumed first: %s then %s", first.SliceID, resumed.SliceID)
		}
		h.ok(h.eng.ReleaseRunGivingUp(ctx(), "laptop", "", resumed.RunID, false, false, giveUp))
		h.ok(h.eng.StartPlan(ctx(), "test", "", "", "I2"))
		plan, ok := flow.PlanClaimFrom(h.ok(h.eng.ClaimPlan(ctx(), "planner", "", "laptop", "", "I2")))
		if !ok {
			h.t.Fatal("no planning claim")
		}
		h.ok(h.eng.ReleaseRunGivingUp(ctx(), "planner", "", plan.RunID, false, false, giveUp))
		h.ok(h.eng.ProposePlan(ctx(), "test", "", "I2", []flow.SliceSpec{{Title: "Export", Repo: "acme/app", Approvers: []string{"rev"}}}, ""))
		return h
	}
	state := func(h *harness) string {
		var out []byte
		h.eng.View(func(s *flow.State) {
			for _, r := range s.Runs {
				r.GiveUpReason, r.ActNext = "", ""
			}
			out, _ = json.Marshal(s)
		})
		return string(out)
	}
	plain := scenario(flow.GiveUp{})
	reasoned := scenario(flow.GiveUp{Reason: "Blocked on credentials", ActNext: flow.ActNextOwner})
	for _, id := range []string{"R1", "R2", "R3"} {
		if r := reasoned.run(id); r.GiveUpReason != "Blocked on credentials" || r.ActNext != flow.ActNextOwner {
			t.Fatalf("reasoned run %s: %+v", id, r)
		}
	}
	sl := plain.slice("I1.1")
	if sl.Resume != flow.ResumeDropped || sl.StalledAt.IsZero() {
		t.Fatalf("dropped slice is not waiting to resume: %+v", sl)
	}
	if got := reasoned.slice("I1.1"); got.Resume != sl.Resume || !got.StalledAt.Equal(sl.StalledAt) {
		t.Fatalf("a reason changed resume: %+v vs %+v", got, sl)
	}
	if !reflect.DeepEqual(plain.usage(), reasoned.usage()) {
		t.Fatalf("a reason changed slot usage: %+v vs %+v", plain.usage(), reasoned.usage())
	}
	if plain.item("I2").Status != reasoned.item("I2").Status || len(plain.inbox("pat")) != len(reasoned.inbox("pat")) {
		t.Fatalf("a reason changed the plan gate: %s vs %s", plain.item("I2").Status, reasoned.item("I2").Status)
	}
	if a, b := state(plain), state(reasoned); a != b {
		t.Fatalf("a reason changed state beyond the give-up fields:\n%s\n%s", a, b)
	}
}
