package github_test

import (
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/github"
)

// guardedFixture reaches a red head whose rework run was claimed and released without a new commit.
func guardedFixture(t *testing.T) *checksPollFixture {
	t.Helper()
	return guardedFixtureDraft(t, false)
}

func guardedFixtureDraft(t *testing.T, draft bool) *checksPollFixture {
	t.Helper()
	fixture := newChecksPollFixture(t)
	fixture.draft = draft
	fixture.checks("FAILURE", buildFailureAt)
	wantRecorded(t, pollMerge(t, fixture.poller), "pr-opened", "checks")
	if got := slice(t, fixture.engine); got.Status != flow.SliceStalled || !got.Rework {
		t.Fatal(got)
	}
	res, err := fixture.engine.Claim(t.Context(), "laptop", "", "laptop", "", "I1.1")
	must(t, res, err)
	claim, _ := flow.ClaimFrom(res)
	fixture.now = fixture.now.Add(time.Minute)
	res, err = fixture.engine.ReleaseRun(t.Context(), "laptop", "", claim.RunID)
	must(t, res, err)
	return fixture
}

func openAsks(fixture *checksPollFixture) (n int) {
	fixture.engine.View(func(s *flow.State) {
		for _, f := range s.Flags {
			if !f.Closed && f.Subject.ID == "I1.1" && f.Ask == flow.AskDecide {
				n++
			}
		}
	})
	return n
}

func TestPollReworkGuardRerunsOnceThenQueuesRework(t *testing.T) {
	fixture := guardedFixture(t)
	wantRecorded(t, pollMerge(t, fixture.poller), "rework-guard")
	current := slice(t, fixture.engine)
	if fixture.merges.reruns != 1 || !current.ReworkGuardHeld() || fixture.merges.scopes[0].Runs[0] != 47120291675 {
		t.Fatal(current, fixture.merges)
	}
	// Nothing new at the same head: no second rerun, no ask, slice stays held.
	wantRecorded(t, pollMerge(t, fixture.poller))
	current = slice(t, fixture.engine)
	if fixture.merges.reruns != 1 || openAsks(fixture) != 0 || !current.ReworkGuardHeld() {
		t.Fatal(fixture.merges)
	}
	// No new result within the grace period releases the hold so rework queues as before.
	fixture.now = fixture.now.Add(github.AttemptGrace)
	wantRecorded(t, pollMerge(t, fixture.poller), "rework-guard")
	current = slice(t, fixture.engine)
	if current.ReworkGuardHeld() || fixture.merges.reruns != 1 || openAsks(fixture) != 0 {
		t.Fatal(current, fixture.merges)
	}
}

func TestPollReworkGuardAsksOnceWhenNoRerunIsPossible(t *testing.T) {
	fixture := guardedFixture(t)
	fixture.rollup += `,{"__typename":"StatusContext","context":"policy","state":"FAILURE"}`
	fixture.nodes += `,{"__typename":"StatusContext","context":"policy","state":"FAILURE","isRequired":true}`
	wantRecorded(t, pollMerge(t, fixture.poller), "rework-guard")
	if fixture.merges.reruns != 0 || openAsks(fixture) != 1 {
		t.Fatal(fixture.merges, openAsks(fixture))
	}
	wantRecorded(t, pollMerge(t, fixture.poller))
	if fixture.merges.reruns != 0 || openAsks(fixture) != 1 {
		t.Fatal(fixture.merges, openAsks(fixture))
	}
}

func TestPollReworkGuardFailsClosedWhenRequiredSetUnreadable(t *testing.T) {
	fixture := guardedFixture(t)
	fixture.unavailable = true
	res := pollMerge(t, fixture.poller)
	wantRecorded(t, res)
	if fixture.merges.reruns != 0 || openAsks(fixture) != 0 || len(res.RequiredChecksUnavailable) != 1 ||
		!strings.Contains(strings.Join(res.Notes, "\n"), "no re-run, no ask") {
		t.Fatal(res, fixture.merges)
	}
}

