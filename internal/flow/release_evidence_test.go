package flow_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
)

func (h *harness) evidenceBacklog(criteria ...string) {
	h.t.Helper()
	h.ok(h.eng.SyncBacklog(ctx(), "test", "", "", []flow.BacklogItem{{Ref: "ACME-1", Title: "item 1", Owner: "pat", PredictedTier: intp(2), Criteria: criteria}}))
}

func (h *harness) recordEvidence(item, criterion string) flow.Result {
	h.t.Helper()
	return h.ok(h.eng.RecordCriterionEvidence(ctx(), "pat", "", flow.CriterionEvidenceRequest{ItemID: item, Criterion: criterion, Evidence: "https://ci.example.com/run/1", Source: "ci"}))
}

func (h *harness) addItemCriteria(item string, added ...string) {
	h.t.Helper()
	it := h.item(item)
	revision := it.CriteriaRevision
	h.ok(h.eng.ReviseCriteria(ctx(), "pat", "", flow.ReviseCriteriaRequest{Target: flow.Subject{Kind: flow.SubjectItem, ID: item}, Revision: &revision, Criteria: append(it.Criteria, added...), Reason: "add release criteria"}))
}

func (h *harness) releaseEvidenceFlags(item string) (open, closed []flow.Flag) {
	h.t.Helper()
	h.eng.View(func(s *flow.State) {
		for _, f := range s.Flags {
			if f.Ask != flow.AskReleaseEvidence || f.Subject != (flow.Subject{Kind: flow.SubjectItem, ID: item}) {
				continue
			}
			if f.Closed {
				closed = append(closed, *f)
			} else {
				open = append(open, *f)
			}
		}
	})
	return open, closed
}

func (h *harness) openReleaseEvidenceAsk(item string) flow.Flag {
	h.t.Helper()
	open, _ := h.releaseEvidenceFlags(item)
	if len(open) != 1 {
		h.t.Fatalf("open release_evidence asks on %s = %+v, want exactly one", item, open)
	}
	return open[0]
}

// stalledOnEvidence leaves I1 releasing and holding its Release slot with slice I1.1 approved and unmerged, I1.2
// dropped, the original criterion evidenced and two criteria added while executing without evidence.
func stalledOnEvidence(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t, nil)
	h.evidenceBacklog("Works offline")
	h.approvedItemAt("I1", 2, 2)
	h.recordEvidence("I1", "Works offline")
	if id := h.claimAndApprove(); id != "I1.1" {
		t.Fatalf("approved %s, want I1.1", id)
	}
	h.addItemCriteria("I1", "Documented", "Rolled out")
	if open, closed := h.releaseEvidenceFlags("I1"); len(open)+len(closed) != 0 {
		t.Fatalf("release_evidence asks while executing = %+v %+v", open, closed)
	}
	h.ok(h.eng.DropSlice(ctx(), "pat", "", "I1.2", "not needed"))
	if it := h.item("I1"); it.Status != flow.ItemReleasing || !it.HoldsRelease || h.slice("I1.1").Status != flow.SliceApproved {
		t.Fatalf("I1 = %s holding release %t, I1.1 = %s", it.Status, it.HoldsRelease, h.slice("I1.1").Status)
	}
	return h
}

func TestReleaseEvidenceAskRaisedForEachMissingCriterion(t *testing.T) {
	h := stalledOnEvidence(t)
	ask := h.openReleaseEvidenceAsk("I1")
	if ask.Owner != "pat" || !ask.TimeoutAt.IsZero() {
		t.Fatalf("ask = %+v", ask)
	}
	for _, want := range []string{
		`metronome criteria evidence I1 --number 2 --evidence LINK --source test|ci|builder|reviewer ("Documented")`,
		`metronome criteria evidence I1 --number 3 --evidence LINK --source test|ci|builder|reviewer ("Rolled out")`,
		"I1.1",
	} {
		if !strings.Contains(ask.Question, want) {
			t.Fatalf("question %q does not contain %q", ask.Question, want)
		}
	}
	if strings.Contains(ask.Question, "--number 1") || strings.Contains(ask.Question, "Works offline") {
		t.Fatalf("question lists the evidenced criterion: %q", ask.Question)
	}
	h.ok(h.eng.Tick(ctx()))
	if again := h.openReleaseEvidenceAsk("I1"); again.ID != ask.ID {
		t.Fatalf("tick replaced the ask: %+v", again)
	}
	identicalReplay(h, "I1.1")
}

