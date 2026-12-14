package flow_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

func authoredBacklog(tier int, refs ...string) []flow.BacklogItem {
	var items []flow.BacklogItem
	for _, ref := range refs {
		items = append(items, flow.BacklogItem{Ref: ref, Title: "item " + ref, Owner: "pat", PredictedTier: intp(tier),
			Slices: []flow.SliceSpec{{Title: ref + " API", Repo: "acme/app", Approvers: []string{"rev"}}, {Title: ref + " page", Repo: "acme/web", After: []int{1}}}})
	}
	return items
}

func autoStartHarness(t *testing.T, plan int, gate string) *harness {
	t.Helper()
	h := newHarness(t, nil)
	h.ok(h.eng.SetWorkstreamLimits(ctx(), "operator", "", "default", flow.PartialLimits{Plan: intp(plan)}))
	if gate != "" {
		parsed, err := flow.ParsePlanGate(gate)
		if err != nil {
			t.Fatal(err)
		}
		h.ok(h.eng.SetPlanGate(ctx(), "operator", "", "default", parsed))
	}
	return h
}

func (h *harness) planUsage() int {
	var used int
	h.eng.View(func(s *flow.State) { used = s.StageUsage("default").Plan })
	return used
}

func (h *harness) logSince(seq int64) []flow.Event {
	return h.eng.EventsAfter(seq, 1000)
}

func (h *harness) setAutoStart(on bool) []flow.Event {
	h.t.Helper()
	seq := h.eng.LastSeq()
	h.ok(h.eng.SetPlanAutoStart(ctx(), "operator", "", "default", on))
	return h.logSince(seq)
}

func eventTypes(events []flow.Event) []string {
	var types []string
	for _, event := range events {
		types = append(types, event.Type)
	}
	return types
}

func (h *harness) statuses(ids ...string) []flow.ItemStatus {
	var out []flow.ItemStatus
	for _, id := range ids {
		out = append(out, h.item(id).Status)
	}
	return out
}

func autoStarts(t *testing.T, events []flow.Event) []string {
	t.Helper()
	return autoStartsIn(t, events, "default")
}

func autoStartsIn(t *testing.T, events []flow.Event, workstream string) []string {
	t.Helper()
	var ids []string
	for _, event := range events {
		if event.Type != flow.EvPlanStarted {
			continue
		}
		var payload struct {
			ItemID     string `json:"item_id"`
			Workstream string `json:"workstream"`
			Reason     string `json:"reason"`
		}
		if err := json.Unmarshal(event.Data, &payload); err != nil {
			t.Fatal(err)
		}
		if payload.Reason != flow.PlanAutoStartSetting || event.Actor != flow.SystemActor || event.Auth != nil || payload.Workstream != workstream {
			t.Fatalf("automatic start event = %+v, payload %+v", event, payload)
		}
		ids = append(ids, payload.ItemID)
	}
	return ids
}

func TestPlanAutoStartMatchesManualPlanStart(t *testing.T) {
	manual := autoStartHarness(t, 1, "")
	manual.ok(manual.eng.SyncBacklog(ctx(), "pat", "", "", authoredBacklog(2, "ACME-1", "ACME-2")))
	manual.ok(manual.eng.StartPlan(ctx(), "pat", "", "", ""))

	auto := autoStartHarness(t, 1, "")
	auto.ok(auto.eng.SyncBacklog(ctx(), "pat", "", "", authoredBacklog(2, "ACME-1", "ACME-2")))
	events := auto.setAutoStart(true)
	if got := eventTypes(events); !reflect.DeepEqual(got, []string{flow.EvWorkstreamPlanAutoStartSet, flow.EvPlanStarted, flow.EvPlanProposed, flow.EvFlagRaised}) {
		t.Fatal(got)
	}
	if got := autoStarts(t, events); !reflect.DeepEqual(got, []string{"I1"}) {
		t.Fatal(got)
	}

	for _, id := range []string{"I1", "I2"} {
		want, got := manual.item(id), auto.item(id)
		if got.Status != want.Status || got.HoldsPlan != want.HoldsPlan || got.Approver != want.Approver || got.PredictedTier != want.PredictedTier ||
			got.ProposalSource != want.ProposalSource || !reflect.DeepEqual(got.Proposal, want.Proposal) {
			t.Fatalf("%s: automatic start %+v, manual start %+v", id, got, want)
		}
	}
	if got := auto.item("I1"); got.Status != flow.ItemPlanning || !reflect.DeepEqual(got.Proposal, authoredBacklog(2, "ACME-1")[0].Slices) {
		t.Fatalf("started item = %+v", got)
	}
	wantInbox, gotInbox := manual.inbox("pat"), auto.inbox("pat")
	if len(gotInbox) != 1 || len(wantInbox) != 1 || gotInbox[0].Ask != flow.AskApprove || gotInbox[0].Question != wantInbox[0].Question {
		t.Fatalf("automatic inbox %+v, manual inbox %+v", gotInbox, wantInbox)
	}
}