func claimGuarded(t *testing.T, fixture *checksPollFixture) (flow.Claim, bool) {
	t.Helper()
	res, err := fixture.engine.Claim(t.Context(), "laptop", "", "laptop", "", "")
	if err != nil {
		return flow.Claim{}, false
	}
	return flow.ClaimFrom(res)
}

// The dispatcher ticks before the poller: the finished no-commit run is not claimed again before the guard records.
func TestPollReworkGuardHoldsFinishedRunBeforeThePollerActs(t *testing.T) {
	fixture := guardedFixture(t)
	if claim, ok := claimGuarded(t, fixture); ok {
		t.Fatalf("no-commit rework run re-claimed before the guard recorded: %+v", claim)
	}
	wantRecorded(t, pollMerge(t, fixture.poller), "rework-guard")
	if current := slice(t, fixture.engine); fixture.merges.reruns != 1 || current.ReworkGuard == nil || current.ReworkGuard.Guard != flow.ReworkGuardRerun {
		t.Fatal(current.ReworkGuard, fixture.merges)
	}
}

// An answered ask lets one rework run start; when it also ends without a commit at the same red head the guard asks
// again instead of letting rework repeat.
func TestPollReworkGuardAsksAgainAfterAnsweredAsk(t *testing.T) {
	fixture := guardedFixture(t)
	fixture.rollup += `,{"__typename":"StatusContext","context":"policy","state":"FAILURE"}`
	fixture.nodes += `,{"__typename":"StatusContext","context":"policy","state":"FAILURE","isRequired":true}`
	wantRecorded(t, pollMerge(t, fixture.poller), "rework-guard")
	var flagID string
	fixture.engine.View(func(s *flow.State) {
		for _, f := range s.Flags {
			if !f.Closed && f.Subject.ID == "I1.1" && f.Ask == flow.AskDecide {
				flagID = f.ID
			}
		}
	})
	fixture.now = fixture.now.Add(time.Minute)
	res, err := fixture.engine.ResolveFlag(t.Context(), "owner", "", flagID, "try once more")
	must(t, res, err)
	claim, ok := claimGuarded(t, fixture)
	if !ok {
		t.Fatal("an answered ask must let one rework run start")
	}
	fixture.now = fixture.now.Add(time.Minute)
	res, err = fixture.engine.ReleaseRun(t.Context(), "laptop", "", claim.RunID)
	must(t, res, err)
	if _, ok := claimGuarded(t, fixture); ok {
		t.Fatal("rework resumed at the same red head after the answered ask")
	}
	wantRecorded(t, pollMerge(t, fixture.poller), "rework-guard")
	if openAsks(fixture) != 1 || fixture.merges.reruns != 0 {
		t.Fatal(openAsks(fixture), fixture.merges)
	}
	if _, ok := claimGuarded(t, fixture); ok {
		t.Fatal("rework claimed while the fresh ask is open")
	}
	wantRecorded(t, pollMerge(t, fixture.poller))
	if openAsks(fixture) != 1 {
		t.Fatal(openAsks(fixture))
	}
}

// The guard's re-run passes and the slice returns to review at the same head: the re-run hold is released, so a later
// changes-requested rework at that head is claimable.
func TestPollReworkGuardRerunPassReleasesHold(t *testing.T) {
	fixture := guardedFixture(t)
	wantRecorded(t, pollMerge(t, fixture.poller), "rework-guard")
	fixture.now = fixture.now.Add(time.Minute)
	fixture.checks("SUCCESS", "2026-12-01T09:03:00Z")
	pollMerge(t, fixture.poller)
	current := slice(t, fixture.engine)
	if current.Status != flow.SliceInReview || current.ReworkGuard == nil || !current.ReworkGuard.Resolved || current.ReworkGuardHeld() {
		t.Fatal(current.Status, current.ReworkGuard)
	}
	res, err := fixture.engine.PRChangesRequested(t.Context(), "github", "", "I1.1", "rev")
	must(t, res, err)
	if claim, ok := claimGuarded(t, fixture); !ok || claim.SliceID != "I1.1" {
		t.Fatal("changes-requested rework at the guard's re-run head could not be claimed")
	}
}

