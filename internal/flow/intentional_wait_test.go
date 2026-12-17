package flow_test

import (
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

func sliceSubject(id string) flow.Subject { return flow.Subject{Kind: flow.SubjectSlice, ID: id} }
func itemSubject(id string) flow.Subject  { return flow.Subject{Kind: flow.SubjectItem, ID: id} }

func TestIntentionalWaitSuppressesNoRunnerUntilTheRevisitDate(t *testing.T) {
	for _, target := range []flow.Subject{sliceSubject("I1.1"), itemSubject("I1")} {
		t.Run(target.Kind, func(t *testing.T) {
			h := noRunnerHarness(t, nil)
			h.backlog(1)
			h.approvedItem("I1", 1)
			if got := h.noRunnerFindings(); len(got) != 1 {
				t.Fatalf("findings before the annotation = %+v", got)
			}
			revisit := h.clock.Now().Add(48 * time.Hour)
			result := h.ok(h.eng.SetIntentionalWait(ctx(), "pat", "", target, "Waiting for the vendor release", revisit))
			wantEventTypes(t, result, flow.EvFlowWaitAnnotated)
			if got := h.noRunnerFindings(); len(got) != 0 {
				t.Fatalf("an annotated wait fired: %+v", got)
			}
			h.clock.advance(48*time.Hour - time.Minute)
			if got := h.noRunnerFindings(); len(got) != 0 {
				t.Fatalf("fired a minute before the revisit date: %+v", got)
			}
			h.clock.advance(time.Minute)
			if got := h.noRunnerFindings(); len(got) != 1 || got[0].Key != "I1.1" {
				t.Fatalf("did not raise again at the revisit date: %+v", got)
			}
		})
	}
}

func TestIntentionalWaitOnTheBlockerSuppressesItsOneChainFinding(t *testing.T) {
	h := noRunnerHarness(t, nil)
	h.backlog(1)
	h.ok(h.eng.StartPlan(ctx(), "test", "", "", "I1"))
	h.ok(h.eng.ProposePlan(ctx(), "test", "", "I1", []flow.SliceSpec{
		{Title: "one", Repo: "acme/app", Approvers: []string{"rev"}},
		{Title: "two", Repo: "acme/app", Approvers: []string{"rev"}, After: []int{1}},
		{Title: "three", Repo: "acme/app", Approvers: []string{"rev"}, After: []int{2}},
	}, ""))
	h.ok(h.eng.ApprovePlan(ctx(), "pat", "", "I1", nil))
	if got := h.noRunnerFindings(); len(got) != 1 || got[0].Key != "I1.1" || !strings.HasSuffix(got[0].Summary, "; 2 waiting behind it") {
		t.Fatalf("findings = %+v", got)
	}

	h.ok(h.eng.SetIntentionalWait(ctx(), "pat", "", sliceSubject("I1.3"), "Last in line on purpose", h.clock.Now().Add(time.Hour)))
	if got := h.noRunnerFindings(); len(got) != 1 || got[0].Key != "I1.1" {
		t.Fatalf("annotating a waiting slice moved the blocker's finding: %+v", got)
	}
	h.ok(h.eng.SetIntentionalWait(ctx(), "pat", "", sliceSubject("I1.1"), "Starts after the freeze", h.clock.Now().Add(time.Hour)))
	if got := h.noRunnerFindings(); len(got) != 0 {
		t.Fatalf("an annotated blocker still fired for its chain: %+v", got)
	}
	var blockers []flow.SliceBlocker
	h.eng.View(func(s *flow.State) { blockers = s.SliceBlockers("default") })
	if len(blockers) != 2 || blockers[0].ID != "I1.1" || blockers[0].Behind != 2 {
		t.Fatalf("the annotation changed the blocker chain itself: %+v", blockers)
	}
	h.clock.advance(time.Hour)
	if got := h.noRunnerFindings(); len(got) != 1 || got[0].Key != "I1.1" || !strings.HasSuffix(got[0].Summary, "; 2 waiting behind it") {
		t.Fatalf("after the revisit date = %+v", got)
	}
}

func TestIntentionalWaitClearsTheHeldSubmittedNoPRFindingAndItNotifiesAgainOnTheRevisitDate(t *testing.T) {
	h := submittedNoPRHarness(t, "1h")
	h.backlog(1)
	h.approvedItem("I1", 1)
	h.claim("runner")
	h.ok(h.eng.Submit(ctx(), "runner", "", h.slice("I1.1").RunID, "metronome/I1.1"))
	h.clock.advance(2 * time.Hour)
	wantEventTypes(t, h.submittedNoPRRound(), flow.EvWatchNotified, flow.EvFlowFindingsHeld)

	revisit := h.clock.Now().Add(24 * time.Hour)
	h.ok(h.eng.SetIntentionalWait(ctx(), "rev", "", sliceSubject("I1.1"), "PR opens after the API review", revisit))
	if got := h.submittedNoPRFindings(); len(got) != 0 {
		t.Fatalf("an annotated wait fired: %+v", got)
	}
	wantEventTypes(t, h.submittedNoPRRound(), flow.EvFlowFindingsHeld)
	h.clock.advance(23 * time.Hour)
	wantEventTypes(t, h.submittedNoPRRound())

	h.clock.advance(time.Hour)
	got := h.submittedNoPRFindings()
	if len(got) != 1 || got[0].Key != "I1.1" {
		t.Fatalf("did not raise again at the revisit date: %+v", got)
	}
	wantEventTypes(t, h.submittedNoPRRound(), flow.EvWatchNotified, flow.EvFlowFindingsHeld)
}

func TestIntentionalWaitClearRaisesTheFindingAgainAndIsSafeToRepeat(t *testing.T) {
	h := noRunnerHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	revisit := h.clock.Now().Add(24 * time.Hour)
	h.ok(h.eng.SetIntentionalWait(ctx(), "pat", "set-1", sliceSubject("I1.1"), "  Blocked on design  ", revisit))
	if sl := h.slice("I1.1"); sl.IntentionalWait == nil || sl.IntentionalWait.Reason != "Blocked on design" || sl.IntentionalWait.By != "pat" || !sl.IntentionalWait.RevisitAt.Equal(revisit) {
		t.Fatalf("annotation = %+v", sl.IntentionalWait)
	}

	replayed := h.ok(h.eng.SetIntentionalWait(ctx(), "pat", "set-1", sliceSubject("I1.1"), "Blocked on design", revisit))
	if !replayed.Duplicate || len(replayed.Events) != 1 {
		t.Fatalf("request-ID replay = %+v", replayed)
	}
	_, err := h.eng.SetIntentionalWait(ctx(), "pat", "set-1", sliceSubject("I1.1"), "Something else", revisit)
	wantCode(t, err, flow.CodeConflict)
	wantEventTypes(t, h.ok(h.eng.SetIntentionalWait(ctx(), "pat", "", sliceSubject("I1.1"), "Blocked on design", revisit)))
	wantEventTypes(t, h.ok(h.eng.SetIntentionalWait(ctx(), "pat", "", sliceSubject("I1.1"), "Blocked on design", revisit.Add(time.Hour))), flow.EvFlowWaitAnnotated)

	wantEventTypes(t, h.ok(h.eng.ClearIntentionalWait(ctx(), "pat", "clear-1", sliceSubject("I1.1"))), flow.EvFlowWaitCleared)
	if sl := h.slice("I1.1"); sl.IntentionalWait != nil {
		t.Fatalf("cleared annotation = %+v", sl.IntentionalWait)
	}
	if got := h.noRunnerFindings(); len(got) != 1 {
		t.Fatalf("clearing before the revisit date did not raise the finding again: %+v", got)
	}
	if again := h.ok(h.eng.ClearIntentionalWait(ctx(), "pat", "clear-1", sliceSubject("I1.1"))); !again.Duplicate {
		t.Fatalf("request-ID replay of clear = %+v", again)
	}
	wantEventTypes(t, h.ok(h.eng.ClearIntentionalWait(ctx(), "pat", "", sliceSubject("I1.1"))))
	wantEventTypes(t, h.ok(h.eng.ClearIntentionalWait(ctx(), "pat", "", itemSubject("I1"))))
}

func TestIntentionalWaitValidatesTheReasonAndRevisitDate(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	future := h.clock.Now().Add(time.Hour)
	for name, tc := range map[string]struct {
		reason  string
		revisit time.Time
	}{
		"blank reason":   {" ", future},
		"long reason":    {strings.Repeat("x", flow.MaxIntentionalWaitReasonBytes+1), future},
		"multi-line":     {"one\ntwo", future},
		"invalid UTF-8":  {"bad \xff", future},
		"run credential": {"token " + flow.RunTokenPrefix + "R1_" + strings.Repeat("a", 43), future},
		"no date":        {"Waiting", time.Time{}},
		"now":            {"Waiting", h.clock.Now()},
		"past":           {"Waiting", h.clock.Now().Add(-time.Minute)},
	} {
		t.Run(name, func(t *testing.T) {
			before := h.eng.LastSeq()
			_, err := h.eng.SetIntentionalWait(ctx(), "pat", "", sliceSubject("I1.1"), tc.reason, tc.revisit)
			wantCode(t, err, flow.CodeInvalid)
			if h.eng.LastSeq() != before {
				t.Fatal("a refused annotation wrote an event")
			}
		})
	}
	h.ok(h.eng.SetIntentionalWait(ctx(), "pat", "", sliceSubject("I1.1"), strings.Repeat("x", flow.MaxIntentionalWaitReasonBytes), future))

	_, err := h.eng.SetIntentionalWait(ctx(), "pat", "", sliceSubject("I9.9"), "Waiting", future)
	wantCode(t, err, flow.CodeNotFound)
	_, err = h.eng.SetIntentionalWait(ctx(), "pat", "", flow.Subject{Kind: "run", ID: "R1"}, "Waiting", future)
	wantCode(t, err, flow.CodeInvalid)
	h.ok(h.eng.DropSlice(ctx(), "pat", "", "I1.1", "not needed"))
	_, err = h.eng.SetIntentionalWait(ctx(), "pat", "", sliceSubject("I1.1"), "Waiting", future)
	wantCode(t, err, flow.CodeConflict)
}

func TestIntentionalWaitPermissions(t *testing.T) {
	for _, signIn := range []bool{false, true} {
		t.Run(map[bool]string{false: "headers", true: "sign-in"}[signIn], func(t *testing.T) {
			h := newHarness(t, nil)
			h.ok(h.eng.AddCollaborator(ctx(), "operator", "", "default", "pat"))
			h.ok(h.eng.AddCollaborator(ctx(), "operator", "", "default", "rev"))
			h.ok(h.eng.AddOwner(ctx(), "operator", "", "default", "lead"))
			h.backlog(1)
			h.approvedItem("I1", 1)
			claim := h.ok(h.eng.Claim(ctx(), "pat", "", "laptop", "", ""))
			h.cfg.SignIn = signIn
			h.eng = h.reload()
			revisit := h.clock.Now().Add(time.Hour)
			for _, actor := range []string{"pat", "rev", "lead", "operator"} {
				h.ok(h.eng.SetIntentionalWait(ctx(), actor, "", sliceSubject("I1.1"), "Waiting on "+actor, revisit))
				wantEventTypes(t, h.ok(h.eng.ClearIntentionalWait(ctx(), actor, "", sliceSubject("I1.1"))), flow.EvFlowWaitCleared)
			}
			h.ok(h.eng.SetIntentionalWait(ctx(), "lead", "", itemSubject("I1"), "Item waits", revisit))
			_, err := h.eng.SetIntentionalWait(ctx(), "rev", "", itemSubject("I1"), "Not the item's approver", revisit)
			wantCode(t, err, flow.CodeForbidden)
			h.ok(h.eng.SetIntentionalWait(ctx(), "pat", "", sliceSubject("I1.1"), "Owner sets it", revisit))

			before := h.eng.LastSeq()
			for _, actor := range []string{"stranger", ""} {
				_, err := h.eng.SetIntentionalWait(ctx(), actor, "", sliceSubject("I1.1"), "Not mine", revisit)
				wantCode(t, err, flow.CodeForbidden)
				_, err = h.eng.ClearIntentionalWait(ctx(), actor, "", sliceSubject("I1.1"))
				wantCode(t, err, flow.CodeForbidden)
			}
			grant, err := h.eng.RunGrant(claim.RunToken)
			if err != nil {
				t.Fatal(err)
			}
			run := flow.WithRunGrant(ctx(), grant)
			_, err = h.eng.SetIntentionalWait(run, "pat", "", sliceSubject("I1.1"), "From a run", revisit)
			wantCode(t, err, flow.CodeForbidden)
			_, err = h.eng.ClearIntentionalWait(run, "pat", "", sliceSubject("I1.1"))
			wantCode(t, err, flow.CodeForbidden)
			if h.eng.LastSeq() != before {
				t.Fatal("a refused caller wrote an event")
			}
		})
	}
}

func TestIntentionalWaitReplaysFromTheEventLog(t *testing.T) {
	h := noRunnerHarness(t, nil)
	h.backlog(2)
	h.approvedItem("I1", 1)
	h.approvedItem("I2", 1)
	revisit := h.clock.Now().Add(24 * time.Hour)
	h.ok(h.eng.SetIntentionalWait(ctx(), "pat", "", sliceSubject("I1.1"), "Waiting on the slice", revisit))
	h.ok(h.eng.SetIntentionalWait(ctx(), "pat", "", itemSubject("I2"), "Waiting on the item", revisit))
	h.ok(h.eng.SetIntentionalWait(ctx(), "pat", "", sliceSubject("I2.1"), "Replaced next", revisit))
	h.ok(h.eng.ClearIntentionalWait(ctx(), "pat", "", sliceSubject("I2.1")))
	before := h.slice("I1.1").IntentionalWait

	h.eng = h.reload()
	if after := h.slice("I1.1").IntentionalWait; after == nil || *after != *before {
		t.Fatalf("replayed slice annotation = %+v, want %+v", after, before)
	}
	var item *flow.IntentionalWait
	h.eng.View(func(s *flow.State) { item = s.Items["I2"].IntentionalWait })
	if item == nil || item.Reason != "Waiting on the item" || h.slice("I2.1").IntentionalWait != nil {
		t.Fatalf("replayed item = %+v slice = %+v", item, h.slice("I2.1").IntentionalWait)
	}
	if got := h.noRunnerFindings(); len(got) != 0 {
		t.Fatalf("replayed suppression = %+v", got)
	}
	h.clock.advance(24 * time.Hour)
	if got := h.noRunnerFindings(); len(got) != 2 {
		t.Fatalf("replayed findings after the revisit date = %+v", got)
	}
}