func TestPlanAutoStartRespectsCapacityAndRank(t *testing.T) {
	h := autoStartHarness(t, 2, "")
	h.intake(authoredBacklog(2, "ACME-1", "ACME-2", "ACME-3")...)
	h.intake(authoredBacklog(2, "ACME-3", "ACME-1", "ACME-2")...)
	if got := autoStarts(t, h.setAutoStart(true)); !reflect.DeepEqual(got, []string{"I3", "I1"}) {
		t.Fatalf("started %v, want rank order I3, I1", got)
	}
	if got := h.statuses("I1", "I2", "I3"); !reflect.DeepEqual(got, []flow.ItemStatus{flow.ItemPlanning, flow.ItemReady, flow.ItemPlanning}) || h.planUsage() != 2 {
		t.Fatalf("statuses %v, plan usage %d", got, h.planUsage())
	}
	if got := autoStarts(t, h.ok(h.eng.Tick(ctx())).Events); len(got) != 0 || h.planUsage() != 2 {
		t.Fatalf("started %v at capacity", got)
	}
	seq := h.eng.LastSeq()
	h.ok(h.eng.ApprovePlan(ctx(), "pat", "", "I3", nil))
	if h.item("I3").HoldsPlan {
		t.Fatal("approved plan kept its Plan slot")
	}
	if got := autoStarts(t, h.logSince(seq)); !reflect.DeepEqual(got, []string{"I2"}) || h.planUsage() != 2 {
		t.Fatalf("started %v after a slot freed, plan usage %d", got, h.planUsage())
	}

	empty := autoStartHarness(t, 0, "")
	empty.ok(empty.eng.SyncBacklog(ctx(), "pat", "", "", authoredBacklog(2, "ACME-1")))
	if got := autoStarts(t, empty.setAutoStart(true)); len(got) != 0 || empty.item("I1").Status != flow.ItemReady {
		t.Fatalf("started %v with a Plan limit of 0", got)
	}
}

func TestAuthoredPlansFollowThePlanGate(t *testing.T) {
	for _, test := range []struct {
		gate      string
		tier      int
		automatic bool
	}{
		{"human-from-tier:2", 1, true},
		{"human-from-tier:2", 2, false},
		{"never", 3, true},
		{"always", 0, false},
	} {
		for _, start := range []string{"manual", "automatic"} {
			t.Run(fmt.Sprintf("%s/%s/tier%d", start, test.gate, test.tier), func(t *testing.T) {
				h := autoStartHarness(t, 1, test.gate)
				h.ok(h.eng.SyncBacklog(ctx(), "pat", "", "", authoredBacklog(test.tier, "ACME-1")))
				var result flow.Result
				if start == "manual" {
					result = h.ok(h.eng.StartPlan(ctx(), "sam", "", "", "I1"))
				} else {
					result.Events = h.setAutoStart(true)[1:]
					autoStarts(t, result.Events)
				}
				want := []string{flow.EvPlanStarted, flow.EvPlanProposed, flow.EvFlagRaised}
				if test.automatic {
					want = append(want, flow.EvFlagResolved, flow.EvPlanApproved, flow.EvFlagRaised, flow.EvPlanAutoApproved)
				}
				wantEventTypes(t, result, want...)
				inbox := h.inbox("pat")
				it := h.item("I1")
				if !test.automatic {
					if it.Status != flow.ItemPlanning || it.AutoApproval != nil || len(inbox) != 1 || inbox[0].Ask != flow.AskApprove || !strings.Contains(inbox[0].Question, "came from the backlog") {
						t.Fatalf("item %+v, inbox %+v", it, inbox)
					}
					return
				}
				for _, event := range result.Events[3:] {
					if event.Actor != flow.SystemActor || event.Auth != nil {
						t.Fatalf("gate event %+v", event)
					}
				}
				gate, _ := flow.ParsePlanGate(test.gate)
				if it.Status != flow.ItemExecuting || it.AutoApproval == nil || it.AutoApproval.Gate != gate || it.AutoApproval.Tier != test.tier || it.AutoApproval.RunID != "" ||
					it.ConfirmedTier != test.tier || !it.PlanConfirmedTier || it.PlanApprovedBy != "" || len(it.Slices) != 2 {
					t.Fatalf("auto-approved item = %+v", it)
				}
				if len(inbox) != 1 || inbox[0].Ask != flow.AskVerify || inbox[0].ID != it.AutoApproval.NoticeID ||
					!strings.Contains(inbox[0].Question, "approved automatically by the workstream's plan gate") || !strings.Contains(inbox[0].Question, "came from the backlog") {
					t.Fatalf("verify notice = %+v", inbox)
				}
				_, err := h.eng.SendBackPlan(ctx(), "pat", "", "I1", "change it")
				wantCode(t, err, flow.CodeConflict)
				before := h.item("I1")
				h.eng = h.reload()
				if !reflect.DeepEqual(h.item("I1"), before) {
					t.Fatal("auto-approved authored plan changed on replay")
				}
			})
		}
	}
}