func TestReleaseEvidenceAskClosesOnTheLastEvidence(t *testing.T) {
	h := stalledOnEvidence(t)
	first := h.openReleaseEvidenceAsk("I1")
	h.recordEvidence("I1", "Documented")
	second := h.openReleaseEvidenceAsk("I1")
	if second.ID == first.ID || !strings.Contains(second.Question, "--number 3") || strings.Contains(second.Question, "--number 2") || strings.Contains(second.Question, "Documented") {
		t.Fatalf("ask after the first evidence = %+v", second)
	}
	if f := h.gateFlag(first.ID); !f.Closed || f.Answer != flow.ReleaseEvidenceChanged {
		t.Fatalf("first ask = %+v", f)
	}
	h.recordEvidence("I1", "Rolled out")
	if open, _ := h.releaseEvidenceFlags("I1"); len(open) != 0 {
		t.Fatalf("open asks after the last evidence = %+v", open)
	}
	if f := h.gateFlag(second.ID); !f.Closed || f.Outcome == "timed_out" || f.Answer != flow.ReleaseEvidenceRecorded {
		t.Fatalf("last ask = %+v", f)
	}
	h.ok(h.eng.Tick(ctx()))
	if open, closed := h.releaseEvidenceFlags("I1"); len(open) != 0 || len(closed) != 2 {
		t.Fatalf("asks after a tick = %+v %+v", open, closed)
	}
	identicalReplay(h, "I1.1")
}

func TestReleaseEvidenceAskNoneWhenAllEvidenceIsPresent(t *testing.T) {
	h := newHarness(t, nil)
	h.evidenceBacklog("Works offline")
	h.approvedItemAt("I1", 2, 2)
	h.recordEvidence("I1", "Works offline")
	h.claimAndApprove()
	h.ok(h.eng.DropSlice(ctx(), "pat", "", "I1.2", "not needed"))
	if it := h.item("I1"); it.Status != flow.ItemReleasing || !it.HoldsRelease {
		t.Fatalf("I1 = %s holding release %t", it.Status, it.HoldsRelease)
	}
	h.ok(h.eng.Tick(ctx()))
	if open, closed := h.releaseEvidenceFlags("I1"); len(open)+len(closed) != 0 {
		t.Fatalf("release_evidence asks = %+v %+v", open, closed)
	}
}

func TestReleaseEvidenceAskClosesWhenEverySliceHasMerged(t *testing.T) {
	h := stalledOnEvidence(t)
	ask := h.openReleaseEvidenceAsk("I1")
	h.ok(h.eng.PRMerged(ctx(), "github", "", "I1.1", "pat"))
	if open, _ := h.releaseEvidenceFlags("I1"); len(open) != 0 {
		t.Fatalf("open asks after every slice merged = %+v", open)
	}
	if f := h.gateFlag(ask.ID); !f.Closed || f.Answer != flow.ReleaseEvidenceSlicesFinished {
		t.Fatalf("ask = %+v", f)
	}
	h.ok(h.eng.Tick(ctx()))
	if open, closed := h.releaseEvidenceFlags("I1"); len(open) != 0 || len(closed) != 1 {
		t.Fatalf("asks after a tick = %+v %+v", open, closed)
	}
}

func TestReleaseEvidenceAskCannotBeAnswered(t *testing.T) {
	h := stalledOnEvidence(t)
	ask := h.openReleaseEvidenceAsk("I1")
	_, err := h.eng.ResolveFlag(ctx(), "pat", "", ask.ID, "done")
	wantCode(t, err, flow.CodeConflict)
	var refusal *flow.Error
	if !errors.As(err, &refusal) || refusal.Message != flow.ReleaseEvidenceAskRefusal {
		t.Fatalf("answer refusal = %v", err)
	}
	if again := h.openReleaseEvidenceAsk("I1"); again.ID != ask.ID {
		t.Fatalf("ask after a refused answer = %+v", again)
	}
}

