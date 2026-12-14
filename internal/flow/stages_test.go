package flow_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
)

var fullStages = []string{"refine", "plan", "execute", "test", "review", "deploy", "release"}

func (h *harness) workstreamView(name string) flow.WorkstreamView {
	h.t.Helper()
	var views []flow.WorkstreamView
	h.eng.View(func(s *flow.State) { views = s.WorkstreamViews() })
	for _, view := range views {
		if view.Name == name {
			return view
		}
	}
	h.t.Fatalf("no workstream %s", name)
	return flow.WorkstreamView{}
}

func (h *harness) stageItem(ws, ref string, tier int, labels ...string) string {
	h.t.Helper()
	h.ok(h.eng.SyncBacklog(ctx(), "pat", "", ws, []flow.BacklogItem{{Ref: ref, Title: ref, Owner: "pat", PredictedTier: intp(tier), Labels: labels}}))
	var id string
	h.eng.View(func(s *flow.State) {
		for _, it := range s.Items {
			if it.Ref == ref {
				id = it.ID
			}
		}
	})
	return id
}

func (h *harness) itemByRef(ref string) string {
	h.t.Helper()
	var id string
	h.eng.View(func(s *flow.State) {
		for _, it := range s.Items {
			if it.Ref == ref {
				id = it.ID
			}
		}
	})
	return id
}

func (h *harness) refineStageItem(ws, id string, tier int) []flow.Event {
	h.t.Helper()
	claimed := h.ok(h.eng.ClaimRefine(ctx(), "refiner", "", flow.RefineClaimRequest{Runner: "refine-runner", Workstream: ws, Item: id}))
	claim, ok := flow.RefineClaimFrom(claimed)
	if !ok {
		h.t.Fatal("no refine claim")
	}
	criteria := h.item(id).Criteria
	if len(criteria) == 0 {
		criteria = []string{"Works"}
	}
	events := append(claimed.Events, h.ok(h.eng.DecideRefine(ctx(), "refiner", "", claim.RunID, flow.RefineDecision{Outcome: flow.RefineGo, Criteria: criteria, Owner: h.item(id).Owner, Tier: &tier}, false)).Events...)
	if h.item(id).Refinement.Pending() {
		events = append(events, h.ok(h.eng.AcceptRefine(ctx(), "pat", "", id)).Events...)
	}
	return events
}

func (h *harness) planStageItem(ws, id string, tier int) []flow.Event {
	h.t.Helper()
	var events []flow.Event
	if result, err := h.eng.StartPlan(ctx(), "pat", "", ws, id); err != nil && strings.Contains(err.Error(), "refined before planning") {
		events = h.refineStageItem(ws, id, tier)
	} else {
		events = h.ok(result, err).Events
	}
	h.ok(h.eng.ProposePlan(ctx(), "planner", "", id, []flow.SliceSpec{{Title: "Change", Repo: "acme/app", Approvers: []string{"rev"}}}, "approver"))
	return append(events, h.ok(h.eng.ApprovePlan(ctx(), "pat", "", id, &tier)).Events...)
}

func (h *harness) readyStageSlice(ws string) (string, []string) {
	h.t.Helper()
	var types []string
	record := func(result flow.Result) {
		for _, event := range result.Events {
			types = append(types, event.Type)
		}
	}
	claim := h.claimIn(ws)
	id := claim.SliceID
	record(h.ok(h.eng.Submit(ctx(), "runner", "", claim.RunID, "metronome/"+id)))
	record(h.ok(h.eng.PROpened(ctx(), "github", "", id, "acme/app", 10, "sha-"+id)))
	record(h.ok(h.eng.ChecksCompleted(ctx(), "github", "", id, "sha-"+id, true)))
	record(h.ok(h.eng.ReadyForReview(ctx(), "github", "", id)))
	if got := h.item(h.slice(id).ItemID).Status; got != flow.ItemExecuting {
		h.t.Fatalf("item is %s before review approved", got)
	}
	return id, types
}

func (h *harness) reviewStageSlice(ws string) (string, []string) {
	h.t.Helper()
	id, types := h.readyStageSlice(ws)
	for _, event := range h.ok(h.eng.PRApproved(ctx(), "github", "", id, "sha-"+id, "rev")).Events {
		types = append(types, event.Type)
	}
	return id, types
}