func TestPlanAutoStartGateFreesPlanForTheNextItem(t *testing.T) {
	h := autoStartHarness(t, 1, "never")
	h.ok(h.eng.SyncBacklog(ctx(), "pat", "", "", authoredBacklog(1, "ACME-1", "ACME-2")))
	if got := autoStarts(t, h.setAutoStart(true)); !reflect.DeepEqual(got, []string{"I1", "I2"}) {
		t.Fatalf("started %v", got)
	}
	if got := h.statuses("I1", "I2"); !reflect.DeepEqual(got, []flow.ItemStatus{flow.ItemExecuting, flow.ItemExecuting}) || h.planUsage() != 0 {
		t.Fatalf("statuses %v, plan usage %d", got, h.planUsage())
	}
}

func TestPlanAutoStartExclusions(t *testing.T) {
	for _, test := range []struct {
		name    string
		item    func(flow.BacklogItem) flow.BacklogItem
		prepare func(*harness) func()
	}{
		{name: "open ask", prepare: func(h *harness) func() {
			flag := proposalFlag(h, flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskAnswer, "pat")
			return func() { h.ok(h.eng.ResolveFlag(ctx(), "pat", "", flag, "go ahead")) }
		}},
		{name: "open proposal", prepare: func(h *harness) func() {
			flag := proposalFlag(h, flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskAnswer, "pat")
			proposeAnswer(h, "", flag)
			return func() { h.ok(h.eng.ResolveFlag(ctx(), "pat", "", flag, "go ahead")) }
		}},
		{name: "held for a runner", prepare: func(h *harness) func() {
			h.ok(h.eng.Assign(ctx(), "pat", "", "I1", "laptop"))
			return func() { h.ok(h.eng.Unassign(ctx(), "pat", "", "I1")) }
		}},
		{name: "pull request needing adoption", item: func(item flow.BacklogItem) flow.BacklogItem {
			item.PRs = []string{"acme/app#7"}
			item.Slices = item.Slices[:1]
			return item
		}},
		{name: "started in the source", item: func(item flow.BacklogItem) flow.BacklogItem {
			item.Started = "In progress"
			return item
		}},
		{name: "no authored slices", item: func(item flow.BacklogItem) flow.BacklogItem {
			item.Slices = nil
			return item
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := autoStartHarness(t, 3, "")
			items := authoredBacklog(2, "ACME-1", "ACME-2")
			if test.item != nil {
				items[0] = test.item(items[0])
			}
			h.ok(h.eng.SyncBacklog(ctx(), "pat", "", "", items))
			var release func()
			if test.prepare != nil {
				release = test.prepare(h)
			}
			if got := autoStarts(t, h.setAutoStart(true)); !reflect.DeepEqual(got, []string{"I2"}) || h.item("I1").Status != flow.ItemReady {
				t.Fatalf("started %v; I1 is %s", got, h.item("I1").Status)
			}
			if got := autoStarts(t, h.ok(h.eng.Tick(ctx())).Events); len(got) != 0 {
				t.Fatalf("tick started %v", got)
			}
			if release != nil {
				release()
				if h.item("I1").Status != flow.ItemPlanning {
					t.Fatalf("I1 is %s once nothing excluded it", h.item("I1").Status)
				}
			}
		})
	}
}