// Checks-failed rework is queued for draft PRs too, so the guard must act on them rather than hold silently.
func TestPollReworkGuardRerunsOnceOnDraftPR(t *testing.T) {
	fixture := guardedFixtureDraft(t, true)
	wantRecorded(t, pollMerge(t, fixture.poller), "rework-guard")
	if current := slice(t, fixture.engine); fixture.merges.reruns != 1 || current.ReworkGuard == nil || current.ReworkGuard.Guard != flow.ReworkGuardRerun {
		t.Fatal(current.ReworkGuard, fixture.merges)
	}
	fixture.now = fixture.now.Add(github.AttemptGrace)
	wantRecorded(t, pollMerge(t, fixture.poller), "rework-guard")
	if current := slice(t, fixture.engine); current.ReworkGuardHeld() || openAsks(fixture) != 0 {
		t.Fatal(current.ReworkGuard)
	}
}

func TestPollReworkGuardAsksOnceOnDraftPRWhenNoRerunIsPossible(t *testing.T) {
	fixture := guardedFixtureDraft(t, true)
	fixture.rollup += `,{"__typename":"StatusContext","context":"policy","state":"FAILURE"}`
	fixture.nodes += `,{"__typename":"StatusContext","context":"policy","state":"FAILURE","isRequired":true}`
	wantRecorded(t, pollMerge(t, fixture.poller), "rework-guard")
	wantRecorded(t, pollMerge(t, fixture.poller))
	if fixture.merges.reruns != 0 || openAsks(fixture) != 1 {
		t.Fatal(fixture.merges, openAsks(fixture))
	}
}

// After-approval rework whose head later goes green while the PR conflicts: reconcile defers the rework-fixed path, so
// no green checks are recorded for the stalled slice, and the guard releases the hold instead of leaving it with no ask
// and no release.
func TestPollReworkGuardReleasesHoldWhenHeadGoesGreen(t *testing.T) {
	fixture := newChecksPollFixture(t)
	fixture.checks("SUCCESS", buildFailureAt)
	wantRecorded(t, pollMerge(t, fixture.poller), "pr-opened", "checks", "ready-for-review")
	fixture.approve(t)
	wantRecorded(t, pollMerge(t, fixture.poller), "merge-ready")
	fixture.checks("FAILURE", "2026-12-01T09:01:30Z")
	fixture.rollup += `,{"__typename":"StatusContext","context":"policy","state":"FAILURE"}`
	fixture.nodes += `,{"__typename":"StatusContext","context":"policy","state":"FAILURE","isRequired":true}`
	pollMerge(t, fixture.poller)
	if got := slice(t, fixture.engine); got.ReworkReason != flow.ResumeChecksFailedAfterApproval || !got.Rework {
		t.Fatal(got.Status, got.ReworkReason)
	}
	claim, ok := claimGuarded(t, fixture)
	if !ok {
		t.Fatal("after-approval rework was not claimable")
	}
	fixture.now = fixture.now.Add(time.Minute)
	res, err := fixture.engine.ReleaseRun(t.Context(), "laptop", "", claim.RunID)
	must(t, res, err)
	if got := slice(t, fixture.engine); !got.ReworkGuardPending() {
		t.Fatalf("finished no-commit run must be held: %+v", got)
	}
	fixture.conflicting = true
	fixture.now = fixture.now.Add(time.Minute)
	fixture.checks("SUCCESS", "2026-12-01T09:05:00Z")
	wantRecorded(t, pollMerge(t, fixture.poller), "rework-guard")
	current := slice(t, fixture.engine)
	if current.PR.ChecksGreen || current.ReworkGuardHeld() || current.ReworkGuard == nil || current.ReworkGuard.Guard != flow.ReworkGuardRelease {
		t.Fatal(current.PR.ChecksGreen, current.ReworkGuard)
	}
	if _, ok := claimGuarded(t, fixture); !ok {
		t.Fatal("released slice must be claimable")
	}
}