func TestReleaseEvidenceAskPostsToSlack(t *testing.T) {
	h := stalledOnEvidence(t)
	ask := h.openReleaseEvidenceAsk("I1")
	posted := h.eng.SlackAsks()
	for _, view := range posted {
		if view.FlagID == ask.ID && view.Op == flow.SlackAskPost && view.Ask == flow.AskReleaseEvidence && view.Person == "pat" && view.Question == ask.Question {
			return
		}
	}
	t.Fatalf("slack asks = %+v, want a post of %s", posted, ask.ID)
}

func TestReleaseEvidenceReadinessShowsTheStall(t *testing.T) {
	h := stalledOnEvidence(t)
	c := readinessCase(t, h.readiness(), flow.ReadinessReleaseEvidenceMissing)
	want := "metronome criteria evidence I1 --number 2 --evidence LINK --source test|ci|builder|reviewer; metronome criteria evidence I1 --number 3 --evidence LINK --source test|ci|builder|reviewer"
	if c.Status != flow.ReadinessProblem || c.ItemID != "I1" || c.SliceID != "" || c.Recovery != want || c.Alert.Check != "" || c.Alert.Covered || c.Since.IsZero() {
		t.Fatalf("release_evidence_missing = %+v", c)
	}
	if c.Summary != "ACME-1 holds its Release slot, but I1.1 cannot merge until 2 of 3 acceptance criteria have evidence" {
		t.Fatalf("summary = %q", c.Summary)
	}
	if len(c.WhoCanAct) < 2 || c.WhoCanAct[0] != (flow.ReadinessActor{Role: flow.ReadinessItemOwner, Name: "pat"}) || c.WhoCanAct[len(c.WhoCanAct)-1] != (flow.ReadinessActor{Role: flow.ReadinessOperator}) {
		t.Fatalf("who can act = %+v", c.WhoCanAct)
	}
	h.recordEvidence("I1", "Documented")
	h.recordEvidence("I1", "Rolled out")
	if slicesHaveKind(h.readiness(), flow.ReadinessReleaseEvidenceMissing) {
		t.Fatalf("readiness after the evidence = %+v", h.readiness())
	}
}

func TestReleaseEvidenceAskGatesNoSliceReleaseOrFixForward(t *testing.T) {
	h := gatedHarness(t, 2, []flow.SliceSpec{
		{Title: "slice 1", Repo: "acme/app", Approvers: []string{"rev"}},
		{Title: "slice 2", Repo: "acme/app", Approvers: []string{"rev"}, Release: true},
	})
	h.approveNext("I1.1", 11)
	claim := h.claim("runner")
	if claim.SliceID != "I1.2" {
		t.Fatalf("claimed %s, want I1.2", claim.SliceID)
	}
	h.ok(h.eng.Submit(ctx(), "runner", "", claim.RunID, "metronome/I1.2"))
	h.ok(h.eng.PROpened(ctx(), "github", "", "I1.2", "acme/app", 12, "head-I1.2"))
	h.addItemCriteria("I1", "Documented")
	h.ok(h.eng.PRMerged(ctx(), "github", "", "I1.2", "pat"))
	if it := h.item("I1"); it.Status != flow.ItemReleasing || !it.HoldsRelease || !h.slice("I1.2").ReleasePending || h.slice("I1.1").Status != flow.SliceApproved {
		t.Fatalf("I1 = %+v, I1.2 = %+v", it, h.slice("I1.2"))
	}
	ask := h.openReleaseEvidenceAsk("I1")
	if !strings.Contains(ask.Question, "--number 1") {
		t.Fatalf("question = %q", ask.Question)
	}

	_, err := h.eng.FixForward(ctx(), "pat", "", "I1", "fix it")
	if err != nil && (strings.Contains(err.Error(), ask.ID) || strings.Contains(err.Error(), "waits on ask")) {
		t.Fatalf("fix-forward refused for the release evidence ask: %v", err)
	}

	release, _ := h.claimSliceRelease("")
	h.wantSliceReleaseRun(release, "I1.2")
	if again := h.openReleaseEvidenceAsk("I1"); again.ID != ask.ID {
		t.Fatalf("ask after the slice release claim = %+v", again)
	}
}