func TestPlanAutoStartOffByDefaultAndToggledLive(t *testing.T) {
	h := autoStartHarness(t, 3, "")
	h.eng.View(func(s *flow.State) {
		if views := s.WorkstreamViews(); len(views) != 1 || views[0].PlanAutoStart {
			t.Fatal(views)
		}
	})
	h.ok(h.eng.SyncBacklog(ctx(), "pat", "", "", authoredBacklog(2, "ACME-1")))
	if got := autoStarts(t, h.ok(h.eng.Tick(ctx())).Events); len(got) != 0 || h.item("I1").Status != flow.ItemReady {
		t.Fatalf("started %v with the setting off", got)
	}
	if got := h.setAutoStart(false); len(got) != 0 {
		t.Fatal(eventTypes(got))
	}
	h.setAutoStart(true)
	if h.item("I1").Status != flow.ItemPlanning {
		t.Fatal("turning the setting on did not start the ready item")
	}
	wantEventTypes(t, h.ok(h.eng.SetPlanAutoStart(ctx(), "operator", "", "default", true)))
	wantEventTypes(t, h.ok(h.eng.SetPlanAutoStart(ctx(), "operator", "", "default", false)), flow.EvWorkstreamPlanAutoStartSet)
	h.ok(h.eng.SyncBacklog(ctx(), "pat", "", "", authoredBacklog(2, "ACME-1", "ACME-2")))
	h.ok(h.eng.Tick(ctx()))
	if h.item("I2").Status != flow.ItemReady {
		t.Fatal("started an item after the setting was turned off")
	}
	if got := autoStarts(t, h.setAutoStart(true)); !reflect.DeepEqual(got, []string{"I2"}) {
		t.Fatalf("turning the setting back on started %v", got)
	}
	seq := h.eng.LastSeq()
	h.ok(h.eng.SyncBacklog(ctx(), "pat", "", "", authoredBacklog(2, "ACME-1", "ACME-2", "ACME-3")))
	if got := autoStarts(t, h.logSince(seq)); !reflect.DeepEqual(got, []string{"I3"}) {
		t.Fatalf("intake of a new item started %v", got)
	}
}

func TestPlanAutoStartSettingAuthority(t *testing.T) {
	h := newHarness(t, nil)
	h.workstream("example", flow.PartialLimits{})
	_, err := h.eng.SetPlanAutoStart(ctx(), "sam", "", "example", true)
	wantCode(t, err, flow.CodeForbidden)
	_, err = h.eng.SetPlanAutoStart(flow.WithRunGrant(ctx(), flow.RunGrant{RunID: "R1"}), "pat", "", "example", true)
	wantCode(t, err, flow.CodeForbidden)
	_, err = h.eng.SetPlanAutoStart(ctx(), "pat", "", "missing", true)
	wantCode(t, err, flow.CodeNotFound)
	wantEventTypes(t, h.ok(h.eng.SetPlanAutoStart(ctx(), "pat", "set", "example", true)), flow.EvWorkstreamPlanAutoStartSet)
	if result := h.ok(h.eng.SetPlanAutoStart(ctx(), "pat", "set", "example", true)); !result.Duplicate {
		t.Fatal("retry was not a duplicate")
	}
	wantEventTypes(t, h.ok(h.eng.SetPlanAutoStart(ctx(), "operator", "", "example", false)), flow.EvWorkstreamPlanAutoStartSet)
	h.eng.View(func(s *flow.State) {
		if s.Workstreams["example"].PlanAutoStart {
			t.Fatal("setting still on")
		}
	})
}

func TestPlanAutoStartRecordedAndReplayed(t *testing.T) {
	h := autoStartHarness(t, 1, "")
	h.ok(h.eng.SyncBacklog(ctx(), "pat", "", "", authoredBacklog(2, "ACME-1")))
	events := h.setAutoStart(true)
	if got := autoStarts(t, events); !reflect.DeepEqual(got, []string{"I1"}) {
		t.Fatal(got)
	}
	result := flow.Result{Events: events}
	var setting struct {
		Workstream    string `json:"workstream"`
		PlanAutoStart bool   `json:"plan_auto_start"`
	}
	if err := json.Unmarshal(result.Events[0].Data, &setting); err != nil || setting.Workstream != "default" || !setting.PlanAutoStart || result.Events[0].Actor != "operator" {
		t.Fatal(result.Events[0], err)
	}
	var before []flow.WorkstreamView
	h.eng.View(func(s *flow.State) { before = s.WorkstreamViews() })
	item := h.item("I1")
	h.eng = h.reload()
	h.eng.View(func(s *flow.State) {
		if after := s.WorkstreamViews(); !reflect.DeepEqual(after, before) || !after[0].PlanAutoStart {
			t.Fatalf("workstreams after replay %+v, before %+v", after, before)
		}
	})
	if !reflect.DeepEqual(h.item("I1"), item) {
		t.Fatal("started item changed on replay")
	}
}

