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
	fixture := newChecksPollFixture(t)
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
