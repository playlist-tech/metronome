package github_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/github"
)

func rerunBeforeApproval(t *testing.T, fixture *checksPollFixture) {
	t.Helper()
	rerun := "rerun_then_rework"
	result, err := fixture.engine.SetMergeSettings(t.Context(), "operator", "", "default", flow.PartialMergeSettings{OnRedBeforeApproval: &rerun})
	must(t, result, err)
}

func wantChecksRework(t *testing.T, eng *flow.Engine, detail string) {
	t.Helper()
	current := slice(t, eng)
	if current.Status != flow.SliceStalled || !current.Rework || current.ReworkReason != flow.ResumeChecksFailed || current.Resume != flow.ResumeChecksFailed || current.FailedHead != "aaa" {
		t.Fatal(current.Status, current.Rework, current.ReworkReason, current.Resume, current.FailedHead)
	}
	var failures []string
	for _, event := range eng.EventsAfter(0, 0) {
		if event.Type != flow.EvChecksCompleted {
			continue
		}
		var data struct {
			Success bool   `json:"success"`
			Detail  string `json:"detail"`
		}
		if err := json.Unmarshal(event.Data, &data); err != nil {
			t.Fatal(err)
		}
		if !data.Success {
			failures = append(failures, data.Detail)
		}
	}
	if !slices.Equal(failures, []string{detail}) {
		t.Fatalf("failing checks events = %q, want one with detail %q", failures, detail)
	}
}

func TestPollRerunsFailedRequiredCheckOnceBeforeApproval(t *testing.T) {
	for _, outcome := range []string{"failed again", "no new result", "green then red"} {
		t.Run(outcome, func(t *testing.T) {
			fixture := newChecksPollFixture(t)
			rerunBeforeApproval(t, fixture)
			fixture.checks("FAILURE", buildFailureAt)
			first := pollMerge(t, fixture.poller)
			wantRecorded(t, first, "pr-opened", "checks-rerun")
			current := slice(t, fixture.engine)
			if current.Status != flow.SlicePROpen || current.ChecksRerun == nil || current.ChecksRerun.HeadSHA != "aaa" ||
				fixture.merges.reruns != 1 || !fixture.merges.scopes[0].Scoped || !slices.Equal(fixture.merges.scopes[0].Runs, []int64{47120291675}) {
				t.Fatal(current.Status, current.ChecksRerun, fixture.merges)
			}

			fixture.now = fixture.now.Add(time.Second)
			waiting := pollMerge(t, fixture.poller)
			wantRecorded(t, waiting)
			if !strings.Contains(strings.Join(waiting.Notes, "\n"), "waiting for re-run result") || slice(t, fixture.engine).Status != flow.SlicePROpen {
				t.Fatal(waiting)
			}

			detail := "failed again after re-run"
			switch outcome {
			case "failed again":
				fixture.checks("FAILURE", fixture.now.Format(time.RFC3339))
			case "no new result":
				fixture.now = current.ChecksRerun.At.Add(github.AttemptGrace)
				detail = "re-run reported no new result within 15m"
			case "green then red":
				fixture.checks("SUCCESS", fixture.now.Format(time.RFC3339))
				wantRecorded(t, pollMerge(t, fixture.poller), "checks", "ready-for-review")
				if got := slice(t, fixture.engine); got.Status != flow.SliceInReview || got.ChecksRerun.HeadSHA != "aaa" {
					t.Fatal(got.Status, got.ChecksRerun)
				}
				fixture.now = fixture.now.Add(time.Minute)
				fixture.checks("FAILURE", fixture.now.Format(time.RFC3339))
			}
			wantRecorded(t, pollMerge(t, fixture.poller), "checks")
			wantChecksRework(t, fixture.engine, detail)
			wantRecorded(t, pollMerge(t, fixture.poller))
			if fixture.merges.reruns != 1 {
				t.Fatal("re-ran the same head twice", fixture.merges)
			}
		})
	}
}

func TestPollFailedRequiredCheckBeforeApprovalSettingOff(t *testing.T) {
	fixture := newChecksPollFixture(t)
	fixture.checks("FAILURE", buildFailureAt)
	wantRecorded(t, pollMerge(t, fixture.poller), "pr-opened", "checks")
	wantChecksRework(t, fixture.engine, "")
	if fixture.merges.reruns != 0 || slice(t, fixture.engine).ChecksRerun != nil {
		t.Fatal(fixture.merges)
	}
}

func TestPollUnrerunnableRequiredCheckBeforeApprovalQueuesRework(t *testing.T) {
	fixture := newChecksPollFixture(t)
	rerunBeforeApproval(t, fixture)
	fixture.checks("SUCCESS", buildFailureAt)
	fixture.rollup += `,{"__typename":"StatusContext","context":"policy","state":"FAILURE"}`
	fixture.nodes += `,{"__typename":"StatusContext","context":"policy","state":"FAILURE","isRequired":true}`
	wantRecorded(t, pollMerge(t, fixture.poller), "pr-opened", "checks")
	wantChecksRework(t, fixture.engine, "re-run not possible: policy are not GitHub Actions runs")
	if fixture.merges.reruns != 0 || slice(t, fixture.engine).ChecksRerun != nil {
		t.Fatal(fixture.merges)
	}
}

func TestPollRerunBeforeApprovalFailsClosedOnUnreadChecks(t *testing.T) {
	fixture := newChecksPollFixture(t)
	rerunBeforeApproval(t, fixture)
	fixture.checks("FAILURE", buildFailureAt)
	fixture.unavailable = true
	result := pollMerge(t, fixture.poller)
	wantRecorded(t, result, "pr-opened")
	notes := strings.Join(result.Notes, "\n")
	if !slices.Equal(result.RequiredChecksUnavailable, []string{"acme/app#7"}) || !strings.Contains(notes, "no re-run, no rework") || strings.Contains(notes, "ghs_") {
		t.Fatal(result)
	}
	if current := slice(t, fixture.engine); current.Status != flow.SlicePROpen || current.ChecksRerun != nil || fixture.merges.reruns != 0 {
		t.Fatal(current.Status, current.ChecksRerun, fixture.merges)
	}

	fixture.unavailable = false
	wantRecorded(t, pollMerge(t, fixture.poller), "checks-rerun")
	if fixture.merges.reruns != 1 {
		t.Fatal(fixture.merges)
	}
}

func TestPollRerunBeforeApprovalRequestFailureQueuesRework(t *testing.T) {
	fixture := newChecksPollFixture(t)
	rerunBeforeApproval(t, fixture)
	fixture.checks("FAILURE", buildFailureAt)
	fixture.merges.err = errors.New("permission denied")
	wantRecorded(t, pollMerge(t, fixture.poller), "pr-opened", "checks-rerun", "checks")
	wantChecksRework(t, fixture.engine, "permission denied")
	if fixture.merges.reruns != 1 {
		t.Fatal(fixture.merges)
	}
}