func TestPlanAutoStartReplaysLogsWrittenWithoutIt(t *testing.T) {
	h := autoStartHarness(t, 2, "")
	h.ok(h.eng.SyncBacklog(ctx(), "pat", "", "", authoredBacklog(1, "ACME-1", "ACME-2")))
	h.ok(h.eng.StartPlan(ctx(), "pat", "", "", "I1"))
	h.ok(h.eng.SetPlanGate(ctx(), "operator", "", "default", flow.PlanGate{Approval: "never"}))
	events, err := h.store.Load(ctx())
	if err != nil {
		t.Fatal(err)
	}
	for _, event := range events {
		if event.Type == flow.EvWorkstreamPlanAutoStartSet || strings.Contains(string(event.Data), "plan_auto_start") {
			t.Fatalf("legacy log carries the new setting: %+v", event)
		}
	}
	var views []flow.WorkstreamView
	h.eng.View(func(s *flow.State) { views = s.WorkstreamViews() })
	items := map[string]flow.Item{"I1": h.item("I1"), "I2": h.item("I2")}
	inbox := h.inbox("pat")

	h.store = store.NewMemory()
	if _, err := h.store.Append(ctx(), events); err != nil {
		t.Fatal(err)
	}
	h.eng = h.reload()
	h.eng.View(func(s *flow.State) {
		if after := s.WorkstreamViews(); !reflect.DeepEqual(after, views) || after[0].PlanAutoStart {
			t.Fatalf("workstreams after replay %+v, before %+v", after, views)
		}
	})
	for id, want := range items {
		if got := h.item(id); !reflect.DeepEqual(got, want) {
			t.Fatalf("%s after replay %+v, before %+v", id, got, want)
		}
	}
	if got := h.item("I1"); got.Status != flow.ItemPlanning || got.AutoApproval != nil {
		t.Fatalf("replay applied the plan gate to an earlier start: %+v", got)
	}
	if !reflect.DeepEqual(h.inbox("pat"), inbox) {
		t.Fatal("inbox changed on replay")
	}
	if got := autoStarts(t, h.ok(h.eng.Tick(ctx())).Events); len(got) != 0 || h.item("I2").Status != flow.ItemReady {
		t.Fatalf("replayed legacy log started %v", got)
	}
}

func TestPlanAutoStartSkipsOwnersWithoutAWorkstreamRole(t *testing.T) {
	h := newHarness(t, func(cfg *flow.Config) { cfg.SignIn = true })
	h.workstream("example", flow.PartialLimits{Plan: intp(3)})
	items := authoredBacklog(2, "ACME-1", "ACME-2")
	items[0].Owner = "visitor"
	h.ok(h.eng.SyncBacklog(ctx(), "operator", "", "example", items))
	seq := h.eng.LastSeq()
	h.ok(h.eng.SetPlanAutoStart(ctx(), "pat", "", "example", true))
	var started []string
	for _, event := range h.logSince(seq) {
		if event.Type == flow.EvPlanStarted {
			var payload struct {
				ItemID string `json:"item_id"`
			}
			if err := json.Unmarshal(event.Data, &payload); err != nil {
				t.Fatal(err)
			}
			started = append(started, payload.ItemID)
		}
	}
	if !reflect.DeepEqual(started, []string{"I2"}) || h.item("I1").Status != flow.ItemReady {
		t.Fatalf("started %v; I1 is %s", started, h.item("I1").Status)
	}
}

func TestGateNoticeForAuthoredPlanGoesToTheDriver(t *testing.T) {
	h := driverHarness(t, false, "driver", "alice")
	h.ok(h.eng.SetPlanGate(ctx(), "operator", "", "default", flow.PlanGate{Approval: "never"}))
	item := driverItem()
	item.PredictedTier = intp(1)
	item.Slices = []flow.SliceSpec{{Title: "Export API", Repo: "acme/app"}}
	h.driverIntake(item)
	h.ok(h.eng.StartPlan(ctx(), "alice", "", "", "I1"))
	it := h.item("I1")
	if it.Owner != "alice" || it.Status != flow.ItemExecuting || it.AutoApproval == nil {
		t.Fatalf("item = %+v", it)
	}
	var notice *flow.Flag
	h.eng.View(func(s *flow.State) { notice = s.Flags[it.AutoApproval.NoticeID] })
	if notice == nil || notice.Ask != flow.AskVerify || notice.Owner != "alice" {
		t.Fatalf("verify notice = %+v, want it addressed to the driver alice", notice)
	}
	if len(h.inbox("acme-team")) != 0 {
		t.Fatalf("previous owner got %+v", h.inbox("acme-team"))
	}
}

