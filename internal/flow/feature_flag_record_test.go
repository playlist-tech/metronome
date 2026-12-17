package flow_test

import (
	"encoding/json"
	"strings"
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
	if recorded == nil || recorded.Key != "new-checkout" || recorded.Project != "" || recorded.Owner != "pat" || recorded.State != "" || recorded.RecordedBy != "pat" || recorded.RecordedAt.IsZero() || p.h.item("I1").ProposedFeatureFlag != nil {
		t.Fatalf("item record = %+v", recorded)
	}
	r := p.h.release(p.h.item("I1").PlannedRelease)
	if r.FeatureFlag == nil || *r.FeatureFlag != *recorded {
		t.Fatalf("release record = %+v", r.FeatureFlag)
	}
	runs := p.runs()
	if len(runs) != 1 || runs["FF1"].Request.Key != "new-checkout" || runs["FF1"].Request.Project != "" || runs["FF1"].DeclaredProject {
		t.Fatalf("the declared flag was not queued: %+v", runs)
	}

	p.mode("linked")
	if p.run() != 1 {
		t.Fatal("the read did not run")
	}
	if project := calledProjects(t, p); len(project) != 1 || project[0] != "web" {
		t.Fatalf("the declared flag did not reach the provider's project: %v", project)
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

func TestPlanFeatureFlagProjectOtherThanTheBoundOneIsRefusedBeforeTheProvider(t *testing.T) {
	p := newFeatureFlagProvider(t, flow.PartialFeatureFlagSettings{
		Read: flow.PartialFeatureFlagAction{Enabled: new(true), At: new(flow.FeatureFlagAtPlanApproved), Environments: &[]string{"staging"}},
	})
	p.h.ok(proposeWithFeatureFlag(p, nil, &flow.FeatureFlagDeclaration{Key: "new-checkout", Project: "other"}))
	p.h.ok(p.h.eng.ApprovePlan(ctx(), "pat", "", "I1", intp(1)))
	p.mode("linked")
	if p.run() != 1 {
		t.Fatal("the queued read was not reported")
	}
	if calls := p.lines("calls"); len(calls) != 0 {
		t.Fatalf("a declared project other than the bound one reached the provider: %v", calls)
	}
	run := p.runs()["FF1"]
	if run.Result == nil || run.Result.Succeeded() || !strings.Contains(run.Refused, `project "other" is not the project "web" bound`) || run.FailureFlag == "" {
		t.Fatalf("run = %+v", run)
	}
	if record := p.h.item("I1").FeatureFlag; record == nil || record.State != "" || record.Action != "" {
		t.Fatalf("a refused action changed the record: %+v", record)
	}
	p.wantNoSecret()
}

func TestPlanFeatureFlagProjectMatchingTheBoundOneRuns(t *testing.T) {
	p := newFeatureFlagProvider(t, flow.PartialFeatureFlagSettings{
		Read: flow.PartialFeatureFlagAction{Enabled: new(true), At: new(flow.FeatureFlagAtPlanApproved), Environments: &[]string{"staging"}},
	})
	p.h.ok(proposeWithFeatureFlag(p, nil, &flow.FeatureFlagDeclaration{Key: "new-checkout", Project: "web"}))
	p.h.ok(p.h.eng.ApprovePlan(ctx(), "pat", "", "I1", intp(1)))
	if p.run() != 1 || len(p.lines("calls")) != 1 || !p.runs()["FF1"].Result.Succeeded() || p.runs()["FF1"].Refused != "" {
		t.Fatalf("run = %+v", p.runs()["FF1"])
	}
	p.wantNoSecret()
}

func TestPlannedReleaseKeepsItsFirstFeatureFlagAndReapprovalKeepsTheKnownState(t *testing.T) {
	p := newFeatureFlagProvider(t, flow.PartialFeatureFlagSettings{
		Read: flow.PartialFeatureFlagAction{Enabled: new(true), At: new(flow.FeatureFlagAtPlanApproved), Environments: &[]string{"staging"}},
	})
	release := &flow.ReleaseChoice{New: &flow.ReleaseSpec{Name: "Checkout", Owner: "pat", Hypothesis: "a faster checkout sells more"}}
	p.h.ok(proposeWithFeatureFlag(p, release, &flow.FeatureFlagDeclaration{Key: "new-checkout"}))
	p.h.ok(p.h.eng.ApprovePlan(ctx(), "pat", "", "I1", intp(1)))
	p.mode("linked")
	if p.run() != 1 {
		t.Fatal("the read did not run")
	}
	releaseID := p.h.item("I1").PlannedRelease
	known := *p.h.release(releaseID).FeatureFlag
	if known.Key != "new-checkout" || known.State != "on in staging" || known.Link == "" {
		t.Fatalf("release record = %+v", known)
	}

	join := func(ref, id, key string) {
		t.Helper()
		p.h.ok(p.h.eng.SyncBacklog(ctx(), "test", "", "", []flow.BacklogItem{{Ref: "ACME-1", Title: "Checkout", Owner: "pat", PredictedTier: intp(1)}, {Ref: ref, Title: "Basket " + ref, Owner: "pat", PredictedTier: intp(1)}}))
		p.h.ok(p.h.eng.StartPlan(ctx(), "test", "", "", id))
		p.h.ok(p.h.eng.ProposePlanWithFeatureFlag(ctx(), "test", "", id, []flow.SliceSpec{{Title: "slice", Repo: "acme/app", Approvers: []string{"rev"}}}, nil, "", &flow.ReleaseChoice{Release: releaseID}, &flow.FeatureFlagDeclaration{Key: key}))
		p.h.ok(p.h.eng.ApprovePlan(ctx(), "pat", "", id, intp(1)))
		if p.h.item(id).PlannedRelease != releaseID || p.h.item(id).FeatureFlag == nil || p.h.item(id).FeatureFlag.Key != key {
			t.Fatalf("%s = %+v", id, p.h.item(id))
		}
	}
	// A second item naming another flag leaves the release's record as the first item recorded it.
	join("ACME-2", "I2", "new-basket")
	if got := p.h.release(releaseID).FeatureFlag; got == nil || *got != known {
		t.Fatalf("a later item replaced the release record: %+v, want %+v", got, known)
	}
	// An item naming the same flag records it again without forgetting its known state and link.
	join("ACME-3", "I3", "new-checkout")
	got := p.h.release(releaseID).FeatureFlag
	if got == nil || got.Key != "new-checkout" || got.State != known.State || got.Link != known.Link || got.Action != known.Action || got.UpdatedBy != known.UpdatedBy {
		t.Fatalf("re-recording the same key blanked the release record: %+v, want %+v", got, known)
	}
	if record := p.h.item("I3").FeatureFlag; record.State != "" || record.Link != "" {
		t.Fatalf("a new item's record took another item's state: %+v", record)
	}
	before, _ := json.Marshal(p.h.release(releaseID).FeatureFlag)
	var after []byte
	p.h.eng = p.h.reload()
	after, _ = json.Marshal(p.h.release(releaseID).FeatureFlag)
	if string(before) != string(after) {
		t.Fatalf("replay gave %s, want %s", after, before)
	}
	p.wantNoSecret()
}

func TestReapprovedPlanWithTheSameFeatureFlagKeepsTheItemsKnownState(t *testing.T) {
	for name, tc := range map[string]struct {
		first, again string
		carried      bool
	}{
		"same key, no project":               {carried: true},
		"same key, same project":             {first: "web", again: "web", carried: true},
		"same key, another project":          {first: "web", again: "other"},
		"same key, a project named only now": {again: "web"},
	} {
		t.Run(name, func(t *testing.T) {
			p := newFeatureFlagProvider(t, flow.PartialFeatureFlagSettings{
				Read: flow.PartialFeatureFlagAction{Enabled: new(true), At: new(flow.FeatureFlagAtPlanApproved), Environments: &[]string{"staging"}},
			})
			p.h.ok(proposeWithFeatureFlag(p, nil, &flow.FeatureFlagDeclaration{Key: "new-checkout", Project: tc.first}))
			p.h.ok(p.h.eng.ApprovePlan(ctx(), "pat", "", "I1", intp(1)))
			p.mode("linked")
			if p.run() != 1 {
				t.Fatal("the read did not run")
			}
			known := *p.h.item("I1").FeatureFlag
			if known.State == "" || known.Link == "" || known.Action == "" {
				t.Fatalf("the read left no known state: %+v", known)
			}
			p.h.ok(p.h.eng.SendBackPlan(ctx(), "pat", "", "I1", "rework the slices"))
			p.h.ok(p.h.eng.ProposePlanWithFeatureFlag(ctx(), "test", "", "I1", []flow.SliceSpec{{Title: "slice 1", Repo: "acme/app", Approvers: []string{"rev"}}}, nil, "", nil, &flow.FeatureFlagDeclaration{Key: "new-checkout", Project: tc.again}))
			p.h.ok(p.h.eng.ApprovePlan(ctx(), "pat", "", "I1", intp(1)))
			got := p.h.item("I1").FeatureFlag
			if got == nil || got.Key != "new-checkout" || got.Project != tc.again {
				t.Fatalf("re-approval recorded %+v, want new-checkout in project %q", got, tc.again)
			}
			if tc.carried {
				if got.State != known.State || got.Link != known.Link || got.Action != known.Action || got.UpdatedBy != known.UpdatedBy || !got.UpdatedAt.Equal(known.UpdatedAt) {
					t.Fatalf("re-approval blanked the record: %+v, want state and link of %+v", got, known)
				}
			} else if got.State != "" || got.Link != "" || got.Action != "" || got.UpdatedBy != "" || !got.UpdatedAt.IsZero() {
				t.Fatalf("the same key in another project kept the old project's state: %+v", got)
			}
		})
	}
}

func TestProposedFeatureFlagIsClearedWhenThePlanIsDeclinedDroppedOrParked(t *testing.T) {
	for name, end := range map[string]func(p *featureFlagProvider){
		"declined": func(p *featureFlagProvider) {
			p.h.ok(p.h.eng.SendBackPlan(ctx(), "pat", "", "I1", "split the slice"))
		},
		"plan dropped": func(p *featureFlagProvider) {
			p.h.ok(p.h.eng.DropPlan(ctx(), "pat", "", "I1"))
		},
		"parked": func(p *featureFlagProvider) {
			p.h.ok(p.h.eng.RaiseFlag(ctx(), "test", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskAnswer, "Which format?", "pat"))
			p.h.clock.advance(p.h.cfg.AskTimeout)
			if result := p.h.ok(p.h.eng.Tick(ctx())); releaseEventCount(result, flow.EvItemParked) != 1 {
				t.Fatalf("the item was not parked: %+v", result.Events)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			p := newFeatureFlagProvider(t, flow.PartialFeatureFlagSettings{})
			p.h.ok(proposeWithFeatureFlag(p, nil, &flow.FeatureFlagDeclaration{Key: "new-checkout"}))
			if p.h.item("I1").ProposedFeatureFlag == nil {
				t.Fatal("no proposed flag")
			}
			end(p)
			it := p.h.item("I1")
			if len(it.Proposal) != 0 {
				t.Fatalf("the plan still has a proposal: %+v", it)
			}
			if it.ProposedFeatureFlag != nil {
				t.Fatalf("%s plan left proposed_feature_flag %+v", name, it.ProposedFeatureFlag)
			}
			p.h.eng = p.h.reload()
			if p.h.item("I1").ProposedFeatureFlag != nil {
				t.Fatal("replay brought the proposed flag back")
			}
		})
	}
}

func TestSentBackPlanMemberNoLongerSuppliesItsPlannedReleasesFeatureFlag(t *testing.T) {
	setup := func(t *testing.T) (*featureFlagProvider, string, func(ref, id string, flag *flow.FeatureFlagDeclaration)) {
		t.Helper()
		p := newFeatureFlagProvider(t, flow.PartialFeatureFlagSettings{})
		release := &flow.ReleaseChoice{New: &flow.ReleaseSpec{Name: "Checkout", Owner: "pat", Hypothesis: "a faster checkout sells more"}}
		p.h.ok(proposeWithFeatureFlag(p, release, &flow.FeatureFlagDeclaration{Key: "new-checkout"}))
		p.h.ok(p.h.eng.ApprovePlan(ctx(), "pat", "", "I1", intp(1)))
		releaseID := p.h.item("I1").PlannedRelease
		if got := p.h.release(releaseID).FeatureFlag; got == nil || got.Key != "new-checkout" {
			t.Fatalf("release record = %+v", got)
		}
		join := func(ref, id string, flag *flow.FeatureFlagDeclaration) {
			t.Helper()
			p.h.ok(p.h.eng.SyncBacklog(ctx(), "test", "", "", []flow.BacklogItem{{Ref: "ACME-1", Title: "Checkout", Owner: "pat", PredictedTier: intp(1)}, {Ref: ref, Title: "Basket " + ref, Owner: "pat", PredictedTier: intp(1)}}))
			p.h.ok(p.h.eng.StartPlan(ctx(), "test", "", "", id))
			p.h.ok(p.h.eng.ProposePlanWithFeatureFlag(ctx(), "test", "", id, []flow.SliceSpec{{Title: "slice", Repo: "acme/app", Approvers: []string{"rev"}}}, nil, "", &flow.ReleaseChoice{Release: releaseID}, flag))
			p.h.ok(p.h.eng.ApprovePlan(ctx(), "pat", "", id, intp(1)))
			if p.h.item(id).PlannedRelease != releaseID {
				t.Fatalf("%s did not join %s: %+v", id, releaseID, p.h.item(id))
			}
		}
		return p, releaseID, join
	}
	sendBack := func(t *testing.T, p *featureFlagProvider, releaseID, id string) {
		t.Helper()
		p.h.ok(p.h.eng.SendBackPlan(ctx(), "pat", "", id, "rework the slices"))
		if p.h.item(id).PlannedRelease != "" {
			t.Fatalf("%s is still in %s", id, releaseID)
		}
		for _, m := range p.h.release(releaseID).Members {
			if m.ItemID == id {
				t.Fatalf("%s is still a member of %s", id, releaseID)
			}
		}
	}
	replayed := func(t *testing.T, p *featureFlagProvider, releaseID string) {
		t.Helper()
		before, _ := json.Marshal(p.h.release(releaseID).FeatureFlag)
		p.h.eng = p.h.reload()
		after, _ := json.Marshal(p.h.release(releaseID).FeatureFlag)
		if string(before) != string(after) {
			t.Fatalf("replay gave %s, want %s", after, before)
		}
		p.wantNoSecret()
	}

	t.Run("a later member's flag replaces the withdrawn one", func(t *testing.T) {
		p, releaseID, join := setup(t)
		sendBack(t, p, releaseID, "I1")
		if got := p.h.release(releaseID).FeatureFlag; got != nil {
			t.Fatalf("the release kept the withdrawn member's flag: %+v", got)
		}
		join("ACME-2", "I2", &flow.FeatureFlagDeclaration{Key: "new-basket"})
		if got := p.h.release(releaseID).FeatureFlag; got == nil || got.Key != "new-basket" {
			t.Fatalf("release record = %+v, want new-basket", got)
		}
		replayed(t, p, releaseID)
	})
	t.Run("a remaining member without a flag leaves none", func(t *testing.T) {
		p, releaseID, join := setup(t)
		join("ACME-2", "I2", nil)
		sendBack(t, p, releaseID, "I1")
		if got := p.h.release(releaseID).FeatureFlag; got != nil {
			t.Fatalf("the release kept the withdrawn member's flag: %+v", got)
		}
		replayed(t, p, releaseID)
	})
	t.Run("a remaining member's flag is shown", func(t *testing.T) {
		p, releaseID, join := setup(t)
		join("ACME-2", "I2", &flow.FeatureFlagDeclaration{Key: "new-basket"})
		sendBack(t, p, releaseID, "I1")
		got := p.h.release(releaseID).FeatureFlag
		if got == nil || *got != *p.h.item("I2").FeatureFlag {
			t.Fatalf("release record = %+v, want I2's %+v", got, p.h.item("I2").FeatureFlag)
		}
		replayed(t, p, releaseID)
	})
	t.Run("withdrawing another member keeps the release's flag", func(t *testing.T) {
		p, releaseID, join := setup(t)
		known := *p.h.release(releaseID).FeatureFlag
		join("ACME-2", "I2", &flow.FeatureFlagDeclaration{Key: "new-basket"})
		sendBack(t, p, releaseID, "I2")
		if got := p.h.release(releaseID).FeatureFlag; got == nil || *got != known {
			t.Fatalf("release record = %+v, want %+v", got, known)
		}
		replayed(t, p, releaseID)
	})
}

func TestPlanGateLeavesAFeatureFlagItsProposerCannotChooseToTheOwner(t *testing.T) {
	propose := func(t *testing.T, featureFlag *flow.FeatureFlagDeclaration) *harness {
		t.Helper()
		h := permissionHarness(t)
		h.ok(h.eng.SetPlanGate(ctx(), "operator", "", "team", flow.PlanGate{Approval: "never"}))
		claimed := h.ok(h.eng.ClaimPlan(ctx(), "sam", "", "planner", "team", "I2"))
		claim, _ := flow.PlanClaimFrom(claimed)
		grant, err := h.eng.RunGrant(claimed.RunToken)
		if err != nil {
			t.Fatal(err)
		}
		specs := []flow.SliceSpec{{Title: "API", Repo: "acme/app", Approvers: []string{"rev"}}}
		h.ok(h.eng.ProposeRunPlanWithFeatureFlag(flow.WithRunGrant(ctx(), grant), "sam", "", claim.RunID, "I2", specs, nil, nil, featureFlag, false))
		return h
	}
	t.Run("a declared flag waits for a person", func(t *testing.T) {
		h := propose(t, &flow.FeatureFlagDeclaration{Key: "new-checkout", Project: "web"})
		if it := h.item("I2"); it.Status != flow.ItemPlanning || it.AutoApproval != nil || it.FeatureFlag != nil || it.ProposedFeatureFlag == nil {
			t.Fatalf("I2 = %s auto=%+v flag=%+v; want the plan waiting for its owner with the flag still proposed", it.Status, it.AutoApproval, it.FeatureFlag)
		}
		if question := h.openFlagQuestion("I2", flow.AskApprove); !strings.Contains(question, `records feature_flag "new-checkout" in project "web"`) {
			t.Fatalf("the approval ask does not name the flag and its project: %q", question)
		}
		h.ok(h.eng.ApprovePlan(ctx(), "pat", "", "I2", nil))
		if record := h.item("I2").FeatureFlag; record == nil || record.Key != "new-checkout" || record.RecordedBy != "pat" {
			t.Fatalf("record = %+v after the owner approved", record)
		}
	})
	t.Run("a plan without a flag is approved by the gate", func(t *testing.T) {
		h := propose(t, nil)
		if it := h.item("I2"); it.Status != flow.ItemExecuting || it.AutoApproval == nil {
			t.Fatalf("I2 = %s auto=%+v; want the plan gate to approve it", it.Status, it.AutoApproval)
		}
	})
}

// calledProjects is the project of each request the provider command received, in order.
func calledProjects(t *testing.T, p *featureFlagProvider) []string {
	t.Helper()
	var projects []string
	for _, call := range p.lines("calls") {
		var request flow.FeatureFlagRequest
		if err := json.Unmarshal([]byte(call), &request); err != nil {
			t.Fatal(err)
		}
		projects = append(projects, request.Project)
	}
	return projects
}

func TestQueuedFeatureFlagActionWithoutADeclaredProjectRunsAgainstTheProjectBoundWhenItRuns(t *testing.T) {
	for name, tc := range map[string]struct {
		declared *flow.FeatureFlagDeclaration
		refused  bool
	}{
		"no project named": {declared: &flow.FeatureFlagDeclaration{Key: "new-checkout"}},
		"declared project": {declared: &flow.FeatureFlagDeclaration{Key: "new-checkout", Project: "web"}, refused: true},
	} {
		t.Run(name, func(t *testing.T) {
			p := newFeatureFlagProvider(t, flow.PartialFeatureFlagSettings{
				Change: flow.PartialFeatureFlagAction{Enabled: new(true), At: new(flow.FeatureFlagAtSliceMerged), Environments: &[]string{"staging"}},
			})
			p.h.ok(proposeWithFeatureFlag(p, nil, tc.declared))
			p.h.ok(p.h.eng.ApprovePlan(ctx(), "pat", "", "I1", intp(1)))
			if record := p.h.item("I1").FeatureFlag; record == nil || record.Project != tc.declared.Project {
				t.Fatalf("record = %+v; want only the plan's own project stored", record)
			}
			p.h.ok(p.h.eng.PRMerged(ctx(), "github", "", p.h.claimAndApprove(), ""))
			queued := p.runs()["FF1"]
			if queued.Result != nil || queued.Request.Project != tc.declared.Project || queued.DeclaredProject != tc.refused {
				t.Fatalf("queued = %+v; want the plan's own project, if any, stored", queued)
			}
			params := map[string]string{"project": "shop"}
			p.h.ok(p.h.eng.SetPublisher(ctx(), "owner", "", "default", "flags", flow.PublisherPatch{SourcePatch: flow.SourcePatch{Params: &params}}))
			p.mode("linked")
			if p.run() != 1 {
				t.Fatal("the queued change was not reported")
			}
			run := p.runs()["FF1"]
			if tc.refused {
				if calls := p.lines("calls"); len(calls) != 0 || run.Result.Succeeded() || !strings.Contains(run.Refused, `project "web" is not the project "shop" bound`) {
					t.Fatalf("run = %+v calls = %v; want a declared project other than the bound one refused", run, calls)
				}
			} else if projects := calledProjects(t, p); len(projects) != 1 || projects[0] != "shop" || run.Refused != "" || !run.Result.Succeeded() || run.Request.Project != "" {
				t.Fatalf("run = %+v projects = %v; want it run against the re-bound project", run, projects)
			}
			p.wantNoSecret()
		})
	}
}

func TestPlannedReleaseShowsItsMembersCurrentFeatureFlag(t *testing.T) {
	p := newFeatureFlagProvider(t, flow.PartialFeatureFlagSettings{})
	p.h.ok(proposeWithFeatureFlag(p, nil, &flow.FeatureFlagDeclaration{Key: "new-checkout"}))
	p.h.ok(p.h.eng.ApprovePlan(ctx(), "pat", "", "I1", intp(1)))
	p.h.ok(p.h.eng.CreatePlannedRelease(ctx(), "pat", "", flow.CreateReleaseRequest{Workstream: "default", Items: []string{"I1"},
		ReleaseSpec: flow.ReleaseSpec{Name: "Checkout", Owner: "pat", Hypothesis: "a faster checkout sells more"}}))
	releaseID := p.h.item("I1").PlannedRelease
	if got := p.h.release(releaseID).FeatureFlag; got == nil || got.Key != "new-checkout" {
		t.Fatalf("release record = %+v, want the member's new-checkout", got)
	}
	p.h.ok(p.h.eng.SendBackPlan(ctx(), "pat", "", "I1", "rework the slices"))
	p.h.ok(p.h.eng.ProposePlanWithFeatureFlag(ctx(), "test", "", "I1", []flow.SliceSpec{{Title: "slice 1", Repo: "acme/app", Approvers: []string{"rev"}}}, nil, "", nil, &flow.FeatureFlagDeclaration{Key: "new-basket"}))
	p.h.ok(p.h.eng.ApprovePlan(ctx(), "pat", "", "I1", intp(1)))
	if p.h.item("I1").PlannedRelease != releaseID {
		t.Fatalf("I1 left %s", releaseID)
	}
	got := p.h.release(releaseID).FeatureFlag
	if got == nil || *got != *p.h.item("I1").FeatureFlag || got.Key != "new-basket" {
		t.Fatalf("release record = %+v, want I1's re-approved %+v", got, p.h.item("I1").FeatureFlag)
	}
	var listed []flow.PlannedRelease
	p.h.eng.View(func(s *flow.State) { listed = s.PlannedReleasesIn("default") })
	if len(listed) != 1 || listed[0].FeatureFlag == nil || listed[0].FeatureFlag.Key != "new-basket" {
		t.Fatalf("listed releases = %+v", listed)
	}
	p.wantNoSecret()
}

func TestItemFeatureFlagActionsUseTheItemsRolloutFlagThenItsPlannedReleasesThenItsRecordedKey(t *testing.T) {
	for name, tc := range map[string]struct {
		own       *flow.RolloutPlan
		inRelease bool
		release   *flow.ReleaseRollout
		want      string
		project   string
	}{
		"item rollout flag":                  {own: &flow.RolloutPlan{Flag: "new-export"}, inRelease: true, release: checkoutRollout, want: "new-export"},
		"planned release's rollout flag":     {inRelease: true, release: checkoutRollout, want: "new-checkout"},
		"recorded key, no rollout release":   {want: "new-basket", project: "web"},
		"recorded key, release with no flag": {inRelease: true, want: "new-basket", project: "web"},
	} {
		t.Run(name, func(t *testing.T) {
			p := newFeatureFlagProvider(t, flow.PartialFeatureFlagSettings{
				Change: flow.PartialFeatureFlagAction{Enabled: new(true), At: new(flow.FeatureFlagAtSliceMerged), Environments: &[]string{"staging"}},
			})
			p.h.ok(p.h.eng.SyncBacklog(ctx(), "test", "", "", []flow.BacklogItem{{Ref: "ACME-1", Title: "Basket", Owner: "pat", PredictedTier: intp(1), Rollout: tc.own}}))
			p.h.ok(p.h.eng.StartPlan(ctx(), "test", "", "", "I1"))
			var release *flow.ReleaseChoice
			if tc.inRelease {
				release = &flow.ReleaseChoice{New: &flow.ReleaseSpec{Name: "Basket", Owner: "pat", Hypothesis: "a faster basket sells more", PlannedIn: "refine", Rollout: tc.release}}
			}
			p.h.ok(p.h.eng.ProposePlanWithFeatureFlag(ctx(), "test", "", "I1", []flow.SliceSpec{{Title: "slice 1", Repo: "acme/app", Approvers: []string{"rev"}}}, nil, "", release, &flow.FeatureFlagDeclaration{Key: "new-basket", Project: "web"}))
			p.h.ok(p.h.eng.ApprovePlan(ctx(), "pat", "", "I1", intp(1)))
			if release != nil && p.h.item("I1").PlannedRelease == "" {
				t.Fatalf("I1 = %+v; want it in a planned release", p.h.item("I1"))
			}
			p.h.ok(p.h.eng.PRMerged(ctx(), "github", "", p.h.claimAndApprove(), ""))
			queued, ok := p.runs()["FF1"]
			if !ok || queued.ItemID != "I1" || queued.Point != flow.FeatureFlagAtSliceMerged || queued.Request.Key != tc.want || queued.Request.Project != tc.project {
				t.Fatalf("queued = %+v (found %t); want the change on %q in project %q", queued, ok, tc.want, tc.project)
			}
		})
	}
}

// A read whose provider call has started when the plan is sent back still reports, so it must not write its state onto
// the same key the re-approved plan records in another project.
func TestStartedFeatureFlagActionDoesNotUpdateTheSameKeyRecordedInAnotherProject(t *testing.T) {
	for name, tc := range map[string]struct {
		again   string
		carried bool
	}{
		"re-approved with no project":    {carried: true},
		"re-approved in another project": {again: "other"},
	} {
		t.Run(name, func(t *testing.T) {
			p := newFeatureFlagProvider(t, flow.PartialFeatureFlagSettings{
				Read: flow.PartialFeatureFlagAction{Enabled: new(true), At: new(flow.FeatureFlagAtPlanApproved), Environments: &[]string{"staging"}},
			})
			p.h.ok(proposeWithFeatureFlag(p, nil, &flow.FeatureFlagDeclaration{Key: "new-checkout"}))
			p.h.ok(p.h.eng.ApprovePlan(ctx(), "pat", "", "I1", intp(1)))
			if queued, ok := p.runs()["FF1"]; !ok || queued.Result != nil || queued.DeclaredProject || queued.Request.Key != "new-checkout" {
				t.Fatalf("queued = %+v (found %t); want a pending read of new-checkout with no project", queued, ok)
			}
			p.mode("linked")
			command := p.command()
			reapproveMidCall := func(request []byte, credential string) ([]byte, error) {
				p.h.ok(p.h.eng.SendBackPlan(ctx(), "pat", "", "I1", "rework the slices"))
				p.h.ok(p.h.eng.ProposePlanWithFeatureFlag(ctx(), "test", "", "I1", []flow.SliceSpec{{Title: "slice 1", Repo: "acme/app", Approvers: []string{"rev"}}}, nil, "", nil, &flow.FeatureFlagDeclaration{Key: "new-checkout", Project: tc.again}))
				p.h.ok(p.h.eng.ApprovePlan(ctx(), "pat", "", "I1", intp(1)))
				if got := p.h.item("I1").FeatureFlag; got == nil || got.Project != tc.again || got.State != "" || got.Link != "" {
					t.Fatalf("re-approval recorded %+v, want new-checkout in project %q with no known state", got, tc.again)
				}
				return command(request, credential)
			}
			provider := flow.FeatureFlagProvider{Name: "acme-flags", CredentialEnv: "ACME_FLAGS_TOKEN", Actions: flow.FeatureFlagActions}
			if _, err := p.h.eng.RunFeatureFlags(ctx(), "flags-loop", "default", provider, featureFlagSecret, reapproveMidCall); err != nil {
				t.Fatal(err)
			}
			if run := p.runs()["FF1"]; run.Result == nil || !run.Result.Succeeded() || run.Result.State == "" || run.Result.Link == "" {
				t.Fatalf("run = %+v result = %+v; want the started read done with a state and link", run, run.Result)
			}
			got := p.h.item("I1").FeatureFlag
			if tc.carried {
				if got.State == "" || got.Link == "" || got.Action != "FF1" {
					t.Fatalf("record = %+v; want the done read's state and link", got)
				}
			} else if got.State != "" || got.Link != "" || got.Action != "" || got.UpdatedBy != "" || !got.UpdatedAt.IsZero() {
				t.Fatalf("a read queued with no project wrote its state onto the key recorded in project %q: %+v", tc.again, got)
			}
			p.h.eng = p.h.reload()
			if replayed := p.h.item("I1").FeatureFlag; *replayed != *got {
				t.Fatalf("replay gave %+v, want %+v", replayed, got)
			}
			p.wantNoSecret()
		})
	}
}

func TestPlanApprovedFeatureFlagActionUsesTheRolloutFlagOfAReleaseJoinedInTheSameApproval(t *testing.T) {
	for name, joinsExisting := range map[string]bool{
		"release created by the approval": false,
		"release joined by the approval":  true,
	} {
		t.Run(name, func(t *testing.T) {
			p := newFeatureFlagProvider(t, flow.PartialFeatureFlagSettings{
				Read: flow.PartialFeatureFlagAction{Enabled: new(true), At: new(flow.FeatureFlagAtPlanApproved), Environments: &[]string{"staging"}},
			})
			newRelease := &flow.ReleaseChoice{New: &flow.ReleaseSpec{Name: "Checkout", Owner: "pat", Hypothesis: "a faster checkout sells more", PlannedIn: "refine", Rollout: checkoutRollout}}
			item, release := "I1", newRelease
			p.h.ok(p.h.eng.SyncBacklog(ctx(), "test", "", "", []flow.BacklogItem{{Ref: "ACME-1", Title: "Checkout", Owner: "pat", PredictedTier: intp(1)}, {Ref: "ACME-2", Title: "Basket", Owner: "pat", PredictedTier: intp(1)}}))
			if joinsExisting {
				p.h.ok(p.h.eng.StartPlan(ctx(), "test", "", "", "I1"))
				p.h.ok(p.h.eng.ProposePlanWithFeatureFlag(ctx(), "test", "", "I1", []flow.SliceSpec{{Title: "slice 1", Repo: "acme/app", Approvers: []string{"rev"}}}, nil, "", newRelease, nil))
				p.h.ok(p.h.eng.ApprovePlan(ctx(), "pat", "", "I1", intp(1)))
				releaseID := p.h.item("I1").PlannedRelease
				if releaseID == "" {
					t.Fatalf("I1 = %+v; want it in a planned release", p.h.item("I1"))
				}
				item, release = "I2", &flow.ReleaseChoice{Release: releaseID}
			}
			p.h.ok(p.h.eng.StartPlan(ctx(), "test", "", "", item))
			p.h.ok(p.h.eng.ProposePlanWithFeatureFlag(ctx(), "test", "", item, []flow.SliceSpec{{Title: "slice", Repo: "acme/app", Approvers: []string{"rev"}}}, nil, "", release, &flow.FeatureFlagDeclaration{Key: "new-basket", Project: "web"}))
			p.h.ok(p.h.eng.ApprovePlan(ctx(), "pat", "", item, intp(1)))
			if p.h.item(item).PlannedRelease == "" {
				t.Fatalf("%s = %+v; want it in a planned release", item, p.h.item(item))
			}
			var reads []flow.FeatureFlagRun
			for _, run := range p.runs() {
				if run.ItemID == item && run.Point == flow.FeatureFlagAtPlanApproved {
					reads = append(reads, run)
				}
			}
			if len(reads) != 1 || reads[0].Request.Key != "new-checkout" || reads[0].Request.Project != "" || reads[0].DeclaredProject {
				t.Fatalf("plan_approved runs of %s = %+v; want one read of the release's new-checkout with no project", item, reads)
			}
		})
	}
}