// pushedRedHead reaches a rework run that pushed a new head whose required checks still fail and then dropped: reconcile
// records no new head for it, so the guard must act on the head GitHub reports rather than hold with nothing to decide.
func pushedRedHead(t *testing.T) *checksPollFixture {
	t.Helper()
	fixture := newChecksPollFixture(t)
	fixture.checks("FAILURE", buildFailureAt)
	wantRecorded(t, pollMerge(t, fixture.poller), "pr-opened", "checks")
	res, err := fixture.engine.Claim(t.Context(), "laptop", "", "laptop", "", "I1.1")
	must(t, res, err)
	claim, _ := flow.ClaimFrom(res)
	fixture.head = "bbb"
	fixture.checks("FAILURE", "2026-12-01T09:01:30Z")
	fixture.now = fixture.now.Add(time.Minute)
	res, err = fixture.engine.ReleaseRun(t.Context(), "laptop", "", claim.RunID)
	must(t, res, err)
	if got := slice(t, fixture.engine); got.PR.HeadSHA != "aaa" || !got.ReworkGuardPending() {
		t.Fatalf("a dropped run that pushed a red head must be held at the stale recorded head: %+v", got)
	}
	return fixture
}

func TestPollReworkGuardRerunsOnceAtPushedRedHead(t *testing.T) {
	fixture := pushedRedHead(t)
	wantRecorded(t, pollMerge(t, fixture.poller), "rework-guard")
	current := slice(t, fixture.engine)
	if fixture.merges.reruns != 1 || fixture.merges.calls[len(fixture.merges.calls)-1] != "rerun acme/app bbb" ||
		current.ReworkGuard == nil || current.ReworkGuard.HeadSHA != "bbb" || !current.ReworkGuardHeld() {
		t.Fatal(current.ReworkGuard, fixture.merges)
	}
	if _, ok := claimGuarded(t, fixture); ok {
		t.Fatal("slice claimed while the guard's re-run at the pushed head is in flight")
	}
	wantRecorded(t, pollMerge(t, fixture.poller))
	if fixture.merges.reruns != 1 {
		t.Fatal(fixture.merges)
	}
	fixture.now = fixture.now.Add(github.AttemptGrace)
	wantRecorded(t, pollMerge(t, fixture.poller), "rework-guard")
	if current := slice(t, fixture.engine); current.ReworkGuardHeld() || fixture.merges.reruns != 1 || openAsks(fixture) != 0 {
		t.Fatal(current.ReworkGuard, fixture.merges)
	}
	claim, ok := claimGuarded(t, fixture)
	if !ok {
		t.Fatal("released slice must be claimable")
	}
	fixture.now = fixture.now.Add(time.Minute)
	res, err := fixture.engine.ReleaseRun(t.Context(), "laptop", "", claim.RunID)
	must(t, res, err)
	wantRecorded(t, pollMerge(t, fixture.poller), "rework-guard")
	if fixture.merges.reruns != 1 || openAsks(fixture) != 1 {
		t.Fatalf("the pushed head's one re-run is spent, so a further no-commit run must ask: %v %d", fixture.merges, openAsks(fixture))
	}
}

func TestPollReworkGuardAsksOnceAtPushedRedHead(t *testing.T) {
	fixture := pushedRedHead(t)
	fixture.rollup += `,{"__typename":"StatusContext","context":"policy","state":"FAILURE"}`
	fixture.nodes += `,{"__typename":"StatusContext","context":"policy","state":"FAILURE","isRequired":true}`
	wantRecorded(t, pollMerge(t, fixture.poller), "rework-guard")
	wantRecorded(t, pollMerge(t, fixture.poller))
	if fixture.merges.reruns != 0 || openAsks(fixture) != 1 {
		t.Fatal(fixture.merges, openAsks(fixture))
	}
	if current := slice(t, fixture.engine); current.ReworkGuard == nil || current.ReworkGuard.HeadSHA != "bbb" {
		t.Fatal(current.ReworkGuard)
	}
}