func refinedAutoStartHarness(t *testing.T, refs ...string) *harness {
	t.Helper()
	h := newHarness(t, func(cfg *flow.Config) { cfg.Loops = loopTestPolicy{} })
	h.workstream("team", flow.PartialLimits{Plan: intp(1)})
	h.ok(h.eng.SetWorkstreamStages(ctx(), "pat", "", "team", refineStages, []flow.StageSkipRule{{Stage: "refine", Label: "small"}}))
	items := authoredBacklog(1, refs...)
	for i := range items {
		if strings.Contains(items[i].Ref, "-SMALL-") {
			items[i].Labels = []string{"small"}
		}
	}
	h.ok(h.eng.SyncBacklog(ctx(), "pat", "", "team", items))
	return h
}

func (h *harness) refineGo(id string) {
	h.t.Helper()
	claim := h.claimRefine(id)
	h.ok(h.eng.DecideRefine(ctx(), "refiner", "", claim.RunID, flow.RefineDecision{Outcome: flow.RefineGo, Criteria: []string{"Works"}, Owner: "pat", Tier: intp(1)}, false))
}

func TestPlanAutoStartStartsRefinedItemWhenPlanFreesASlot(t *testing.T) {
	h := refinedAutoStartHarness(t, "ACME-REFINED", "ACME-SMALL-READY", "ACME-SMALL-HOLDER")
	refined, ready, holder := h.itemByRef("ACME-REFINED"), h.itemByRef("ACME-SMALL-READY"), h.itemByRef("ACME-SMALL-HOLDER")
	h.ok(h.eng.StartPlan(ctx(), "pat", "", "team", holder))
	h.refineGo(refined)
	if it := h.item(refined); it.Status != flow.ItemRefining || !it.Refined || it.HoldsPlan {
		t.Fatalf("refined item = %s refined %t holds plan %t", it.Status, it.Refined, it.HoldsPlan)
	}

	h.ok(h.eng.SetPlanAutoStart(ctx(), "operator", "", "team", true))
	if got := h.statuses(refined, ready, holder); !reflect.DeepEqual(got, []flow.ItemStatus{flow.ItemRefining, flow.ItemReady, flow.ItemPlanning}) {
		t.Fatalf("statuses %v while Plan is full", got)
	}

	seq := h.eng.LastSeq()
	h.ok(h.eng.ApprovePlan(ctx(), "pat", "", holder, nil))
	if got := autoStartsIn(t, h.logSince(seq), "team"); !reflect.DeepEqual(got, []string{refined}) {
		t.Fatalf("started %v after the slot freed, want the refined item ahead of the ready one", got)
	}
	got := h.item(refined)
	if got.Status != flow.ItemPlanning || !got.HoldsPlan || !reflect.DeepEqual(got.Proposal, authoredBacklog(1, "ACME-REFINED")[0].Slices) || got.ProposalSource != "backlog" {
		t.Fatalf("refined item = %s holds plan %t proposal %+v", got.Status, got.HoldsPlan, got.Proposal)
	}
	if status := h.item(ready).Status; status != flow.ItemReady {
		t.Fatalf("ready item is %s with Plan full", status)
	}
}

func TestPlanAutoStartStartsRefinedItemBesideReadyItemsInRankOrder(t *testing.T) {
	h := refinedAutoStartHarness(t, "ACME-SMALL-READY", "ACME-REFINED", "ACME-SMALL-HOLDER")
	ready, refined, holder := h.itemByRef("ACME-SMALL-READY"), h.itemByRef("ACME-REFINED"), h.itemByRef("ACME-SMALL-HOLDER")
	h.ok(h.eng.StartPlan(ctx(), "pat", "", "team", holder))
	h.refineGo(refined)
	h.ok(h.eng.SetPlanAutoStart(ctx(), "operator", "", "team", true))

	seq := h.eng.LastSeq()
	h.ok(h.eng.ApprovePlan(ctx(), "pat", "", holder, nil))
	if got := autoStartsIn(t, h.logSince(seq), "team"); !reflect.DeepEqual(got, []string{ready}) {
		t.Fatalf("started %v, want the better-ranked ready item", got)
	}
	if status := h.item(refined).Status; status != flow.ItemRefining {
		t.Fatalf("refined item is %s with Plan full", status)
	}
}