func TestWorkstreamStagesDefaultToTodaysPreset(t *testing.T) {
	h := newHarness(t, nil)
	h.workstream("team", flow.PartialLimits{})
	view := h.workstreamView("team")
	if !slices.Equal(view.Stages, []string{"plan", "execute", "review", "release"}) || view.Sources["stages"] != flow.SettingSourceBuiltIn {
		t.Fatalf("stages = %v from %s", view.Stages, view.Sources["stages"])
	}
	data, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	var wire struct {
		Limits map[string]int `json:"limits"`
		Stages []string       `json:"stages"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		t.Fatal(err)
	}
	if want := (map[string]int{"ready": 10, "plan": 3, "execute": 5, "review": 8, "release": 2}); !reflect.DeepEqual(wire.Limits, want) {
		t.Fatalf("limits = %v", wire.Limits)
	}
}

func TestWorkstreamStagesValidation(t *testing.T) {
	h := newHarness(t, nil)
	h.workstream("team", flow.PartialLimits{})
	for _, bad := range []struct {
		stages []string
		skips  []flow.StageSkipRule
		want   string
	}{
		{[]string{"plan", "execute", "review", "ship"}, nil, `unknown stage "ship"`},
		{[]string{"plan", "execute"}, nil, "must include plan, execute and review"},
		{fullStages, []flow.StageSkipRule{{Stage: "deploy", Label: "docs"}}, "only refine, test and release can be skipped"},
		{[]string{"plan", "execute", "review"}, []flow.StageSkipRule{{Stage: "test", MaxTier: intp(1)}}, "does not use test"},
		{fullStages, []flow.StageSkipRule{{Stage: "test"}}, "needs max_tier, label or criteria"},
		{fullStages, []flow.StageSkipRule{{Stage: "test", MaxTier: intp(4)}}, "max_tier must be 0 to 3"},
		{fullStages, []flow.StageSkipRule{{Stage: "test", Criteria: "some"}}, "criteria must be present or none"},
	} {
		_, err := h.eng.SetWorkstreamStages(ctx(), "pat", "", "team", bad.stages, bad.skips)
		wantCode(t, err, flow.CodeInvalid)
		if !strings.Contains(err.Error(), bad.want) {
			t.Fatalf("%v: %v", bad.stages, err)
		}
	}
	h.ok(h.eng.SetWorkstreamStages(ctx(), "pat", "", "team", []string{"Release", "review", "backlog", " execute", "plan", "review"}, nil))
	if got := h.workstreamView("team"); !slices.Equal(got.Stages, []string{"plan", "execute", "review", "release"}) || got.Sources["stages"] != flow.SettingSourceWorkstream {
		t.Fatalf("stages = %v from %s", got.Stages, got.Sources["stages"])
	}
	if result := h.ok(h.eng.SetWorkstreamStages(ctx(), "pat", "", "team", []string{"plan", "execute", "review", "release"}, nil)); len(result.Events) != 0 {
		t.Fatal("unchanged stages wrote events")
	}
	_, err := h.eng.SetWorkstreamStages(ctx(), "outsider", "", "team", fullStages, nil)
	wantCode(t, err, flow.CodeForbidden)
	h.ok(h.eng.InheritWorkstreamSettings(ctx(), "pat", "", "team", []string{"stages"}))
	if got := h.workstreamView("team"); got.Sources["stages"] != flow.SettingSourceBuiltIn {
		t.Fatal(got.Sources["stages"])
	}
}

func TestFullStageWorkstreamSkipsTestByRule(t *testing.T) {
	h := newHarness(t, nil)
	h.workstream("full", flow.PartialLimits{})
	rules := []flow.StageSkipRule{{Stage: "test", MaxTier: intp(1)}, {Stage: "refine", Label: "small"}}
	h.ok(h.eng.SetWorkstreamStages(ctx(), "pat", "", "full", fullStages, rules))
	h.eng = h.reload()
	view := h.workstreamView("full")
	if !slices.Equal(view.Stages, fullStages) || len(view.StageSkips) != 2 {
		t.Fatalf("view = %v %v", view.Stages, view.StageSkips)
	}

	small := h.stageItem("full", "ACME-1", 1, "small")
	large := h.stageItem("full", "ACME-2", 2)
	smallEvents := h.planStageItem("full", small, 1)
	if got := eventTypes(smallEvents); got[0] != flow.EvStageSkipped || got[1] != flow.EvPlanStarted {
		t.Fatalf("plan start events = %v", got)
	}
	var skipped []map[string]any
	for _, event := range smallEvents {
		if event.Type == flow.EvStageSkipped {
			var payload map[string]any
			if err := json.Unmarshal(event.Data, &payload); err != nil {
				t.Fatal(err)
			}
			if event.Actor != "pat" {
				t.Fatal(event.Actor)
			}
			skipped = append(skipped, payload)
		}
	}
	if len(skipped) != 2 || skipped[0]["stage"] != "refine" || skipped[0]["reason"] != "label small" ||
		skipped[1]["stage"] != "test" || skipped[1]["reason"] != "tier at most 1" {
		t.Fatalf("skips = %v", skipped)
	}
	if got := h.item(small).SkippedStages; !reflect.DeepEqual(got, []flow.StageSkip{{Stage: "refine", Rule: rules[1]}, {Stage: "test", Rule: rules[0]}}) {
		t.Fatalf("recorded skips = %+v", got)
	}
	if got := eventTypes(h.planStageItem("full", large, 2)); slices.Contains(got, flow.EvStageSkipped) {
		t.Fatalf("tier 2 item skipped a stage: %v", got)
	}
	if len(h.item(large).SkippedStages) != 0 {
		t.Fatal(h.item(large).SkippedStages)
	}

	h.eng = h.reload()
	if got := h.item(small).SkippedStages; len(got) != 2 {
		t.Fatalf("skips after replay = %+v", got)
	}
	first, _ := h.reviewStageSlice("full")
	h.ok(h.eng.PRMerged(ctx(), "github", "", first, ""))
	h.ok(h.eng.RecordCriterionEvidence(ctx(), "pat", "", flow.CriterionEvidenceRequest{ItemID: large, Criterion: "Works", Evidence: "https://ci.example.com/run/2", Source: "ci"}))
	second, _ := h.reviewStageSlice("full")
	h.ok(h.eng.PRMerged(ctx(), "github", "", second, ""))
	if got := h.item(small).Status; got != flow.ItemDone {
		t.Fatalf("tier 1 item is %s", got)
	}
	if got := h.item(large); got.Status != flow.ItemReleasing || !got.HoldsRelease {
		t.Fatalf("tier 2 item is %s holding release %t", got.Status, got.HoldsRelease)
	}
	h.ok(h.eng.ClaimRelease(ctx(), "pat", "", flow.ReleaseClaimRequest{Runner: "release-runner", Workstream: "full", Item: large}))
}

func TestReleaseSkippedByRuleFinishesAtMerge(t *testing.T) {
	h := newHarness(t, nil)
	h.workstream("team", flow.PartialLimits{})
	h.ok(h.eng.SetWorkstreamStages(ctx(), "pat", "", "team", []string{"plan", "execute", "review", "release"}, []flow.StageSkipRule{{Stage: "release", Label: "internal"}}))
	id := h.stageItem("team", "ACME-1", 2, "Internal")
	h.planStageItem("team", id, 2)
	if got := h.item(id).SkippedStages; len(got) != 1 || got[0].Stage != "release" {
		t.Fatalf("skips = %+v", got)
	}
	slice, _ := h.reviewStageSlice("team")
	h.ok(h.eng.PRMerged(ctx(), "github", "", slice, ""))
	if got := h.item(id); got.Status != flow.ItemDone || got.HoldsRelease {
		t.Fatalf("item is %s holding release %t", got.Status, got.HoldsRelease)
	}
}

func TestStagesOffHaveNoLimitClaimOrRun(t *testing.T) {
	h := newHarness(t, nil)
	h.workstream("lean", flow.PartialLimits{})
	h.ok(h.eng.SetWorkstreamStages(ctx(), "pat", "", "lean", []string{"plan", "execute", "review"}, nil))
	view := h.workstreamView("lean")
	if !slices.Equal(view.Stages, []string{"plan", "execute", "review"}) {
		t.Fatal(view.Stages)
	}
	data, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	var wire struct {
		Limits map[string]int `json:"limits"`
		Usage  map[string]int `json:"usage"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		t.Fatal(err)
	}
	if _, ok := wire.Limits["release"]; ok {
		t.Fatalf("limits = %v", wire.Limits)
	}
	if _, ok := wire.Usage["release"]; ok {
		t.Fatalf("usage = %v", wire.Usage)
	}

	id := h.stageItem("lean", "ACME-1", 3)
	h.planStageItem("lean", id, 3)
	slice, _ := h.reviewStageSlice("lean")
	merged := h.ok(h.eng.PRMerged(ctx(), "github", "", slice, ""))
	for _, event := range merged.Events {
		if strings.Contains(event.Type, "release") {
			t.Fatalf("merge in a workstream without Release wrote %s", event.Type)
		}
	}
	if got := h.item(id); got.Status != flow.ItemDone || got.HoldsRelease {
		t.Fatalf("item is %s holding release %t", got.Status, got.HoldsRelease)
	}
	if got := h.usage().Release; got != 0 {
		t.Fatal(got)
	}
	_, err = h.eng.ClaimRelease(ctx(), "pat", "", flow.ReleaseClaimRequest{Runner: "release-runner", Workstream: "lean"})
	wantCode(t, err, flow.CodeConflict)
	if !strings.Contains(err.Error(), "does not use the Release stage") {
		t.Fatal(err)
	}
}

