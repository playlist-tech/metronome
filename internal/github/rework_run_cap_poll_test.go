package github_test

import (
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/github"
)

// The bounded rework loop at a required check that fails at every head, driven through the poller, the API handler
// and the engine. A branch-only submission ends a rework run with no commit and no reported head, so the recorded red
// head stays; a reported-head submission records the head the run pushed.

var (
	reportedRedHeadB = strings.Repeat("b", 40)
	reportedRedHeadC = strings.Repeat("c", 40)
	reportedRedHeadD = strings.Repeat("d", 40)
	reportedRedHeadE = strings.Repeat("e", 40)
)

// runCapFixture sets the workstream's rework run limit explicitly to the default cap and reaches a PR whose required
// build check fails.
func runCapFixture(t *testing.T) *checksPollFixture {
	t.Helper()
	two := 2
	if flow.DefaultMergeSettings().ReworkRunLimit() != two || flow.DefaultReworkRunCap != two {
		t.Fatalf("the fixture assumes a default rework run cap of 2, got %d", flow.DefaultMergeSettings().ReworkRunLimit())
	}
	fixture := newChecksPollFixture(t)
	res, err := fixture.engine.SetMergeSettings(t.Context(), "operator", "", "default", flow.PartialMergeSettings{ReworkRunCap: &two})
	must(t, res, err)
	fixture.checks("FAILURE", buildFailureAt)
	wantRecorded(t, pollMerge(t, fixture.poller), "pr-opened", "checks")
	if got := slice(t, fixture.engine); got.Status != flow.SliceStalled || !got.Rework || got.ChecksStreak == nil || got.ChecksStreak.Runs != 0 {
		t.Fatalf("want checks-failed rework with an empty streak: %s %+v", got.Status, got.ChecksStreak)
	}
	return fixture
}

func reworkStopKind(fixture *checksPollFixture) (kind string) {
	fixture.engine.View(func(s *flow.State) { kind = s.ReworkStop(s.Slices["I1.1"], fixture.now) })
	return kind
}

func streakRuns(t *testing.T, fixture *checksPollFixture) int {
	t.Helper()
	streak := slice(t, fixture.engine).ChecksStreak
	if streak == nil {
		t.Fatal("the checks streak was cleared")
	}
	return streak.Runs
}

func decideAsks(fixture *checksPollFixture) (asks []flow.Flag) {
	fixture.engine.View(func(s *flow.State) {
		for _, f := range s.Flags {
			if !f.Closed && f.Subject.ID == "I1.1" && f.Ask == flow.AskDecide {
				asks = append(asks, *f)
			}
		}
	})
	return asks
}

// wantOneDecideAsk asserts exactly one open owner decision on the slice and that its question names each of want.
func wantOneDecideAsk(t *testing.T, fixture *checksPollFixture, want ...string) flow.Flag {
	t.Helper()
	asks := decideAsks(fixture)
	if len(asks) != 1 {
		t.Fatalf("want exactly one open decide ask, got %+v", asks)
	}
	ask := asks[0]
	if ask.Subject.Kind != flow.SubjectSlice || ask.Owner != "pat" {
		t.Fatalf("want a slice ask to the item owner, got %+v", ask)
	}
	for _, name := range want {
		if !strings.Contains(ask.Question, name) {
			t.Fatalf("ask %q does not name %q", ask.Question, name)
		}
	}
	return ask
}

// wantClaimsRefused asserts three consecutive claims are refused and start no rework run.
func wantClaimsRefused(t *testing.T, fixture *checksPollFixture) {
	t.Helper()
	runs := streakRuns(t, fixture)
	for attempt := range 3 {
		if claim, ok := claimGuarded(t, fixture); ok {
			t.Fatalf("claim %d started a rework run past the bound: %+v", attempt+1, claim)
		}
	}
	if got := streakRuns(t, fixture); got != runs {
		t.Fatalf("refused claims counted rework runs: %d, want %d", got, runs)
	}
}

func tick(t *testing.T, fixture *checksPollFixture) {
	t.Helper()
	res, err := fixture.engine.Tick(t.Context())
	must(t, res, err)
}

