package flow_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

const unknownAfterRefusal = "item ACME-1 lists after ACME-9, which is not a reference to any item Metronome holds; " + afterRefusalForm

func unknownAfterSpecs() []flow.SliceSpec {
	return []flow.SliceSpec{{Title: "slice 1", Repo: "acme/app", AfterItems: []string{"ACME-9"}}}
}

type planRun struct {
	id     string
	scoped context.Context
}

func (h *harness) claimPlanRun() planRun {
	h.t.Helper()
	claim, result := claimAmend(h, "planner", "", "I1")
	return planRun{id: claim.RunID, scoped: amendToken(h, result)}
}

func (h *harness) proposeThroughRun(run planRun, requestID string, specs []flow.SliceSpec, decisions []flow.PlanDecision) error {
	h.t.Helper()
	_, err := h.eng.ProposeRunPlan(run.scoped, "planner", requestID, run.id, "I1", specs, decisions)
	return err
}

func (h *harness) giveUpPlanRun(run planRun, reason string) {
	h.t.Helper()
	h.ok(h.eng.ReleaseRunGivingUp(run.scoped, "planner", "", run.id, false, false, flow.GiveUp{Reason: reason, ActNext: flow.ActNextRunner}))
}

func (h *harness) invalidPlanStreak() int {
	h.t.Helper()
	return h.item("I1").InvalidPlanStreak
}

func (h *harness) refusedPlanRun(t *testing.T) planRun {
	t.Helper()
	run := h.claimPlanRun()
	err := h.proposeThroughRun(run, "", unknownAfterSpecs(), nil)
	if got := afterRefusalMessage(t, err); got != unknownAfterRefusal {
		t.Fatalf("refusal = %q", got)
	}
	h.giveUpPlanRun(run, "invalid plan: "+unknownAfterRefusal)
	return run
}

func invalidPlanHarness(t *testing.T) *harness {
	h := newHarness(t, nil)
	h.backlog(1)
	h.ok(h.eng.StartPlan(ctx(), "pat", "", "", "I1"))
	return h
}

func TestInvalidPlanRefusalIsStoredOnTheRun(t *testing.T) {
	h := invalidPlanHarness(t)
	run := h.claimPlanRun()
	before := h.eng.LastSeq()
	err := h.proposeThroughRun(run, "propose-1", unknownAfterSpecs(), nil)
	if got := afterRefusalMessage(t, err); got != unknownAfterRefusal {
		t.Fatalf("refusal = %q", got)
	}
	events := h.eng.EventsAfter(before, 10)
	if len(events) != 1 || events[0].Type != flow.EvPlanRefused {
		t.Fatalf("a refused run proposal recorded %+v, want one plan_refused", events)
	}
	var payload map[string]string
	if err := json.Unmarshal(events[0].Data, &payload); err != nil || payload["run_id"] != run.id || payload["item_id"] != "I1" || payload["message"] != unknownAfterRefusal {
		t.Fatalf("plan_refused = %s (%v)", events[0].Data, err)
	}
	if r := h.run(run.id); r.Closed || r.InvalidPlan != unknownAfterRefusal {
		t.Fatalf("refused run = %+v", r)
	}
	if it := h.item("I1"); it.Status != flow.ItemPlanning || it.PlanRunID != run.id || it.InvalidPlanStreak != 0 {
		t.Fatalf("a refusal on an open run changed the item: %+v", it)
	}

	err = h.proposeThroughRun(run, "propose-1", unknownAfterSpecs(), nil)
	if got := afterRefusalMessage(t, err); got != unknownAfterRefusal {
		t.Fatalf("retried request = %v, want the stored refusal", err)
	}
	if h.eng.LastSeq() != before+1 {
		t.Fatal("a retried refused request recorded again")
	}

	h.giveUpPlanRun(run, "invalid plan: "+unknownAfterRefusal)
	if got := h.invalidPlanStreak(); got != 1 {
		t.Fatalf("streak = %d, want 1", got)
	}
	h.eng = h.reload()
	if r := h.run(run.id); !r.Closed || r.ClosedReason != flow.CloseReleased || r.InvalidPlan != unknownAfterRefusal || h.invalidPlanStreak() != 1 {
		t.Fatalf("replayed run = %+v, streak %d", r, h.invalidPlanStreak())
	}
}