func TestReleaseCannotTurnOffWhileItemsWaitForIt(t *testing.T) {
	h := newHarness(t, nil)
	h.workstream("team", flow.PartialLimits{Release: intp(0)})
	id := h.stageItem("team", "ACME-1", 2)
	h.planStageItem("team", id, 2)
	slice, _ := h.reviewStageSlice("team")
	h.ok(h.eng.PRMerged(ctx(), "github", "", slice, ""))
	if got := h.item(id).Status; got != flow.ItemAwaitingRelease {
		t.Fatal(got)
	}
	_, err := h.eng.SetWorkstreamStages(ctx(), "pat", "", "team", []string{"plan", "execute", "review"}, nil)
	wantCode(t, err, flow.CodeConflict)
	h.ok(h.eng.SetWorkstreamStages(ctx(), "pat", "", "team", fullStages, nil))
}

func TestReviewGateDoesNotDependOnTest(t *testing.T) {
	h := newHarness(t, nil)
	cases := []struct {
		name   string
		stages []string
		skips  []flow.StageSkipRule
	}{
		{"with-test", fullStages, nil},
		{"without-test", []string{"plan", "execute", "review", "release"}, nil},
		{"skips-test", fullStages, []flow.StageSkipRule{{Stage: "test", MaxTier: intp(1)}}},
	}
	criteria := []string{"Works offline", "Documented"}
	var refusals []string
	var sequences [][]string
	for index, c := range cases {
		h.workstream(c.name, flow.PartialLimits{})
		h.ok(h.eng.SetWorkstreamStages(ctx(), "pat", "", c.name, c.stages, c.skips))
		ref := "ACME-" + c.name
		h.ok(h.eng.SyncBacklog(ctx(), "pat", "", c.name, []flow.BacklogItem{{Ref: ref, Title: ref, Owner: "pat", PredictedTier: intp(1), Criteria: criteria}}))
		id := h.itemByRef(ref)
		h.planStageItem(c.name, id, 1)
		if skipped := h.item(id).Skipped("test"); skipped != (index == 2) {
			t.Fatalf("%s: test skipped = %t", c.name, skipped)
		}
		slice, types := h.readyStageSlice(c.name)

		_, err := h.eng.PRApproved(ctx(), "github", "approve-"+c.name, slice, "sha-"+slice, "rev")
		wantCode(t, err, flow.CodeConflict)
		var refusal *flow.Error
		if !errors.As(err, &refusal) || !strings.HasPrefix(refusal.Message, flow.ReviewEvidenceMissing) || !strings.Contains(err.Error(), `2 of 2 criteria: "Works offline", "Documented"`) {
			t.Fatalf("%s: refusal = %v", c.name, err)
		}
		refusals = append(refusals, strings.NewReplacer(slice, "SLICE", id, "ITEM").Replace(err.Error()))
		if got := h.slice(slice).Status; got != flow.SliceInReview {
			t.Fatalf("%s: slice is %s after a refused approval", c.name, got)
		}

		types = append(types, eventTypes(h.ok(h.eng.RecordCriterionEvidence(ctx(), "pat", "", flow.CriterionEvidenceRequest{ItemID: id, Criterion: "Works offline", Evidence: "https://ci.example.com/run/1", Source: "ci"})).Events)...)
		_, err = h.eng.PRApproved(ctx(), "github", "", slice, "sha-"+slice, "rev")
		wantCode(t, err, flow.CodeConflict)
		if !strings.Contains(err.Error(), `1 of 2 criteria: "Documented"`) {
			t.Fatalf("%s: refusal after one criterion = %v", c.name, err)
		}

		types = append(types, eventTypes(h.ok(h.eng.RecordCriterionEvidence(ctx(), "pat", "", flow.CriterionEvidenceRequest{ItemID: id, Criterion: "Documented", Evidence: "docs/offline.md", Source: "builder"})).Events)...)
		types = append(types, eventTypes(h.ok(h.eng.PRApproved(ctx(), "github", "approve-"+c.name, slice, "sha-"+slice, "rev")).Events)...)
		merged := h.ok(h.eng.PRMerged(ctx(), "github", "", slice, ""))
		sequences = append(sequences, append(types, eventTypes(merged.Events)...))
		if got := h.item(id).Status; got != flow.ItemDone {
			t.Fatalf("%s: item is %s", c.name, got)
		}
	}
	for index := range cases[1:] {
		if refusals[0] != refusals[index+1] {
			t.Fatalf("review refusals differ:\n%s\n%s", refusals[0], refusals[index+1])
		}
		if !slices.Equal(sequences[0], sequences[index+1]) {
			t.Fatalf("review events differ:\n%v\n%v", sequences[0], sequences[index+1])
		}
	}
}