func TestPollReworkGuardPushedRedHeadGoesGreen(t *testing.T) {
	fixture := pushedRedHead(t)
	fixture.checks("SUCCESS", "2026-12-01T09:05:00Z")
	pollMerge(t, fixture.poller)
	current := slice(t, fixture.engine)
	if current.ReworkGuardHeld() || current.Status != flow.SliceInReview || current.PR.HeadSHA != "bbb" {
		t.Fatal(current.Status, current.PR, current.ReworkGuard)
	}
}

func TestPollReworkGuardFailsClosedAtPushedRedHead(t *testing.T) {
	fixture := pushedRedHead(t)
	fixture.unavailable = true
	res := pollMerge(t, fixture.poller)
	wantRecorded(t, res)
	if len(res.RequiredChecksUnavailable) != 1 || !strings.Contains(strings.Join(res.Notes, "\n"), "held at bbb") {
		t.Fatalf("an unreadable required set at the pushed head must fail closed and say so: %+v", res)
	}
}

// After the guard releases the slice, a person pushing a still-red head to it is no run's result: the poller neither
// re-runs nor asks at that head, and the slice stays claimable.
func TestPollReworkGuardIgnoresPushedHeadOfReleasedSlice(t *testing.T) {
	fixture := guardedFixture(t)
	wantRecorded(t, pollMerge(t, fixture.poller), "rework-guard")
	fixture.now = fixture.now.Add(github.AttemptGrace)
	wantRecorded(t, pollMerge(t, fixture.poller), "rework-guard")
	if current := slice(t, fixture.engine); current.ReworkGuardHeld() {
		t.Fatal(current.ReworkGuard)
	}
	fixture.head = "bbb"
	fixture.checks("FAILURE", "2026-12-01T09:01:30Z")
	wantRecorded(t, pollMerge(t, fixture.poller))
	current := slice(t, fixture.engine)
	if fixture.merges.reruns != 1 || openAsks(fixture) != 0 || current.ReworkGuardHeld() {
		t.Fatal(fixture.merges, openAsks(fixture), current.ReworkGuard)
	}
	if _, ok := claimGuarded(t, fixture); !ok {
		t.Fatal("released slice must stay claimable after a person's push")
	}
}

// A person pushes a still-red head while the guard's re-run at the recorded head is in flight: the poller releases the
// hold at the pushed head rather than leaving the slice unclaimable, and does not re-run or ask at that head.
func TestPollReworkGuardReleasesRerunWhenPersonPushesDuringRerun(t *testing.T) {
	fixture := guardedFixture(t)
	wantRecorded(t, pollMerge(t, fixture.poller), "rework-guard")
	if current := slice(t, fixture.engine); !current.ReworkGuardHeld() || fixture.merges.reruns != 1 {
		t.Fatal(current.ReworkGuard, fixture.merges)
	}
	if _, ok := claimGuarded(t, fixture); ok {
		t.Fatal("slice claimed while the guard's re-run is in flight")
	}
	fixture.head = "bbb"
	fixture.checks("FAILURE", "2026-12-01T09:01:30Z")
	wantRecorded(t, pollMerge(t, fixture.poller), "rework-guard")
	current := slice(t, fixture.engine)
	if current.ReworkGuardHeld() || fixture.merges.reruns != 1 || openAsks(fixture) != 0 {
		t.Fatal(current.ReworkGuard, fixture.merges, openAsks(fixture))
	}
	wantRecorded(t, pollMerge(t, fixture.poller))
	if _, ok := claimGuarded(t, fixture); !ok {
		t.Fatal("slice must be claimable once the hold is released")
	}
}