// A refusal is not bound to the request ID: a corrected plan resent under the same request ID is validated afresh
// and accepted, not answered with the stored refusal.
func TestInvalidPlanRefusalDoesNotReplayForACorrectedPlan(t *testing.T) {
	h := invalidPlanHarness(t)
	run := h.claimPlanRun()
	err := h.proposeThroughRun(run, "propose-1", unknownAfterSpecs(), nil)
	if got := afterRefusalMessage(t, err); got != unknownAfterRefusal {
		t.Fatalf("refusal = %q", got)
	}
	if err := h.proposeThroughRun(run, "propose-1", []flow.SliceSpec{{Title: "slice 1", Repo: "acme/app"}}, nil); err != nil {
		t.Fatalf("corrected plan under the same request ID = %v, want it accepted", err)
	}
	if r := h.run(run.id); !r.Closed || r.ClosedReason != flow.CloseProposed {
		t.Fatalf("run after corrected plan = %+v", r)
	}
	if got := h.invalidPlanStreak(); got != 0 {
		t.Fatalf("streak = %d, want 0 after an accepted plan", got)
	}
}

func TestInvalidPlanRefusalCoversPlanContent(t *testing.T) {
	for _, c := range []struct {
		name  string
		specs []flow.SliceSpec
		want  string
	}{
		{"no slices", nil, "a plan needs at least one slice"},
		{"missing repo", []flow.SliceSpec{{Title: "slice 1"}}, "slice 1 needs a title and a repo"},
		{"after out of range", dependencySpecs([]int{3}), "slice 1 lists after 3, but the plan has 1 slices"},
		{"cycle", dependencySpecs([]int{2}, []int{1}), "slices 1 and 2 wait on each other in a cycle; after must not loop"},
		{"after_items", unknownAfterSpecs(), unknownAfterRefusal},
		{"repo not allowed", []flow.SliceSpec{{Title: "slice 1", Repo: "acme/other"}}, `repo "acme/other" is invalid or not in allowed repos [acme/app]`},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := invalidPlanHarness(t)
			h.ok(h.eng.SetWorkstreamRepos(ctx(), "operator", "", flow.DefaultWorkstream, []string{"acme/app"}))
			run := h.claimPlanRun()
			err := h.proposeThroughRun(run, "", c.specs, nil)
			if flow.CodeOf(err) != flow.CodeInvalid {
				t.Fatal(err)
			}
			if r := h.run(run.id); r.InvalidPlan != c.want {
				t.Fatalf("stored refusal = %q, want %q", r.InvalidPlan, c.want)
			}
			h.giveUpPlanRun(run, "")
			if got := h.invalidPlanStreak(); got != 1 {
				t.Fatalf("streak = %d, want 1", got)
			}
		})
	}
}

func TestInvalidPlanRefusalIsRedacted(t *testing.T) {
	h := invalidPlanHarness(t)
	secret := "ghp_" + strings.Repeat("A", 36)
	run := h.claimPlanRun()
	specs := []flow.SliceSpec{{Title: "slice 1", Repo: "acme/app", AfterItems: []string{"acme/" + secret + "#1"}}}
	if err := h.proposeThroughRun(run, "", specs, nil); flow.CodeOf(err) != flow.CodeInvalid {
		t.Fatal(err)
	}
	for _, ev := range h.eng.EventsAfter(0, 1000) {
		if strings.Contains(string(ev.Data), secret) {
			t.Fatalf("event %s stored the credential: %s", ev.Type, ev.Data)
		}
	}
	r := h.run(run.id)
	shown, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	if r.InvalidPlan == "" || strings.Contains(r.InvalidPlan, secret) || strings.Contains(string(shown), secret) || !strings.Contains(r.InvalidPlan, "[redacted]") {
		t.Fatalf("stored refusal = %q, shown %s", r.InvalidPlan, shown)
	}
}