func TestReviewWithoutCriteriaNeedsNoEvidence(t *testing.T) {
	h := newHarness(t, nil)
	for _, c := range []struct {
		name   string
		stages []string
	}{{"with-test", []string{"plan", "execute", "test", "review", "deploy", "release"}}, {"without-test", []string{"plan", "execute", "review", "release"}}} {
		h.workstream(c.name, flow.PartialLimits{})
		h.ok(h.eng.SetWorkstreamStages(ctx(), "pat", "", c.name, c.stages, nil))
		id := h.stageItem(c.name, "ACME-"+c.name, 1)
		h.planStageItem(c.name, id, 1)
		slice, types := h.reviewStageSlice(c.name)
		if slices.Contains(types, flow.EvCriterionEvidenceRecorded) || !slices.Contains(types, flow.EvPRApproved) {
			t.Fatalf("%s: events = %v", c.name, types)
		}
		h.ok(h.eng.PRMerged(ctx(), "github", "", slice, ""))
		if got := h.item(id).Status; got != flow.ItemDone {
			t.Fatalf("%s: item is %s", c.name, got)
		}
	}
}

func TestCriterionEvidenceIsValidatedAndReplayed(t *testing.T) {
	h := newHarness(t, nil)
	h.workstream("team", flow.PartialLimits{})
	h.ok(h.eng.SyncBacklog(ctx(), "pat", "", "team", []flow.BacklogItem{{Ref: "ACME-1", Title: "Offline", Owner: "pat", PredictedTier: intp(1), Criteria: []string{"Works offline"}}}))
	id := h.itemByRef("ACME-1")
	for _, bad := range []struct {
		req  flow.CriterionEvidenceRequest
		want string
	}{
		{flow.CriterionEvidenceRequest{ItemID: id, Criterion: "Works online", Evidence: "link", Source: "ci"}, "no acceptance criterion"},
		{flow.CriterionEvidenceRequest{ItemID: id, Criterion: "Works offline", Evidence: " ", Source: "ci"}, "evidence must be nonblank"},
		{flow.CriterionEvidenceRequest{ItemID: id, Criterion: "Works offline", Evidence: "link", Source: "vibes"}, "evidence source must be one of test, ci, builder, reviewer"},
	} {
		_, err := h.eng.RecordCriterionEvidence(ctx(), "pat", "", bad.req)
		wantCode(t, err, flow.CodeInvalid)
		if !strings.Contains(err.Error(), bad.want) {
			t.Fatalf("%+v: %v", bad.req, err)
		}
	}
	req := flow.CriterionEvidenceRequest{ItemID: id, Criterion: "Works offline", Evidence: "https://ci.example.com/run/1", Source: " Test "}
	if got := eventTypes(h.ok(h.eng.RecordCriterionEvidence(ctx(), "pat", "evidence-1", req)).Events); !slices.Equal(got, []string{flow.EvCriterionEvidenceRecorded}) {
		t.Fatalf("events = %v", got)
	}
	if again := h.ok(h.eng.RecordCriterionEvidence(ctx(), "pat", "evidence-1", req)); !again.Duplicate {
		t.Fatalf("retry = %+v", again)
	}
	if again := h.ok(h.eng.RecordCriterionEvidence(ctx(), "pat", "", req)); len(again.Events) != 0 {
		t.Fatalf("unchanged evidence wrote %v", eventTypes(again.Events))
	}
	h.eng = h.reload()
	got := h.item(id)
	if len(got.CriteriaEvidence) != 1 || got.CriteriaEvidence[0].Source != "test" || got.CriteriaEvidence[0].By != "pat" || got.CriteriaEvidence[0].Evidence != "https://ci.example.com/run/1" {
		t.Fatalf("evidence after replay = %+v", got.CriteriaEvidence)
	}
	if missing := got.MissingEvidence(); len(missing) != 0 {
		t.Fatalf("missing = %v", missing)
	}
}

