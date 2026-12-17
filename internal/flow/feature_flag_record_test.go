package flow_test

import (
	"encoding/json"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
)

func proposeWithFeatureFlag(p *featureFlagProvider, release *flow.ReleaseChoice, featureFlag *flow.FeatureFlagDeclaration) (flow.Result, error) {
	p.h.ok(p.h.eng.SyncBacklog(ctx(), "test", "", "", []flow.BacklogItem{{Ref: "ACME-1", Title: "Checkout", Owner: "pat", PredictedTier: intp(1)}}))
	p.h.ok(p.h.eng.StartPlan(ctx(), "test", "", "", "I1"))
	return p.h.eng.ProposePlanWithFeatureFlag(ctx(), "test", "", "I1", []flow.SliceSpec{{Title: "slice 1", Repo: "acme/app", Approvers: []string{"rev"}}}, nil, "", release, featureFlag)
}

func TestPlanFeatureFlagIsRecordedOnTheItemAndItsPlannedReleaseAndFollowsTheLatestAction(t *testing.T) {
	p := newFeatureFlagProvider(t, flow.PartialFeatureFlagSettings{
		Read:   flow.PartialFeatureFlagAction{Enabled: new(true), At: new(flow.FeatureFlagAtPlanApproved), Environments: &[]string{"staging"}},
		Change: flow.PartialFeatureFlagAction{Enabled: new(true), At: new(flow.FeatureFlagAtSliceMerged), Environments: &[]string{"staging"}},
	})
	release := &flow.ReleaseChoice{New: &flow.ReleaseSpec{Name: "Checkout", Owner: "pat", Hypothesis: "a faster checkout sells more"}}
	p.h.ok(proposeWithFeatureFlag(p, release, &flow.FeatureFlagDeclaration{Key: "new-checkout"}))
	if p.h.item("I1").FeatureFlag != nil || p.h.item("I1").ProposedFeatureFlag == nil {
		t.Fatalf("a proposed flag was recorded before approval: %+v", p.h.item("I1"))
	}
	p.h.ok(p.h.eng.ApprovePlan(ctx(), "pat", "", "I1", intp(1)))

	recorded := p.h.item("I1").FeatureFlag
	if recorded == nil || recorded.Key != "new-checkout" || recorded.Project != "web" || recorded.Owner != "pat" || recorded.State != "" || recorded.RecordedBy != "pat" || recorded.RecordedAt.IsZero() || p.h.item("I1").ProposedFeatureFlag != nil {
		t.Fatalf("item record = %+v", recorded)
	}
	r := p.h.release(p.h.item("I1").PlannedRelease)
	if r.FeatureFlag == nil || *r.FeatureFlag != *recorded {
		t.Fatalf("release record = %+v", r.FeatureFlag)
	}
	runs := p.runs()
	if len(runs) != 1 || runs["FF1"].Request.Key != "new-checkout" || runs["FF1"].Request.Project != "web" {
		t.Fatalf("the declared flag did not reach the provider: %+v", runs)
	}

	p.mode("linked")
	if p.run() != 1 {
		t.Fatal("the read did not run")
	}
	for _, record := range []*flow.FeatureFlagRecord{p.h.item("I1").FeatureFlag, p.h.release(r.ID).FeatureFlag} {
		if record == nil || record.State != "on in staging" || record.Link != "https://flags.example.com/acme/new-checkout" || record.Action != "FF1" || record.UpdatedBy != "flags-loop" || record.UpdatedAt.IsZero() || record.RecordedBy != "pat" {
			t.Fatalf("record after the read = %+v", record)
		}
	}

	p.mode("leak")
	p.h.ok(p.h.eng.PRMerged(ctx(), "github", "", p.h.claimAndApprove(), ""))
	if p.run() != 1 || p.runs()["FF2"].Result.Succeeded() {
		t.Fatalf("the leaking change = %+v", p.runs()["FF2"])
	}
	if record := p.h.item("I1").FeatureFlag; record.Action != "FF1" || record.State != "on in staging" {
		t.Fatalf("a failed action changed the record: %+v", record)
	}
	recordedEvents := 0
	for _, event := range p.h.eng.EventsAfter(0, 100000) {
		if event.Type == flow.EvFeatureFlagRecorded {
			recordedEvents++
			if event.Actor != "pat" || event.At.IsZero() {
				t.Fatalf("recorded event = %+v", event)
			}
		}
	}
	if recordedEvents != 1 {
		t.Fatalf("feature_flag_recorded events = %d", recordedEvents)
	}
	before, _ := json.Marshal(p.h.item("I1").FeatureFlag)
	var after []byte
	p.h.eng = p.h.reload()
	p.h.eng.View(func(s *flow.State) { after, _ = json.Marshal(s.Items["I1"].FeatureFlag) })
	if string(before) != string(after) {
		t.Fatalf("replay gave %s, want %s", after, before)
	}
	p.wantNoSecret()
}

func TestPlanWithoutAFeatureFlagRecordsNone(t *testing.T) {
	p := newFeatureFlagProvider(t, flow.PartialFeatureFlagSettings{})
	p.h.ok(proposeWithFeatureFlag(p, nil, nil))
	p.h.ok(p.h.eng.ApprovePlan(ctx(), "pat", "", "I1", intp(1)))
	if p.h.item("I1").FeatureFlag != nil || p.h.item("I1").ProposedFeatureFlag != nil {
		t.Fatalf("record = %+v", p.h.item("I1").FeatureFlag)
	}
	for _, event := range p.h.eng.EventsAfter(0, 100000) {
		if event.Type == flow.EvFeatureFlagRecorded {
			t.Fatalf("a plan without a feature_flag recorded one: %s", event.Data)
		}
	}
}

func TestPlanFeatureFlagDeclarationIsChecked(t *testing.T) {
	for name, declared := range map[string]flow.FeatureFlagDeclaration{
		"no key":     {Project: "web"},
		"multi-line": {Key: "new\ncheckout"},
		"too long":   {Key: string(make([]byte, 201))},
	} {
		t.Run(name, func(t *testing.T) {
			p := newFeatureFlagProvider(t, flow.PartialFeatureFlagSettings{})
			_, err := proposeWithFeatureFlag(p, nil, &declared)
			wantCode(t, err, flow.CodeInvalid)
			if len(p.h.item("I1").Proposal) != 0 {
				t.Fatal("a refused declaration left a proposal")
			}
		})
	}
}