// branchOnlyRun claims the slice's rework run and ends it as a branch-only submission: no commit, no reported head.
// The dispatcher ticks before the poller reads the still-red head.
func branchOnlyRun(t *testing.T, fixture *checksPollFixture) {
	t.Helper()
	claim, ok := claimGuarded(t, fixture)
	if !ok || claim.SliceID != "I1.1" {
		t.Fatalf("rework run was not claimable: %+v", claim)
	}
	fixture.now = fixture.now.Add(time.Minute)
	res, err := fixture.engine.ReleaseRun(t.Context(), "laptop", "", claim.RunID)
	must(t, res, err)
	tick(t, fixture)
	wantRecorded(t, pollMerge(t, fixture.poller), "rework-guard")
}

// reportedHeadRun claims the slice's rework run, which pushes head and reports it on submit; the required check
// still fails at that head.
func reportedHeadRun(t *testing.T, fixture *checksPollFixture, head string) {
	t.Helper()
	claim, ok := claimGuarded(t, fixture)
	if !ok || claim.SliceID != "I1.1" {
		t.Fatalf("rework run before %s was not claimable: %+v", head, claim)
	}
	fixture.now = fixture.now.Add(time.Minute)
	res, err := fixture.engine.SubmitHead(t.Context(), "laptop", "", claim.RunID, "metronome/I1.1", head, nil, flow.LiveReplies{})
	must(t, res, err)
	if got := slice(t, fixture.engine).SubmittedHead; got != head {
		t.Fatalf("submitted head = %q, want the reported %q", got, head)
	}
	fixture.head = head
	fixture.checks("FAILURE", fixture.now.Format(time.RFC3339))
	wantRecorded(t, pollMerge(t, fixture.poller), "pr-opened", "checks")
	if got := slice(t, fixture.engine).PR.HeadSHA; got != head {
		t.Fatalf("recorded head = %q, want the reported %q", got, head)
	}
}

// cappedBranchOnly ends two branch-only rework runs at the unchanged red head, the rework guard's one re-run and its
// release in between, so the second run reaches the cap.
func cappedBranchOnly(t *testing.T) *checksPollFixture {
	t.Helper()
	fixture := runCapFixture(t)
	branchOnlyRun(t, fixture)
	if runs, stop := streakRuns(t, fixture), reworkStopKind(fixture); runs != 1 || stop != "" || fixture.merges.reruns != 1 {
		t.Fatalf("one no-commit run must not reach the cap: runs %d, stop %q, reruns %d", runs, stop, fixture.merges.reruns)
	}
	fixture.now = fixture.now.Add(github.AttemptGrace)
	wantRecorded(t, pollMerge(t, fixture.poller), "rework-guard")
	if current := slice(t, fixture.engine); current.ReworkGuardHeld() || len(decideAsks(fixture)) != 0 {
		t.Fatalf("the guard must release the slice below the cap: %+v", current.ReworkGuard)
	}
	branchOnlyRun(t, fixture)
	current := slice(t, fixture.engine)
	if current.PR.HeadSHA != "aaa" || current.SubmittedHead != "" {
		t.Fatalf("branch-only runs must leave the recorded red head: head %q, submitted %q", current.PR.HeadSHA, current.SubmittedHead)
	}
	if runs, stop := streakRuns(t, fixture), reworkStopKind(fixture); runs != 2 || stop != flow.ReworkStopRunCap {
		t.Fatalf("two no-commit runs at the red head must stop rework at the cap: runs %d, stop %q", runs, stop)
	}
	return fixture
}

func TestPollReworkRunCapHoldsBranchOnlyNoCommitRuns(t *testing.T) {
	fixture := cappedBranchOnly(t)
	wantClaimsRefused(t, fixture)
	tick(t, fixture)
	wantRecorded(t, pollMerge(t, fixture.poller))
	tick(t, fixture)
	// The rework guard's ask already holds the slice, so the run cap raises no second ask beside it.
	wantOneDecideAsk(t, fixture, "acme/app#7", "aaa", "build", "without a new commit")
	wantClaimsRefused(t, fixture)
	if stop := reworkStopKind(fixture); stop != flow.ReworkStopRunCap || fixture.merges.reruns != 1 {
		t.Fatalf("the cap must keep holding with no further re-run: stop %q, reruns %d", stop, fixture.merges.reruns)
	}
}