func TestParseStageSkips(t *testing.T) {
	rules, err := flow.ParseStageSkips("test:max_tier=1,label=docs; release:criteria=none")
	if err != nil {
		t.Fatal(err)
	}
	want := []flow.StageSkipRule{{Stage: "test", MaxTier: intp(1), Label: "docs"}, {Stage: "release", Criteria: "none"}}
	if !reflect.DeepEqual(rules, want) {
		t.Fatalf("%+v", rules)
	}
	if got := flow.StageSkipsText(rules); got != "test when tier at most 1, label docs; release when no acceptance criteria" {
		t.Fatal(got)
	}
	for _, bad := range []string{"test", "test:tier=1", "test:max_tier=one"} {
		if _, err := flow.ParseStageSkips(bad); err == nil {
			t.Fatal(bad)
		}
	}
}

func TestRefineTierRuleIgnoresDefaultedTier(t *testing.T) {
	h := newHarness(t, nil)
	h.workstream("team", flow.PartialLimits{})
	h.ok(h.eng.SetWorkstreamStages(ctx(), "pat", "", "team", fullStages, []flow.StageSkipRule{{Stage: "refine", MaxTier: intp(3)}}))
	h.ok(h.eng.SyncBacklog(ctx(), "pat", "", "team", []flow.BacklogItem{{Ref: "ACME-1", Title: "Unsized", Owner: "pat"}, {Ref: "ACME-2", Title: "Sized", Owner: "pat", PredictedTier: intp(1)}}))
	if !h.item("I1").TierDefaulted {
		t.Fatal("tier not defaulted")
	}
	_, err := h.eng.StartPlan(ctx(), "pat", "", "team", "I1")
	wantCode(t, err, flow.CodeConflict)
	h.ok(h.eng.StartPlan(ctx(), "pat", "", "team", "I2"))
	if got := h.item("I1").SkippedStages; len(got) != 0 {
		t.Fatalf("unsized item skipped %+v", got)
	}
	if !h.item("I2").Skipped("refine") {
		t.Fatal("sized item did not skip refine")
	}
}

