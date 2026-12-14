package flow_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

func (h *harness) stageRunners(ws, stage string) flow.StageRunners {
	h.t.Helper()
	runners, err := h.eng.StageRunners(ws, stage)
	if err != nil {
		h.t.Fatal(err)
	}
	return runners
}

func TestRunnerCheckInRecordsNameOwnerStageAndTime(t *testing.T) {
	h := refineHarness(t, flow.PartialLimits{})
	checkIn := func(actor, runner, ws string) flow.Result {
		t.Helper()
		return h.ok(h.eng.CheckIn(ctx(), actor, "", flow.CheckInRequest{Runner: runner, Workstream: ws, Stage: flow.StageRefine}))
	}
	first := checkIn("pat", "laptop", "team")
	if got := eventTypes(first.Events); !slices.Equal(got, []string{flow.EvRunnerCheckedIn}) || first.Events[0].Actor != "pat" {
		t.Fatalf("check-in events = %v", first.Events)
	}
	at := h.clock.Now()
	want := []flow.RunnerCheckIn{{Workstream: "team", Stage: flow.StageRefine, Runner: "laptop", Owner: "pat", LastCheckIn: at}}
	if got := h.stageRunners("team", flow.StageRefine).CheckIns; !slices.Equal(got, want) {
		t.Fatalf("check-ins = %+v", got)
	}

	h.clock.advance(flow.CheckInRefresh - time.Second)
	if again := checkIn("pat", "laptop", "team"); len(again.Events) != 0 {
		t.Fatalf("a check-in within %s wrote %v", flow.CheckInRefresh, again.Events)
	}
	h.clock.advance(time.Second)
	checkIn("pat", "laptop", "team")
	checkIn("lee", "desktop", "")
	h.ok(h.eng.CheckIn(ctx(), "pat", "", flow.CheckInRequest{Runner: "laptop", Workstream: "team", Stage: flow.StagePlan}))

	h.eng = h.reload()
	got := h.stageRunners("team", flow.StageRefine).CheckIns
	if len(got) != 2 || got[0].Runner != "desktop" || got[0].Owner != "lee" || got[0].Workstream != "" ||
		got[1].Runner != "laptop" || got[1].Owner != "pat" || !got[1].LastCheckIn.Equal(h.clock.Now()) {
		t.Fatalf("refine check-ins after reload = %+v", got)
	}
	if plan := h.stageRunners("team", flow.StagePlan).CheckIns; len(plan) != 1 || plan[0].Stage != flow.StagePlan {
		t.Fatalf("plan check-ins = %+v", plan)
	}
	if other := h.stageRunners("default", flow.StageRefine).CheckIns; len(other) != 1 || other[0].Runner != "desktop" {
		t.Fatalf("a check-in naming no workstream should show in every workstream, and team's only in team: %+v", other)
	}
}

func TestRunnerCheckInValidation(t *testing.T) {
	h := refineHarness(t, flow.PartialLimits{})
	for _, tc := range []struct {
		req  flow.CheckInRequest
		code flow.ErrorCode
	}{
		{flow.CheckInRequest{Workstream: "team", Stage: flow.StageRefine}, flow.CodeInvalid},
		{flow.CheckInRequest{Runner: " laptop", Workstream: "team", Stage: flow.StageRefine}, flow.CodeInvalid},
		{flow.CheckInRequest{Runner: "laptop", Workstream: "team", Stage: "review"}, flow.CodeInvalid},
		{flow.CheckInRequest{Runner: "laptop", Workstream: "missing", Stage: flow.StageRefine}, flow.CodeNotFound},
	} {
		_, err := h.eng.CheckIn(ctx(), "pat", "", tc.req)
		wantCode(t, err, tc.code)
	}
	_, err := h.eng.StageRunners("team", "backlog")
	wantCode(t, err, flow.CodeInvalid)
	_, err = h.eng.StageRunners("missing", flow.StageRefine)
	wantCode(t, err, flow.CodeNotFound)
}

func TestRunnerCheckInNeedsAWorkstreamRoleUnderSignIn(t *testing.T) {
	h := newHarness(t, func(cfg *flow.Config) { cfg.SignIn = true })
	h.workstream("team", flow.PartialLimits{})
	before := h.eng.LastSeq()
	_, err := h.eng.CheckIn(ctx(), "stranger", "", flow.CheckInRequest{Runner: "laptop", Workstream: "team", Stage: flow.StageRefine})
	wantCode(t, err, flow.CodeForbidden)
	_, err = h.eng.CheckIn(ctx(), "stranger", "", flow.CheckInRequest{Runner: "laptop", Stage: flow.StageRefine})
	wantCode(t, err, flow.CodeForbidden)
	if h.eng.LastSeq() != before {
		t.Fatal("a refused check-in wrote events")
	}
	h.ok(h.eng.CheckIn(ctx(), "pat", "", flow.CheckInRequest{Runner: "laptop", Workstream: "team", Stage: flow.StageRefine}))
}