func TestPollReworkRunCapHoldsReportedHeadRuns(t *testing.T) {
	fixture := runCapFixture(t)
	reportedHeadRun(t, fixture, reportedRedHeadB)
	if runs, stop := streakRuns(t, fixture), reworkStopKind(fixture); runs != 1 || stop != "" {
		t.Fatalf("one reported-head run must not reach the cap: runs %d, stop %q", runs, stop)
	}
	reportedHeadRun(t, fixture, reportedRedHeadC)
	current := slice(t, fixture.engine)
	if current.ChecksStreak.HeadSHA != reportedRedHeadC || current.ChecksStreak.Runs != 2 || reworkStopKind(fixture) != flow.ReworkStopRunCap {
		t.Fatalf("the cap must act on the reported head: %+v, stop %q", current.ChecksStreak, reworkStopKind(fixture))
	}
	if current.ReworkGuard != nil || fixture.merges.reruns != 0 {
		t.Fatalf("a reported head is the run's result, so the no-commit guard must not act: %+v", current.ReworkGuard)
	}
	wantClaimsRefused(t, fixture)
	tick(t, fixture)
	tick(t, fixture)
	ask := wantOneDecideAsk(t, fixture, "2 rework runs", "acme/app#7", reportedRedHeadC[:7], "build", "build=FAILURE")
	if got := slice(t, fixture.engine).ChecksStreak.AskID; got != ask.ID {
		t.Fatalf("the run-cap ask must hold the streak: %q, want %q", got, ask.ID)
	}
	wantRecorded(t, pollMerge(t, fixture.poller))
	wantClaimsRefused(t, fixture)
}

// Answering the branch-only hold reopens the slice for one run; when that run also ends with no commit at the same red
// head the slice is held and the owner is asked again, rather than rework resuming on its own.
func TestPollReworkRunCapAnswerReopensOneBranchOnlyRun(t *testing.T) {
	fixture := cappedBranchOnly(t)
	tick(t, fixture)
	first := wantOneDecideAsk(t, fixture)
	fixture.now = fixture.now.Add(time.Minute)
	res, err := fixture.engine.ResolveFlag(t.Context(), "pat", "", first.ID, "try once more")
	must(t, res, err)
	if runs, stop := streakRuns(t, fixture), reworkStopKind(fixture); runs != 0 || stop != "" || len(decideAsks(fixture)) != 0 {
		t.Fatalf("the owner's answer must reset the count and clear the stop: runs %d, stop %q", runs, stop)
	}
	branchOnlyRun(t, fixture)
	if runs := streakRuns(t, fixture); runs != 1 {
		t.Fatalf("the reopened run must be counted: %d", runs)
	}
	wantClaimsRefused(t, fixture)
	tick(t, fixture)
	again := wantOneDecideAsk(t, fixture, "acme/app#7", "aaa", "build", "without a new commit")
	if again.ID == first.ID || fixture.merges.reruns != 1 {
		t.Fatalf("want a fresh ask and no second re-run at the same head: %q after %q, reruns %d", again.ID, first.ID, fixture.merges.reruns)
	}
	wantRecorded(t, pollMerge(t, fixture.poller))
	wantClaimsRefused(t, fixture)
}

// Answering the run-cap ask on the reported-head path resets the count: rework resumes until the cap is reached again,
// then the slice is held and the owner is asked again.
func TestPollReworkRunCapAnswerResumesReportedHeadRunsUntilCapAgain(t *testing.T) {
	fixture := runCapFixture(t)
	reportedHeadRun(t, fixture, reportedRedHeadB)
	reportedHeadRun(t, fixture, reportedRedHeadC)
	tick(t, fixture)
	first := wantOneDecideAsk(t, fixture, "2 rework runs")
	fixture.now = fixture.now.Add(time.Minute)
	res, err := fixture.engine.ResolveFlag(t.Context(), "pat", "", first.ID, "try once more")
	must(t, res, err)
	if runs, stop := streakRuns(t, fixture), reworkStopKind(fixture); runs != 0 || stop != "" || len(decideAsks(fixture)) != 0 {
		t.Fatalf("the owner's answer must reset the count and clear the stop: runs %d, stop %q", runs, stop)
	}
	reportedHeadRun(t, fixture, reportedRedHeadD)
	reportedHeadRun(t, fixture, reportedRedHeadE)
	if runs, stop := streakRuns(t, fixture), reworkStopKind(fixture); runs != 2 || stop != flow.ReworkStopRunCap {
		t.Fatalf("two more runs after the answer must reach the cap again: runs %d, stop %q", runs, stop)
	}
	wantClaimsRefused(t, fixture)
	tick(t, fixture)
	again := wantOneDecideAsk(t, fixture, "2 rework runs", reportedRedHeadE[:7], "build=FAILURE")
	if again.ID == first.ID {
		t.Fatal("the cap reached again must raise a fresh ask")
	}
}