func TestStageSkipsReplayUnderASession(t *testing.T) {
	h := newHarness(t, nil)
	h.workstream("team", flow.PartialLimits{})
	h.ok(h.eng.SetWorkstreamStages(ctx(), "pat", "", "team", fullStages, []flow.StageSkipRule{{Stage: "test", MaxTier: intp(1)}}))
	id := h.stageItem("team", "ACME-1", 1)
	h.refineStageItem("team", id, 1)
	h.ok(h.eng.ProposePlan(ctx(), "planner", "", id, []flow.SliceSpec{{Title: "Change", Repo: "acme/app", Approvers: []string{"rev"}}}, "approver"))
	signed := flow.WithSessionAuth(ctx(), "https://issuer.example.com", "pat-id", "approve-plan")
	first := h.ok(h.eng.ApprovePlan(signed, "pat", "approve", id, intp(1)))
	if !slices.Contains(eventTypes(first.Events), flow.EvStageSkipped) {
		t.Fatalf("events = %v", eventTypes(first.Events))
	}
	h.eng = h.reload()
	if retry := h.ok(h.eng.ApprovePlan(signed, "pat", "approve", id, intp(1))); !retry.Duplicate {
		t.Fatalf("retry = %+v", retry)
	}
}

func TestPlanGateRecordsStageSkipsAsGateEvents(t *testing.T) {
	h := planGateHarness(t, flow.PlanGate{Approval: "never"}, intp(1))
	h.ok(h.eng.SetWorkstreamStages(ctx(), "operator", "", "default", fullStages, []flow.StageSkipRule{{Stage: "test", MaxTier: intp(1)}}))
	h.refineStageItem("default", "I1", 1)
	claim := claimGatePlan(h)
	grant, err := h.eng.RunGrant(claim.RunToken)
	if err != nil {
		t.Fatal(err)
	}
	scoped := flow.WithAuth(flow.WithRunGrant(ctx(), grant), "https://issuer.example.com", "planner")
	result := h.ok(h.eng.ProposePlanForRun(scoped, "planner", "propose", claim.RunID, "I1", gateTestSlices))
	types := eventTypes(result.Events)
	index := slices.Index(types, flow.EvStageSkipped)
	if index < 0 || types[index-1] != flow.EvPlanAutoApproved {
		t.Fatalf("events = %v", types)
	}
	if skipped := result.Events[index]; skipped.Actor != flow.SystemActor || skipped.Auth != nil {
		t.Fatalf("skip event actor %s auth %+v", skipped.Actor, skipped.Auth)
	}
	if !h.item("I1").Skipped("test") {
		t.Fatal("test not skipped")
	}
}