// An unreadable required set holds the slice past the stall timeout: the stall sweep does not park it free of the guard.
func TestPollReworkGuardUnreadableHoldSurvivesStallSweep(t *testing.T) {
	fixture := guardedFixture(t)
	fixture.unavailable = true
	wantRecorded(t, pollMerge(t, fixture.poller))
	fixture.now = fixture.now.Add(3 * time.Hour)
	res, err := fixture.engine.Tick(t.Context())
	must(t, res, err)
	if current := slice(t, fixture.engine); current.Status != flow.SliceStalled || !current.ReworkGuardPending() {
		t.Fatalf("the stall sweep freed a slice the guard holds: %s %+v", current.Status, current.ReworkGuard)
	}
	if claim, ok := claimGuarded(t, fixture); ok {
		t.Fatalf("rework claimed at the unchanged red head after the stall sweep: %+v", claim)
	}
	poll := pollMerge(t, fixture.poller)
	wantRecorded(t, poll)
	if fixture.merges.reruns != 0 || openAsks(fixture) != 0 || len(poll.RequiredChecksUnavailable) != 1 {
		t.Fatal(poll, fixture.merges)
	}
}

// The guard's decide ask does not time out: a day later the slice is still held and no rework run starts unattended.
func TestPollReworkGuardAskOutlastsAskTimeout(t *testing.T) {
	fixture := guardedFixture(t)
	fixture.rollup += `,{"__typename":"StatusContext","context":"policy","state":"FAILURE"}`
	fixture.nodes += `,{"__typename":"StatusContext","context":"policy","state":"FAILURE","isRequired":true}`
	wantRecorded(t, pollMerge(t, fixture.poller), "rework-guard")
	for range 2 {
		fixture.now = fixture.now.Add(25 * time.Hour)
		res, err := fixture.engine.Tick(t.Context())
		must(t, res, err)
	}
	if openAsks(fixture) != 1 {
		t.Fatalf("the guard's ask closed unanswered: %d open", openAsks(fixture))
	}
	if claim, ok := claimGuarded(t, fixture); ok {
		t.Fatalf("rework claimed at the unchanged red head while the guard's ask is unanswered: %+v", claim)
	}
	wantRecorded(t, pollMerge(t, fixture.poller))
	if fixture.merges.reruns != 0 || openAsks(fixture) != 1 {
		t.Fatal(fixture.merges, openAsks(fixture))
	}
}

// A PR closed while the guard holds its slice can never get a guard decision: the poller releases the hold, and the stall
// sweep parks the slice so it gives up its Execute slot and Review reservation.
func TestPollReworkGuardReleasesHoldWhenPRClosed(t *testing.T) {
	fixture := guardedFixture(t)
	fixture.unavailable = true
	wantRecorded(t, pollMerge(t, fixture.poller))
	if current := slice(t, fixture.engine); !current.ReworkGuardHeld() {
		t.Fatal("the unreadable required set must hold the slice while the PR is open", current.ReworkGuard)
	}
	fixture.state = "CLOSED"
	res := pollMerge(t, fixture.poller)
	wantRecorded(t, res, "rework-guard")
	if got := res.Recorded[0].Request; got.Reason != flow.ReworkGuardRelease || !strings.Contains(got.Detail, "closed") {
		t.Fatal(got)
	}
	fixture.now = fixture.now.Add(3 * time.Hour)
	tick, err := fixture.engine.Tick(t.Context())
	must(t, tick, err)
	if current := slice(t, fixture.engine); current.Status != flow.SliceQueued || current.HoldsExecute || current.HoldsReview || current.ReworkGuardHeld() {
		t.Fatalf("the stall sweep kept a slice whose PR closed: %s %+v", current.Status, current.ReworkGuard)
	}
	if fixture.merges.reruns != 0 || openAsks(fixture) != 0 {
		t.Fatal(fixture.merges, openAsks(fixture))
	}
}