func TestOtherCausesDoNotCarryTheInvalidPlanFact(t *testing.T) {
	h := invalidPlanHarness(t)
	h.refusedPlanRun(t)

	lookalike := h.claimPlanRun()
	h.giveUpPlanRun(lookalike, "invalid plan: "+unknownAfterRefusal)

	nonContent := h.claimPlanRun()
	decisions := []flow.PlanDecision{{Question: "", Assumed: "CSV"}}
	if err := h.proposeThroughRun(nonContent, "", dependencySpecs(nil), decisions); flow.CodeOf(err) != flow.CodeInvalid {
		t.Fatalf("invalid decision = %v", err)
	}
	if err := h.proposeThroughRun(nonContent, "", unknownAfterSpecs(), nil); flow.CodeOf(err) != flow.CodeInvalid {
		t.Fatal(err)
	}
	h.giveUpPlanRun(nonContent, "invalid plan: decision 1 needs a question")
	if r := h.run(nonContent.id); r.InvalidPlan != unknownAfterRefusal {
		t.Fatalf("content refusal after a non-content one = %q", r.InvalidPlan)
	}

	decisionOnly := h.claimPlanRun()
	if err := h.proposeThroughRun(decisionOnly, "", dependencySpecs(nil), decisions); flow.CodeOf(err) != flow.CodeInvalid {
		t.Fatal(err)
	}
	if _, err := h.eng.ProposeRunPlan(decisionOnly.scoped, "planner", "", decisionOnly.id, "I2", unknownAfterSpecs(), nil); flow.CodeOf(err) != flow.CodeConflict {
		t.Fatalf("wrong item = %v", err)
	}
	h.giveUpPlanRun(decisionOnly, "invalid plan: "+unknownAfterRefusal)

	expired := h.claimPlanRun()
	h.clock.advance(h.cfg.Lease + time.Second)
	h.ok(h.eng.Tick(ctx()))

	for _, id := range []string{lookalike.id, decisionOnly.id, expired.id} {
		if r := h.run(id); !r.Closed || r.InvalidPlan != "" {
			t.Fatalf("run %s carries the invalid-plan fact: %+v", id, r)
		}
	}
	if r := h.run(lookalike.id); !strings.HasPrefix(r.GiveUpReason, "invalid plan: item ACME-1 lists after ACME-9") {
		t.Fatalf("lookalike give-up = %q", r.GiveUpReason)
	}
	if r := h.run(expired.id); r.ClosedReason != flow.CloseLeaseExpired {
		t.Fatalf("expired run = %+v", r)
	}
	if got := h.invalidPlanStreak(); got != 2 {
		t.Fatalf("streak = %d, want 2: only the two refused runs count", got)
	}
}

func TestInvalidPlanStreakResetsOnAnAcceptedProposal(t *testing.T) {
	h := invalidPlanHarness(t)
	h.refusedPlanRun(t)
	h.refusedPlanRun(t)
	if got := h.invalidPlanStreak(); got != 2 {
		t.Fatalf("streak = %d, want 2", got)
	}
	run := h.claimPlanRun()
	if err := h.proposeThroughRun(run, "", unknownAfterSpecs(), nil); flow.CodeOf(err) != flow.CodeInvalid {
		t.Fatal(err)
	}
	if got := h.invalidPlanStreak(); got != 2 {
		t.Fatalf("a refusal on an open run moved the streak to %d", got)
	}
	if err := h.proposeThroughRun(run, "", dependencySpecs(nil), nil); err != nil {
		t.Fatal(err)
	}
	if r := h.run(run.id); r.ClosedReason != flow.CloseProposed {
		t.Fatalf("run = %+v", r)
	}
	if got := h.invalidPlanStreak(); got != 0 {
		t.Fatalf("streak after an accepted proposal = %d, want 0", got)
	}
	h.eng = h.reload()
	if got := h.invalidPlanStreak(); got != 0 {
		t.Fatalf("replayed streak = %d, want 0", got)
	}
}

func TestInvalidPlanStreakIgnoresOtherCloses(t *testing.T) {
	h := invalidPlanHarness(t)
	h.refusedPlanRun(t)
	steps := []struct {
		name  string
		close func()
	}{
		{"released", func() {
			run := h.claimPlanRun()
			h.ok(h.eng.ReleaseRun(run.scoped, "planner", "", run.id))
		}},
		{"runner give-up", func() { h.giveUpPlanRun(h.claimPlanRun(), "command exited 1") }},
		{"lease expired", func() {
			h.claimPlanRun()
			h.clock.advance(h.cfg.Lease + time.Second)
			h.ok(h.eng.Tick(ctx()))
		}},
		{"non-content refusal", func() {
			run := h.claimPlanRun()
			decisions := []flow.PlanDecision{{Question: "", Assumed: "CSV"}}
			if err := h.proposeThroughRun(run, "", dependencySpecs(nil), decisions); flow.CodeOf(err) != flow.CodeInvalid {
				t.Fatal(err)
			}
			h.giveUpPlanRun(run, "invalid plan: decision 1 needs a question")
		}},
	}
	for _, step := range steps {
		step.close()
		if got := h.invalidPlanStreak(); got != 1 {
			t.Fatalf("after a %s close the streak is %d, want 1", step.name, got)
		}
	}
	h.refusedPlanRun(t)
	if got := h.invalidPlanStreak(); got != 2 {
		t.Fatalf("streak = %d, want 2: other closes neither add nor reset", got)
	}
}