func TestInstanceConfigKeepsReleaseWhileItemsWaitForIt(t *testing.T) {
	h := newHarness(t, nil)
	h.workstream("team", flow.PartialLimits{Release: intp(0)})
	id := h.stageItem("team", "ACME-1", 2)
	h.planStageItem("team", id, 2)
	slice, _ := h.reviewStageSlice("team")
	h.ok(h.eng.PRMerged(ctx(), "github", "", slice, ""))
	result := h.ok(h.eng.SetWorkstreamStages(flow.WithInstanceConfig(ctx()), "pat", "", "team", []string{"plan", "execute", "review"}, nil))
	if len(result.Events) != 0 || len(result.Notes) != 1 || !strings.Contains(result.Notes[0], "keeps its stages") {
		t.Fatalf("result = %+v", result)
	}
	if !slices.Contains(h.workstreamView("team").Stages, "release") {
		t.Fatal("release turned off")
	}
}

func TestStageSkipRuleLabelIsNormalisedAndValidated(t *testing.T) {
	h := newHarness(t, nil)
	h.workstream("team", flow.PartialLimits{})
	h.ok(h.eng.SetWorkstreamStages(ctx(), "pat", "", "team", fullStages, []flow.StageSkipRule{{Stage: "test", Label: "  Docs   ONLY "}}))
	got := h.workstreamView("team").StageSkips
	if len(got) != 1 || got[0].Label != "docs only" {
		t.Fatalf("stored rules = %+v", got)
	}
	want, err := flow.NormaliseLabel("  Docs   ONLY ")
	if err != nil || got[0].Label != want {
		t.Fatalf("rule label %q does not match item label form %q (%v)", got[0].Label, want, err)
	}
	h.eng = h.reload()
	if got := h.workstreamView("team").StageSkips; len(got) != 1 || got[0].Label != "docs only" {
		t.Fatalf("reloaded rules = %+v", got)
	}

	for name, label := range map[string]string{
		"too long":     strings.Repeat("a", 41),
		"control char": "docs\x07only",
		"bad start":    "-docs",
		"bad char":     "docs only!",
	} {
		_, err := h.eng.SetWorkstreamStages(ctx(), "pat", "", "team", fullStages, []flow.StageSkipRule{{Stage: "test", Label: label}})
		wantCode(t, err, flow.CodeInvalid)
		if !strings.Contains(err.Error(), "stage skip rule for test: label") {
			t.Fatalf("%s: %v", name, err)
		}
		if _, err := flow.NormaliseStageSkips([]flow.StageSkipRule{{Stage: "test", Label: label}}, fullStages); err == nil {
			t.Fatalf("%s: NormaliseStageSkips accepted %q", name, label)
		}
	}

	// A blank label is still optional: the rule falls back to its other conditions.
	rules, err := flow.NormaliseStageSkips([]flow.StageSkipRule{{Stage: "test", Label: "   ", MaxTier: intp(1)}}, fullStages)
	if err != nil || len(rules) != 1 || rules[0].Label != "" {
		t.Fatalf("blank label: %+v, %v", rules, err)
	}
}
