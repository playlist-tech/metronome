package flow_test

import (
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

var buildFailing = &flow.FailingChecks{Checks: []string{"build"}, Signature: "build=FAILURE"}

func failChecks(h *harness, id, head string, failing *flow.FailingChecks) {
	h.t.Helper()
	h.ok(h.eng.ChecksCompletedObserved(ctx(), "github", "", id, head, false, false, "", failing))
}

// pushedRework claims the slice's rework run, which pushes head and ends; the new head's checks then fail as reported.
func pushedRework(h *harness, id, head string, failing *flow.FailingChecks) {
	h.t.Helper()
	run := h.claim("fixer")
	if run.SliceID != id {
		h.t.Fatalf("claimed %s, want %s", run.SliceID, id)
	}
	h.clock.advance(time.Minute)
	h.ok(h.eng.Submit(ctx(), "fixer", "", run.RunID, "metronome/"+id))
	h.newHead(id, head)
	failChecks(h, id, head, failing)
}

func claimRefused(h *harness) bool {
	h.t.Helper()
	r, err := h.eng.Claim(ctx(), "fixer", "", "fixer", "", "")
	if err != nil {
		return flow.CodeOf(err) == flow.CodeNoWork || flow.CodeOf(err) == flow.CodeConflict
	}
	_, ok := flow.ClaimFrom(r)
	return !ok
}

func TestReworkRunCapStopsPushedRunsWithUnchangedFailures(t *testing.T) {
	h, id, head := inReview(t)
	failChecks(h, id, head, buildFailing)
	pushedRework(h, id, "sha-2", buildFailing)
	if sl := h.slice(id); sl.ChecksStreak == nil || sl.ChecksStreak.Runs != 1 || reworkStop(h, id) != "" {
		t.Fatalf("one run must not stop rework: %+v", sl.ChecksStreak)
	}
	pushedRework(h, id, "sha-3", buildFailing)
	if stop := reworkStop(h, id); stop != flow.ReworkStopRunCap {
		t.Fatalf("two runs with the same failing set must stop rework, got %q", stop)
	}
	if !claimRefused(h) {
		t.Fatal("a third rework run started")
	}
	h.ok(h.eng.Tick(ctx()))
	h.ok(h.eng.Tick(ctx()))
	asks := openDecideAsks(h, id)
	if len(asks) != 1 || asks[0].Owner != "pat" {
		t.Fatalf("want exactly one ask to the owner, got %+v", asks)
	}
	for _, want := range []string{"2 rework runs", "acme/app#10", "sha-3", "build", "build=FAILURE"} {
		if !strings.Contains(asks[0].Question, want) {
			t.Fatalf("ask %q does not name %q", asks[0].Question, want)
		}
	}

	failChecks(h, id, "sha-3", &flow.FailingChecks{Checks: []string{"build", "lint"}, Signature: "build=FAILURE, lint=FAILURE"})
	if asks := openDecideAsks(h, id); len(asks) != 0 || reworkStop(h, id) != "" {
		t.Fatalf("a changed failing set must clear the ask and allow rework: %+v", asks)
	}
	if h.claim("fixer").SliceID != id {
		t.Fatal("rework did not resume after the failing set changed")
	}
}

func TestReworkRunCapCountsNoCommitRuns(t *testing.T) {
	h, id, head := inReview(t)
	failChecks(h, id, head, buildFailing)
	for range 2 {
		run := h.claim("fixer")
		h.clock.advance(time.Minute)
		h.ok(h.eng.ReleaseRun(ctx(), "fixer", "", run.RunID))
		h.ok(h.eng.ReworkGuard(ctx(), "github", "", flow.ReworkGuardRequest{SliceID: id, HeadSHA: head, Kind: flow.ReworkGuardRelease, Detail: "re-run reported no new result within 15m"}))
	}
	if stop := reworkStop(h, id); stop != flow.ReworkStopRunCap || !claimRefused(h) {
		t.Fatalf("two no-commit runs at an unchanged red head must stop rework, got %q", stop)
	}
	h.ok(h.eng.Tick(ctx()))
	asks := openDecideAsks(h, id)
	if len(asks) != 1 {
		t.Fatalf("want one ask, got %+v", asks)
	}
	h.ok(h.eng.ResolveFlag(ctx(), "pat", "", asks[0].ID, "try once more"))
	if sl := h.slice(id); sl.ChecksStreak.Runs != 0 || reworkStop(h, id) != "" {
		t.Fatalf("the owner's answer must clear the stop: %+v", sl.ChecksStreak)
	}
	if h.claim("fixer").SliceID != id {
		t.Fatal("rework did not resume after the owner answered")
	}
}

func TestReworkRunCapIsConfigurable(t *testing.T) {
	h, id, head := inReview(t)
	runs := 3
	h.ok(h.eng.SetMergeSettings(ctx(), "operator", "", "default", flow.PartialMergeSettings{ReworkRunCap: &runs}))
	failChecks(h, id, head, buildFailing)
	pushedRework(h, id, "sha-2", buildFailing)
	pushedRework(h, id, "sha-3", buildFailing)
	if reworkStop(h, id) != "" {
		t.Fatal("a cap of 3 stopped after 2 runs")
	}
	pushedRework(h, id, "sha-4", buildFailing)
	if reworkStop(h, id) != flow.ReworkStopRunCap {
		t.Fatal("a cap of 3 did not stop after 3 runs")
	}
}

func TestReworkRunCapClearsWhenChecksTurnGreen(t *testing.T) {
	h, id, head := inReview(t)
	failChecks(h, id, head, buildFailing)
	pushedRework(h, id, "sha-2", buildFailing)
	pushedRework(h, id, "sha-3", buildFailing)
	h.ok(h.eng.Tick(ctx()))
	if len(openDecideAsks(h, id)) != 1 {
		t.Fatal("no ask at the cap")
	}
	h.ok(h.eng.ChecksCompleted(ctx(), "github", "", id, "sha-3", true))
	if asks := openDecideAsks(h, id); len(asks) != 0 || h.slice(id).ChecksStreak != nil {
		t.Fatalf("green checks must clear the ask and the count: %+v %+v", asks, h.slice(id).ChecksStreak)
	}
}

func TestReworkStopFailsClosedOnUnreadSignature(t *testing.T) {
	h, id, head := inReview(t)
	failChecks(h, id, head, buildFailing)
	pushedRework(h, id, "sha-2", &flow.FailingChecks{})
	if stop := reworkStop(h, id); stop != flow.ReworkStopUnread || !claimRefused(h) {
		t.Fatalf("an unread failure signature after a rework run must stop rework, got %q", stop)
	}
	h.ok(h.eng.Tick(ctx()))
	if asks := openDecideAsks(h, id); len(asks) != 1 || !strings.Contains(asks[0].Question, "failure signature") {
		t.Fatalf("want one ask naming the unread signature, got %+v", asks)
	}
}

func TestReworkStopFailsClosedOnUnreadRunCount(t *testing.T) {
	h, id, head := inReview(t)
	// A failure recorded without a provider report leaves the run it queues uncounted.
	h.ok(h.eng.ChecksCompleted(ctx(), "github", "", id, head, false))
	pushedRework(h, id, "sha-2", buildFailing)
	sl := h.slice(id)
	if sl.ChecksStreak == nil || sl.ChecksStreak.Unread != "run count" {
		t.Fatalf("want an unread run count, got %+v", sl.ChecksStreak)
	}
	if stop := reworkStop(h, id); stop != flow.ReworkStopUnread || !claimRefused(h) {
		t.Fatalf("an unread run count must stop rework, got %q", stop)
	}
	h.ok(h.eng.Tick(ctx()))
	h.ok(h.eng.Tick(ctx()))
	asks := openDecideAsks(h, id)
	if len(asks) != 1 || !strings.Contains(asks[0].Question, "run count") {
		t.Fatalf("want one ask naming the unread run count, got %+v", asks)
	}
	h.ok(h.eng.ResolveFlag(ctx(), "pat", "", asks[0].ID, "go ahead"))
	if reworkStop(h, id) != "" {
		t.Fatal("the owner's answer did not clear the stop")
	}
}

func TestReworkBudgetCapsRunsPerWindow(t *testing.T) {
	h, id, head := inReview(t)
	budget, window := 2, "1h"
	h.ok(h.eng.SetMergeSettings(ctx(), "operator", "", "default", flow.PartialMergeSettings{ReworkBudget: &budget, ReworkBudgetWindow: &window}))
	failChecks(h, id, head, buildFailing)
	for i := 2; i <= 3; i++ {
		// A different failure each time keeps the run cap out of the way.
		pushedRework(h, id, fmt.Sprintf("sha-%d", i), &flow.FailingChecks{Checks: []string{"build"}, Signature: fmt.Sprintf("build=FAILURE#%d", i)})
	}
	if stop := reworkStop(h, id); stop != flow.ReworkStopBudget || !claimRefused(h) {
		t.Fatalf("two rework runs within the window must stop rework at a budget of 2, got %q", stop)
	}
	h.ok(h.eng.Tick(ctx()))
	h.ok(h.eng.Tick(ctx()))
	asks := openDecideAsks(h, id)
	if len(asks) != 1 || !strings.Contains(asks[0].Question, "rework budget") {
		t.Fatalf("want one budget ask, got %+v", asks)
	}
	h.clock.advance(2 * time.Hour)
	h.ok(h.eng.Tick(ctx()))
	if len(openDecideAsks(h, id)) != 1 || !claimRefused(h) {
		t.Fatal("the budget ask must hold until the owner answers")
	}
	h.ok(h.eng.ResolveFlag(ctx(), "pat", "", asks[0].ID, "two more"))
	if reworkStop(h, id) != "" {
		t.Fatal("the owner's answer did not reopen the budget")
	}
	pushedRework(h, id, "sha-4", &flow.FailingChecks{Checks: []string{"build"}, Signature: "build=FAILURE#4"})
	pushedRework(h, id, "sha-5", &flow.FailingChecks{Checks: []string{"build"}, Signature: "build=FAILURE#5"})
	h.ok(h.eng.Tick(ctx()))
	if stop, again := reworkStop(h, id), openDecideAsks(h, id); stop != flow.ReworkStopBudget || len(again) != 1 || again[0].ID == asks[0].ID {
		t.Fatalf("a spent budget after the answer must raise one new ask: %q %+v", stop, again)
	}
}

func TestReworkStopSettings(t *testing.T) {
	defaults := flow.DefaultMergeSettings()
	if defaults.ReworkRunLimit() != 2 {
		t.Fatal(defaults.ReworkRunLimit())
	}
	if budget, window := defaults.ReworkBudgetLimit(); budget != 0 || window != 24*time.Hour {
		t.Fatal(budget, window)
	}
	two, five, zero, day, hour := 2, 5, 0, "24h", "1h"
	got, err := (flow.PartialMergeSettings{ReworkRunCap: &two, ReworkBudget: &zero, ReworkBudgetWindow: &day}).Merge(defaults)
	if err != nil || got.ReworkRunCap != 0 || got.ReworkBudgetWindow != "" {
		t.Fatal("defaults must be stored empty", got, err)
	}
	got, err = (flow.PartialMergeSettings{ReworkRunCap: &five, ReworkBudget: &five, ReworkBudgetWindow: &hour}).Merge(defaults)
	if budget, window := got.ReworkBudgetLimit(); err != nil || got.ReworkRunLimit() != 5 || budget != 5 || window != time.Hour {
		t.Fatal(got, err)
	}
	for _, partial := range []flow.PartialMergeSettings{
		{ReworkRunCap: new(0)}, {ReworkRunCap: new(-1)}, {ReworkRunCap: new(101)}, {ReworkBudget: new(-1)}, {ReworkBudgetWindow: new("30s")}, {ReworkBudgetWindow: new("1.5s")}, {ReworkBudgetWindow: new("721h")},
	} {
		_, err := partial.Merge(defaults)
		wantCode(t, err, flow.CodeInvalid)
	}
	encoded, err := json.Marshal(defaults)
	if err != nil || strings.Contains(string(encoded), "rework_") {
		t.Fatal("the defaults must be omitted so existing merge-setting events replay unchanged", string(encoded), err)
	}
}

// Canonical defaults carry the effective rework defaults, so a second canonical pass (engine construction) accepts them.
func TestReworkStopDefaultsCanonicalizeIdempotently(t *testing.T) {
	runs, budget, window := 2, 0, "24h"
	defaults, err := (flow.WorkstreamDefaults{Merge: flow.PartialMergeSettings{ReworkRunCap: &runs, ReworkBudget: &budget, ReworkBudgetWindow: &window}}).Canonical()
	if err != nil {
		t.Fatal(err)
	}
	if *defaults.Merge.ReworkRunCap != 2 || *defaults.Merge.ReworkBudgetWindow != "24h0m0s" {
		t.Fatal("canonical defaults must name the effective values", *defaults.Merge.ReworkRunCap, *defaults.Merge.ReworkBudgetWindow)
	}
	again, err := defaults.Canonical()
	if err != nil || !reflect.DeepEqual(again, defaults) {
		t.Fatal("canonical defaults must canonicalize to themselves", again, err)
	}
	cfg := flow.DefaultConfig()
	cfg.WorkstreamDefaults = defaults
	if _, err := flow.NewEngine(t.Context(), cfg, store.NewMemory(), nil); err != nil {
		t.Fatal("an engine must start from the documented default rework settings", err)
	}
}

func TestReworkStreakStartsFreshAfterGreenFollowsCountedRun(t *testing.T) {
	h, id, head := inReview(t)
	failChecks(h, id, head, buildFailing)
	pushedRework(h, id, "sha-2", buildFailing)
	h.ok(h.eng.ChecksCompleted(ctx(), "github", "", id, "sha-2", true))
	failChecks(h, id, "sha-2", buildFailing)
	sl := h.slice(id)
	if sl.ChecksStreak == nil || sl.ChecksStreak.Runs != 0 || sl.ChecksStreak.Unread != "" {
		t.Fatalf("a failure after green must start a fresh, read streak: %+v", sl.ChecksStreak)
	}
	if stop := reworkStop(h, id); stop != "" {
		t.Fatalf("a fresh failure after green must not stop rework, got %q", stop)
	}
	if h.claim("fixer").SliceID != id {
		t.Fatal("rework for the fresh failure was refused")
	}
}

func TestReworkRunCapAskClearsWhenApprovalIsRestored(t *testing.T) {
	h, id, head := inReview(t)
	runs := 1
	h.ok(h.eng.SetMergeSettings(ctx(), "operator", "", "default", flow.PartialMergeSettings{ReworkRunCap: &runs}))
	h.ok(h.eng.PRApproved(ctx(), "github", "", id, head, "rev"))
	failChecks(h, id, head, buildFailing)
	h.ok(h.eng.PRRework(ctx(), "github", "", id, head, flow.ResumeChecksFailedAfterApproval, "red", flow.ReworkOutcome{}, buildFailing))
	run := h.claim("fixer")
	h.clock.advance(time.Minute)
	h.ok(h.eng.ReleaseRun(ctx(), "fixer", "", run.RunID))
	h.ok(h.eng.ReworkGuard(ctx(), "github", "", flow.ReworkGuardRequest{SliceID: id, HeadSHA: head, Kind: flow.ReworkGuardRelease, Detail: "no new result"}))
	h.ok(h.eng.Tick(ctx()))
	if asks := openDecideAsks(h, id); len(asks) != 1 {
		t.Fatalf("want the run-cap ask, got %+v", asks)
	}
	h.ok(h.eng.ReworkFixed(ctx(), "github", "", id, "acme/app", 10, head, ""))
	if sl, asks := h.slice(id), openDecideAsks(h, id); sl.Status != flow.SliceApproved || len(asks) != 0 {
		t.Fatalf("green checks on the restored approval must close the run-cap ask: %s %+v", sl.Status, asks)
	}
	lint := &flow.FailingChecks{Checks: []string{"lint"}, Signature: "lint=FAILURE"}
	failChecks(h, id, head, lint)
	h.ok(h.eng.PRRework(ctx(), "github", "", id, head, flow.ResumeChecksFailedAfterApproval, "red", flow.ReworkOutcome{}, lint))
	if sl := h.slice(id); len(openDecideAsks(h, id)) != 0 || sl.ChecksStreak == nil || sl.ChecksStreak.Runs != 0 || reworkStop(h, id) != "" {
		t.Fatalf("a new failing set after approval starts a fresh streak with no ask: %+v %+v", sl.ChecksStreak, openDecideAsks(h, id))
	}
	if h.claim("fixer").SliceID != id {
		t.Fatal("rework for the new failing set must be claimable")
	}
}

func TestReworkRunCapDoesNotCountHandoffReclaim(t *testing.T) {
	h, id, head := inReview(t)
	failChecks(h, id, head, buildFailing)
	h.ok(h.eng.Claim(ctx(), "pat", "", "laptop", "", id))
	h.clock.advance(time.Minute)
	h.ok(h.eng.HandOff(ctx(), "pat", "", "laptop", "cloud", "", "", true))
	if c, ok := flow.ClaimFrom(h.ok(h.eng.Claim(ctx(), "pat", "", "cloud", "", ""))); !ok || c.SliceID != id {
		t.Fatal("the handoff target could not claim the released rework")
	}
	if sl := h.slice(id); sl.ChecksStreak == nil || sl.ChecksStreak.Runs != 1 || len(sl.ReworkStarts) != 1 {
		t.Fatalf("a re-claim after a handoff continues the run rather than starting one: %+v starts=%d", sl.ChecksStreak, len(sl.ReworkStarts))
	}
	h.clock.advance(time.Minute)
	h.ok(h.eng.ReleaseRun(ctx(), "pat", "", h.slice(id).RunID))
	h.ok(h.eng.ReworkGuard(ctx(), "github", "", flow.ReworkGuardRequest{SliceID: id, HeadSHA: head, Kind: flow.ReworkGuardRelease, Detail: "no new result"}))
	if stop := reworkStop(h, id); stop != "" {
		t.Fatalf("one finished run must not reach the default cap of 2, got %q", stop)
	}
	if c, ok := flow.ClaimFrom(h.ok(h.eng.Claim(ctx(), "pat", "", "cloud", "", ""))); !ok || c.SliceID != id {
		t.Fatal("the second rework run must be claimable")
	}
	if sl := h.slice(id); sl.ChecksStreak.Runs != 2 || reworkStop(h, id) != "" {
		t.Fatalf("the next run counts: %+v", sl.ChecksStreak)
	}
}

func TestReworkRunCapLetsHandoffTargetContinueRunAtCap(t *testing.T) {
	h, id, head := inReview(t)
	failChecks(h, id, head, buildFailing)
	pushedRework(h, id, "sha-2", buildFailing)
	h.ok(h.eng.Claim(ctx(), "pat", "", "laptop", "", id))
	if sl := h.slice(id); sl.ChecksStreak == nil || sl.ChecksStreak.Runs != 2 {
		t.Fatalf("the fixture needs the handed-off run to be the one that reaches the cap: %+v", sl.ChecksStreak)
	}
	h.clock.advance(time.Minute)
	h.ok(h.eng.HandOff(ctx(), "pat", "", "laptop", "cloud", "", "", true))
	if stop := reworkStop(h, id); stop != "" {
		t.Fatalf("continuing a handed-off run starts no new run, got stop %q", stop)
	}
	h.ok(h.eng.Tick(ctx()))
	if asks := openDecideAsks(h, id); len(asks) != 0 {
		t.Fatalf("no stop ask may be raised for a run still in flight after a handoff: %+v", asks)
	}
	if c, ok := flow.ClaimFrom(h.ok(h.eng.Claim(ctx(), "pat", "", "cloud", "", ""))); !ok || c.SliceID != id {
		t.Fatal("the handoff target could not continue the run at the cap")
	}
	if sl := h.slice(id); sl.ChecksStreak.Runs != 2 {
		t.Fatalf("the continuation must not be counted again: %+v", sl.ChecksStreak)
	}
	h.clock.advance(time.Minute)
	h.ok(h.eng.Submit(ctx(), "cloud", "", h.slice(id).RunID, "metronome/"+id))
	h.newHead(id, "sha-3")
	failChecks(h, id, "sha-3", buildFailing)
	if stop := reworkStop(h, id); stop != flow.ReworkStopRunCap {
		t.Fatalf("once the continued run ends the cap applies, got %q", stop)
	}
}

func TestReworkRunCapKeepsRunsCountedWhileSignatureWasUnread(t *testing.T) {
	h, id, head := inReview(t)
	failChecks(h, id, head, &flow.FailingChecks{})
	pushedRework(h, id, "sha-2", buildFailing)
	if sl := h.slice(id); sl.ChecksStreak == nil || sl.ChecksStreak.Runs != 1 || sl.ChecksStreak.Unread != "" || sl.ChecksStreak.Signature != "build=FAILURE" {
		t.Fatalf("the first readable signature must keep the run counted while it was unread: %+v", sl.ChecksStreak)
	}
	pushedRework(h, id, "sha-3", buildFailing)
	if stop := reworkStop(h, id); stop != flow.ReworkStopRunCap || !claimRefused(h) {
		t.Fatalf("two runs with the same failure must stop rework, got %q", stop)
	}
}

func TestReworkUnreadStopAskStaysOpenWhenSignatureBecomesReadable(t *testing.T) {
	h, id, head := inReview(t)
	failChecks(h, id, head, &flow.FailingChecks{})
	pushedRework(h, id, "sha-2", &flow.FailingChecks{})
	h.ok(h.eng.Tick(ctx()))
	asks := openDecideAsks(h, id)
	if len(asks) != 1 || !strings.Contains(asks[0].Question, "failure signature") {
		t.Fatalf("want the unread-signature ask, got %+v", asks)
	}
	failChecks(h, id, "sha-2", buildFailing)
	if sl, again := h.slice(id), openDecideAsks(h, id); sl.ChecksStreak.Runs != 1 || len(again) != 1 || again[0].ID != asks[0].ID || !claimRefused(h) {
		t.Fatalf("a readable signature must not close the unanswered ask or forget the run: %+v %+v", sl.ChecksStreak, again)
	}
}

func TestReworkStreakResetsWhenUnreadFailingSetChanges(t *testing.T) {
	h, id, head := inReview(t)
	failChecks(h, id, head, &flow.FailingChecks{Checks: []string{"lint"}})
	pushedRework(h, id, "sha-2", buildFailing)
	if sl := h.slice(id); sl.ChecksStreak == nil || sl.ChecksStreak.Runs != 0 || reworkStop(h, id) != "" {
		t.Fatalf("a different failing set starts a fresh streak: %+v", sl.ChecksStreak)
	}
}