func TestHandProposalRefusalRecordsNothing(t *testing.T) {
	h := invalidPlanHarness(t)
	before := h.eng.LastSeq()
	if _, err := h.eng.ProposePlan(ctx(), "pat", "", "I1", unknownAfterSpecs(), ""); flow.CodeOf(err) != flow.CodeInvalid {
		t.Fatal(err)
	}
	if h.eng.LastSeq() != before {
		t.Fatal("a refused hand proposal, which has no run, recorded an event")
	}
}

// The fixture is an event log recorded before plan_refused existed: three planning runs on I1 whose proposals the
// engine refused as invalid, each given up by the runner with an "invalid plan:" reason.
func TestLogBeforeInvalidPlanFactReplaysUnchanged(t *testing.T) {
	file, err := os.Open("testdata/pre_invalid_plan_fact.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	state := flow.NewState()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 0, 1<<20), 1<<20)
	refusedText := 0
	for scanner.Scan() {
		var event flow.Event
		if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
			t.Fatal(err)
		}
		if event.Type == flow.EvPlanRefused {
			t.Fatal("fixture already holds plan_refused")
		}
		if event.Type == flow.EvRunClosed && strings.Contains(string(event.Data), `"give_up_reason":"invalid plan: `) {
			refusedText++
		}
		if err := state.Apply(event); err != nil {
			t.Fatal(err)
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	if refusedText != 3 {
		t.Fatalf("fixture has %d invalid-plan give-ups, want 3", refusedText)
	}
	got, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("testdata/pre_invalid_plan_fact.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(append(got, '\n'), want) {
		t.Fatalf("old log replayed to a different state:\n%s", got)
	}
	for _, id := range []string{"R1", "R2", "R3"} {
		if r := state.Runs[id]; r.ClosedReason != flow.CloseReleased || r.InvalidPlan != "" || !strings.HasPrefix(r.GiveUpReason, "invalid plan: ") {
			t.Fatalf("old run %s = %+v", id, r)
		}
	}
	if it := state.Items["I1"]; it.InvalidPlanStreak != 0 {
		t.Fatalf("old give-up text counted toward the streak: %d", it.InvalidPlanStreak)
	}
}

func TestReleaseChoiceRefusalDoesNotCarryTheInvalidPlanFact(t *testing.T) {
	h := invalidPlanHarness(t)
	h.refusedPlanRun(t)
	run := h.claimPlanRun()
	before := h.eng.LastSeq()
	bad := flow.ReleaseChoice{New: &flow.ReleaseSpec{Name: "Smart replies", Owner: "margaret", Hypothesis: "Replies are faster."}, Slices: []int{2}}
	_, err := h.eng.ProposeRunPlanWithRelease(run.scoped, "planner", "", run.id, "I1", dependencySpecs(nil), nil, &bad, false)
	if flow.CodeOf(err) != flow.CodeInvalid || !strings.Contains(err.Error(), "the release tags slice 2, but the plan has 1 slices") {
		t.Fatalf("release tagging a missing slice = %v", err)
	}
	if h.eng.LastSeq() != before {
		t.Fatalf("a release-choice refusal recorded %+v", h.eng.EventsAfter(before, 10))
	}
	if r := h.run(run.id); r.InvalidPlan != "" {
		t.Fatalf("a release-choice refusal set the invalid-plan fact: %q", r.InvalidPlan)
	}
	h.giveUpPlanRun(run, "invalid plan: the release tags slice 2, but the plan has 1 slices")
	if got := h.invalidPlanStreak(); got != 1 {
		t.Fatalf("streak = %d, want 1: a release-choice refusal neither adds nor resets", got)
	}
}

func TestInvalidPlanRefusalIsBoundedLikeAGiveUpReason(t *testing.T) {
	h := invalidPlanHarness(t)
	run := h.claimPlanRun()
	specs := []flow.SliceSpec{{Title: "slice 1", Repo: "acme/" + strings.Repeat("a", 2*flow.GiveUpReasonLimit) + "!"}}
	if err := h.proposeThroughRun(run, "", specs, nil); flow.CodeOf(err) != flow.CodeInvalid {
		t.Fatal(err)
	}
	r := h.run(run.id)
	if r.InvalidPlan == "" || len(r.InvalidPlan) > flow.GiveUpReasonLimit || !strings.HasPrefix(r.InvalidPlan, `repo "acme/aaa`) {
		t.Fatalf("stored refusal is %d bytes, want 1..%d: %q", len(r.InvalidPlan), flow.GiveUpReasonLimit, r.InvalidPlan)
	}
}