func TestHostedDispatchersDoNotCheckIn(t *testing.T) {
	h := refineHarness(t, flow.PartialLimits{})
	hosted := flow.WithDispatcher(ctx(), flow.DispatcherRef{Workstream: "team", Name: "cloud", Origin: "stored", Revision: 1})
	if res := h.ok(h.eng.CheckIn(hosted, "pat", "", flow.CheckInRequest{Runner: "cloud-runner", Workstream: "team", Stage: flow.StageRefine})); len(res.Events) != 0 {
		t.Fatalf("hosted dispatcher check-in wrote %v", res.Events)
	}
}

func TestStageRunnersListsTheStagesDispatchersWithFreeSlots(t *testing.T) {
	h := refineHarness(t, flow.PartialLimits{})
	add := func(name, stage, runner string, concurrency int) int64 {
		t.Helper()
		spec := flow.DefaultDispatcherSpec()
		spec.Name, spec.Command, spec.Runner, spec.Stage, spec.Concurrency = name, "worker", runner, stage, concurrency
		return h.ok(h.eng.AddDispatcher(ctx(), "pat", "", "team", spec)).Events[0].Seq
	}
	revision := add("cloud", flow.StageRefine, "cloud-runner", 3)
	add("large", flow.StageRefine, "cloud-runner-large", 1)
	add("builder", flow.StageExecute, "builder", 2)
	item := h.stageItem("team", "ACME-1", 1)
	ref := flow.DispatcherRef{Workstream: "team", Name: "cloud", Origin: "stored", Revision: revision}
	h.ok(h.eng.ClaimRefine(flow.WithDispatcher(ctx(), ref), "pat", "", flow.RefineClaimRequest{Runner: "cloud-runner", Workstream: "team", Item: item}))
	h.ok(h.eng.PauseDispatcher(ctx(), "pat", "", "team", "large"))

	got := h.stageRunners("team", flow.StageRefine)
	want := []flow.StageDispatcher{
		{Name: "cloud", Runner: "cloud-runner", Concurrency: 3, OpenRuns: 1, Free: 2},
		{Name: "large", Runner: "cloud-runner-large", Concurrency: 1, Paused: true},
	}
	if got.Workstream != "team" || got.Stage != flow.StageRefine || !slices.Equal(got.Dispatchers, want) || len(got.CheckIns) != 0 {
		t.Fatalf("refine runners = %+v", got)
	}
	if execute := h.stageRunners("team", flow.StageExecute).Dispatchers; len(execute) != 1 || execute[0].Name != "builder" || execute[0].Free != 2 {
		t.Fatalf("execute dispatchers = %+v", execute)
	}
}

func TestAssigningARunnerThatNeverCheckedInWarns(t *testing.T) {
	h := refineHarness(t, flow.PartialLimits{})
	item := h.stageItem("team", "ACME-1", 1)
	warned := func(res flow.Result) bool {
		return slices.ContainsFunc(res.Notes, func(note string) bool { return strings.Contains(note, "has never checked in") })
	}
	if res := h.ok(h.eng.Assign(ctx(), "pat", "", item, "ghost")); !warned(res) || len(res.Events) != 1 {
		t.Fatalf("assigning an unknown runner: %+v", res)
	}
	h.ok(h.eng.CheckIn(ctx(), "pat", "", flow.CheckInRequest{Runner: "laptop", Workstream: "team", Stage: flow.StageRefine}))
	if res := h.ok(h.eng.Assign(ctx(), "pat", "", item, "laptop")); warned(res) {
		t.Fatalf("assigning a runner that checked in warned: %v", res.Notes)
	}
	spec := flow.DefaultDispatcherSpec()
	spec.Name, spec.Command, spec.Runner, spec.Stage = "cloud", "worker", "cloud-runner", flow.StageRefine
	h.ok(h.eng.AddDispatcher(ctx(), "pat", "", "team", spec))
	if res := h.ok(h.eng.Assign(ctx(), "pat", "", item, "cloud-runner")); warned(res) {
		t.Fatalf("assigning a dispatcher's runner warned: %v", res.Notes)
	}
}