func TestPlanClaimAcceptsRefinedBacklogAuthoredItemWaitingForPlan(t *testing.T) {
	h := refinedAutoStartHarness(t, "ACME-REFINED")
	refined := h.itemByRef("ACME-REFINED")
	h.ok(h.eng.SetWorkstreamLimits(ctx(), "pat", "", "team", flow.PartialLimits{Plan: intp(0)}))
	h.refineGo(refined)
	_, err := h.eng.ClaimPlan(ctx(), "planner", "", "laptop", "team", refined)
	wantCode(t, err, flow.CodeNoCapacity)

	h.ok(h.eng.SetWorkstreamLimits(ctx(), "pat", "", "team", flow.PartialLimits{Plan: intp(1)}))
	result := h.ok(h.eng.ClaimPlan(ctx(), "planner", "", "laptop", "team", refined))
	wantEventTypes(t, result, flow.EvPlanStarted, flow.EvPlanProposed, flow.EvFlagRaised)
	if claim, ok := flow.PlanClaimFrom(result); ok {
		t.Fatalf("claim opened planning run %+v over an authored plan held for approval", claim)
	}
	if len(result.Notes) != 1 || !strings.Contains(result.Notes[0], "awaits approval") {
		t.Fatalf("notes = %v", result.Notes)
	}
	it := h.item(refined)
	if it.Status != flow.ItemPlanning || !it.HoldsPlan || it.PlanRunID != "" || it.AutoApproval != nil {
		t.Fatalf("item = %s holds plan %t run %q auto approval %+v", it.Status, it.HoldsPlan, it.PlanRunID, it.AutoApproval)
	}
	if !reflect.DeepEqual(it.Proposal, authoredBacklog(1, "ACME-REFINED")[0].Slices) || it.ProposalSource != "backlog" || it.Approver != "pat" {
		t.Fatalf("claimed refined item proposal %+v source %q approver %q, want its authored slices from the backlog", it.Proposal, it.ProposalSource, it.Approver)
	}
	if inbox := h.inbox("pat"); len(inbox) != 1 || inbox[0].Ask != flow.AskApprove || !strings.Contains(inbox[0].Question, "came from the backlog") {
		t.Fatalf("owner inbox %+v", inbox)
	}
}

func TestPlanClaimLeavesNoRunToReplaceAHeldAuthoredPlan(t *testing.T) {
	h := refinedAutoStartHarness(t, "ACME-REFINED")
	refined := h.itemByRef("ACME-REFINED")
	gate, err := flow.ParsePlanGate("always")
	if err != nil {
		t.Fatal(err)
	}
	h.ok(h.eng.SetPlanGate(ctx(), "operator", "", "team", gate))
	h.ok(h.eng.SetWorkstreamLimits(ctx(), "pat", "", "team", flow.PartialLimits{Plan: intp(0)}))
	h.refineGo(refined)
	h.ok(h.eng.SetWorkstreamLimits(ctx(), "pat", "", "team", flow.PartialLimits{Plan: intp(1)}))
	seq := h.eng.LastSeq()
	h.ok(h.eng.ClaimPlan(ctx(), "planner", "", "laptop", "team", refined))

	_, err = h.eng.ClaimPlan(ctx(), "planner", "", "laptop", "team", refined)
	wantCode(t, err, flow.CodeConflict)
	_, err = h.eng.ClaimPlan(ctx(), "planner", "", "laptop", "team", "")
	wantCode(t, err, flow.CodeNoWork)
	for _, event := range h.logSince(seq) {
		if event.Type == flow.EvPlanClaimed {
			t.Fatalf("a planning run was opened for the held authored plan: %+v", event)
		}
	}
	authored := authoredBacklog(1, "ACME-REFINED")[0].Slices
	if it := h.item(refined); it.Status != flow.ItemPlanning || it.PlanRunID != "" || it.ProposalSource != "backlog" || !reflect.DeepEqual(it.Proposal, authored) {
		t.Fatalf("item = %s run %q source %q proposal %+v, want the authored proposal still pending", it.Status, it.PlanRunID, it.ProposalSource, it.Proposal)
	}
	if inbox := h.inbox("pat"); len(inbox) != 1 || inbox[0].Ask != flow.AskApprove {
		t.Fatalf("owner inbox %+v", inbox)
	}
}

func TestPlanClaimOfRefinedAuthoredItemOpensNoRunWhenTheGateApproves(t *testing.T) {
	h := refinedAutoStartHarness(t, "ACME-REFINED")
	refined := h.itemByRef("ACME-REFINED")
	gate, err := flow.ParsePlanGate("never")
	if err != nil {
		t.Fatal(err)
	}
	h.ok(h.eng.SetPlanGate(ctx(), "operator", "", "team", gate))
	h.ok(h.eng.SetWorkstreamLimits(ctx(), "pat", "", "team", flow.PartialLimits{Plan: intp(0)}))
	h.refineGo(refined)
	h.ok(h.eng.SetWorkstreamLimits(ctx(), "pat", "", "team", flow.PartialLimits{Plan: intp(1)}))

	result := h.ok(h.eng.ClaimPlan(ctx(), "planner", "", "laptop", "team", refined))
	wantEventTypes(t, result, flow.EvPlanStarted, flow.EvPlanProposed, flow.EvFlagRaised, flow.EvFlagResolved, flow.EvPlanApproved, flow.EvFlagRaised, flow.EvPlanAutoApproved)
	if _, ok := flow.PlanClaimFrom(result); ok {
		t.Fatal("claim opened a planning run for an auto-approved authored plan")
	}
	it := h.item(refined)
	if it.Status != flow.ItemExecuting || it.PlanRunID != "" || it.AutoApproval == nil || len(it.Slices) != 2 {
		t.Fatalf("item = %s run %q auto approval %+v slices %v", it.Status, it.PlanRunID, it.AutoApproval, it.Slices)
	}
}