func TestAssigningAnInstanceFileDispatchersRunnerDoesNotWarn(t *testing.T) {
	h := newHarness(t, func(cfg *flow.Config) {
		cfg.Loops = loopTestPolicy{}
		cfg.DispatcherRunners = map[string]bool{"file-runner": true}
	})
	h.workstream("team", flow.PartialLimits{})
	h.ok(h.eng.SetWorkstreamStages(ctx(), "pat", "", "team", refineStages, nil))
	first, second := h.stageItem("team", "ACME-1", 1), h.stageItem("team", "ACME-2", 2)
	if res := h.ok(h.eng.Assign(ctx(), "pat", "", first, "file-runner")); len(res.Notes) != 0 || len(res.Events) != 1 {
		t.Fatalf("assigning an instance-file dispatcher's runner: %+v", res)
	}
	if res := h.ok(h.eng.StartRefineAssigning(ctx(), "pat", "", "team", second, flow.RefineStartAssignment{Runner: "file-runner"})); len(res.Notes) != 0 {
		t.Fatalf("choosing an instance-file dispatcher's runner to refine warned: %v", res.Notes)
	}
}

func TestChoosingWhoRefinesAssignsAndStartsTogether(t *testing.T) {
	h := refineHarness(t, flow.PartialLimits{Refine: intp(1)})
	full, held, other := h.stageItem("team", "ACME-1", 1), h.stageItem("team", "ACME-2", 2), h.stageItem("team", "ACME-3", 3)
	h.ok(h.eng.Assign(ctx(), "pat", "", held, "laptop"))
	h.ok(h.eng.StartRefine(ctx(), "pat", "", "team", full))
	assignment := func(id string) (flow.ItemStatus, *flow.Assignment) {
		var status flow.ItemStatus
		var a *flow.Assignment
		h.eng.View(func(s *flow.State) {
			it := s.Items[id]
			status = it.Status
			if it.Assignment != nil {
				copied := *it.Assignment
				a = &copied
			}
		})
		return status, a
	}
	_, original := assignment(held)

	before := h.eng.LastSeq()
	_, err := h.eng.StartRefineAssigning(ctx(), "operator", "", "team", held, flow.RefineStartAssignment{Runner: "cloud-runner"})
	wantCode(t, err, flow.CodeNoCapacity)
	_, err = h.eng.StartRefineAssigning(ctx(), "operator", "", "team", held, flow.RefineStartAssignment{Unassign: true})
	wantCode(t, err, flow.CodeNoCapacity)
	_, err = h.eng.StartRefineAssigning(ctx(), "lee", "", "team", other, flow.RefineStartAssignment{Runner: "lee-laptop"})
	wantCode(t, err, flow.CodeForbidden)
	_, err = h.eng.StartRefineAssigning(ctx(), "pat", "", "team", other, flow.RefineStartAssignment{Runner: "laptop", Unassign: true})
	wantCode(t, err, flow.CodeInvalid)
	if h.eng.LastSeq() != before {
		t.Fatal("a refused choice wrote events")
	}
	if status, a := assignment(held); status != flow.ItemReady || a == nil || *a != *original || a.By != "pat" {
		t.Fatalf("a refused choice changed %s: %s %+v, was %+v", held, status, a, original)
	}

	h.ok(h.eng.SetWorkstreamLimits(ctx(), "pat", "", "team", flow.PartialLimits{Refine: intp(3)}))
	res := h.ok(h.eng.StartRefineAssigning(ctx(), "operator", "choose-held", "team", held, flow.RefineStartAssignment{Unassign: true}))
	if got := eventTypes(res.Events); !slices.Equal(got, []string{flow.EvItemUnassigned, flow.EvRefineStarted}) {
		t.Fatalf("first free on an assigned item = %v", got)
	}
	if status, a := assignment(held); status != flow.ItemRefining || a != nil {
		t.Fatalf("first free left %s %s %+v", held, status, a)
	}
	if again := h.ok(h.eng.StartRefineAssigning(ctx(), "operator", "choose-held", "team", held, flow.RefineStartAssignment{Unassign: true})); !again.Duplicate {
		t.Fatalf("a retried choice = %+v", again)
	}

	res = h.ok(h.eng.StartRefineAssigning(ctx(), "pat", "", "team", other, flow.RefineStartAssignment{Runner: "ghost"}))
	if got := eventTypes(res.Events); !slices.Equal(got, []string{flow.EvItemAssigned, flow.EvRefineStarted}) || len(res.Notes) != 1 || !strings.Contains(res.Notes[0], "ghost has never checked in") {
		t.Fatalf("choosing a runner = %v %v", got, res.Notes)
	}
	if status, a := assignment(other); status != flow.ItemRefining || a == nil || a.Runner != "ghost" || a.By != "pat" {
		t.Fatalf("choosing a runner left %s %s %+v", other, status, a)
	}
}