func TestBarePlanClaimSkipsRefinedAuthoredItemForTheNextRun(t *testing.T) {
	for _, approval := range []string{"always", "never"} {
		t.Run(approval, func(t *testing.T) {
			h := newHarness(t, func(cfg *flow.Config) { cfg.Loops = loopTestPolicy{} })
			h.workstream("team", flow.PartialLimits{Plan: intp(1)})
			h.ok(h.eng.SetWorkstreamStages(ctx(), "pat", "", "team", refineStages, []flow.StageSkipRule{{Stage: "refine", Label: "small"}}))
			items := append(authoredBacklog(1, "ACME-REFINED"), flow.BacklogItem{Ref: "ACME-PLAIN", Title: "item ACME-PLAIN", Owner: "pat", PredictedTier: intp(1), Labels: []string{"small"}})
			h.ok(h.eng.SyncBacklog(ctx(), "pat", "", "team", items))
			refined, ready := h.itemByRef("ACME-REFINED"), h.itemByRef("ACME-PLAIN")
			gate, err := flow.ParsePlanGate(approval)
			if err != nil {
				t.Fatal(err)
			}
			h.ok(h.eng.SetPlanGate(ctx(), "operator", "", "team", gate))
			h.ok(h.eng.SetWorkstreamLimits(ctx(), "pat", "", "team", flow.PartialLimits{Plan: intp(0)}))
			h.refineGo(refined)
			h.ok(h.eng.SetWorkstreamLimits(ctx(), "pat", "", "team", flow.PartialLimits{Plan: intp(1)}))

			result := h.ok(h.eng.ClaimPlan(ctx(), "planner", "", "laptop", "team", ""))
			claim, ok := flow.PlanClaimFrom(result)
			if !ok || claim.ItemID != ready || claim.RunID == "" {
				t.Fatalf("bare claim = %+v (ok %t), want a planning run for the ready item %s", claim, ok, ready)
			}
			if it := h.item(refined); it.Status != flow.ItemRefining || len(it.Proposal) != 0 || it.HoldsPlan {
				t.Fatalf("refined item = %s proposal %+v holds plan %t, want it left for a directed claim", it.Status, it.Proposal, it.HoldsPlan)
			}
		})
	}
}

func TestBarePlanClaimFindsNoWorkInARefinedAuthoredItem(t *testing.T) {
	h := refinedAutoStartHarness(t, "ACME-REFINED")
	refined := h.itemByRef("ACME-REFINED")
	h.ok(h.eng.SetWorkstreamLimits(ctx(), "pat", "", "team", flow.PartialLimits{Plan: intp(0)}))
	h.refineGo(refined)
	h.ok(h.eng.SetWorkstreamLimits(ctx(), "pat", "", "team", flow.PartialLimits{Plan: intp(1)}))
	seq := h.eng.LastSeq()

	_, err := h.eng.ClaimPlan(ctx(), "planner", "", "laptop", "team", "")
	wantCode(t, err, flow.CodeNoWork)
	if !strings.Contains(err.Error(), "item "+refined+" has an authored plan for a directed claim") {
		t.Fatalf("error = %v", err)
	}
	if events := h.logSince(seq); len(events) != 0 {
		t.Fatalf("bare claim recorded %+v", events)
	}
	if it := h.item(refined); it.Status != flow.ItemRefining || it.HoldsPlan || len(it.Proposal) != 0 {
		t.Fatalf("refined item = %s holds plan %t proposal %+v", it.Status, it.HoldsPlan, it.Proposal)
	}

	result := h.ok(h.eng.ClaimPlan(ctx(), "planner", "", "laptop", "team", refined))
	if _, ok := flow.PlanClaimFrom(result); ok {
		t.Fatal("directed claim opened a planning run over the authored plan")
	}
	if it := h.item(refined); it.Status != flow.ItemPlanning || it.ProposalSource != "backlog" {
		t.Fatalf("directed claim left item %s source %q", it.Status, it.ProposalSource)
	}
}
