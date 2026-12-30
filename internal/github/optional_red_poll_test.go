package github_test

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/github"
)

const sharedRun = 47120291675

func setOptionalRed(t *testing.T, fixture *checksPollFixture, mode string) {
	t.Helper()
	result, err := fixture.engine.SetMergeSettings(t.Context(), "operator", "", "default", flow.PartialMergeSettings{OnOptionalRed: &mode})
	must(t, result, err)
}

type checkSpec struct {
	name, status, conclusion, started string
	run                               int64
	required                          bool
}

func (fixture *checksPollFixture) setChecks(specs ...checkSpec) {
	var rollup, nodes []string
	for _, spec := range specs {
		fields := fmt.Sprintf(`"__typename":"CheckRun","name":%q,"status":%q,"conclusion":%q,"startedAt":%q`, spec.name, spec.status, spec.conclusion, spec.started)
		rollup = append(rollup, `{`+fields+`,"workflowName":"CI"}`)
		nodes = append(nodes, fmt.Sprintf(`{%s,"isRequired":%t,"checkSuite":{"workflowRun":{"databaseId":%d,"workflow":{"name":"CI"}}}}`, fields, spec.required, spec.run))
	}
	fixture.rollup, fixture.nodes = strings.Join(rollup, ","), strings.Join(nodes, ",")
}

func greenBuild() checkSpec {
	return checkSpec{name: "build", status: "COMPLETED", conclusion: "SUCCESS", started: buildFailureAt, run: sharedRun, required: true}
}

func lint(conclusion, started string, run int64) checkSpec {
	status := "COMPLETED"
	if conclusion == "" {
		status = "IN_PROGRESS"
	}
	return checkSpec{name: "lint", status: status, conclusion: conclusion, started: started, run: run}
}

type recordedEvent struct{ kind, data string }

func eventsAfterSettings(eng *flow.Engine) []recordedEvent {
	var events []recordedEvent
	seen := false
	for _, event := range eng.EventsAfter(0, 0) {
		if event.Type == flow.EvWorkstreamMergeSet {
			seen = true
			continue
		}
		if seen {
			events = append(events, recordedEvent{event.Type, string(event.Data)})
		}
	}
	return events
}

// baselineFixture sets an unrelated merge setting so both fixtures record one merge-settings event before polling.
func baselineFixture(t *testing.T) *checksPollFixture {
	t.Helper()
	fixture := newChecksPollFixture(t)
	behind := "update"
	result, err := fixture.engine.SetMergeSettings(t.Context(), "operator", "", "default", flow.PartialMergeSettings{OnBehind: &behind})
	must(t, result, err)
	return fixture
}

func pollRecorded(t *testing.T, fixture *checksPollFixture) ([]string, string) {
	t.Helper()
	result := pollMerge(t, fixture.poller)
	var got []string
	for _, action := range result.Recorded {
		got = append(got, action.Event)
	}
	return got, strings.Join(result.Notes, "\n")
}

func TestOptionalRedChangesNothingWithoutAReadNonemptyRequiredSet(t *testing.T) {
	scenarios := map[string]func(*checksPollFixture){
		"no required check": func(fixture *checksPollFixture) {
			build := greenBuild()
			build.required = false
			fixture.setChecks(build, lint("FAILURE", lintFailureAt, 2))
		},
		"required set unreadable": func(fixture *checksPollFixture) {
			fixture.setChecks(greenBuild(), lint("FAILURE", lintFailureAt, 2))
			fixture.unavailable = true
		},
	}
	for name, arrange := range scenarios {
		for _, mode := range []string{"rerun", "enforce"} {
			t.Run(name+"/"+mode, func(t *testing.T) {
				baseline := baselineFixture(t)
				arrange(baseline)
				want, _ := pollRecorded(t, baseline)

				fixture := newChecksPollFixture(t)
				setOptionalRed(t, fixture, mode)
				arrange(fixture)
				got, _ := pollRecorded(t, fixture)
				if !slices.Equal(got, want) {
					t.Fatalf("recorded %v, want %v as with the setting off", got, want)
				}
				if !slices.Equal(eventsAfterSettings(fixture.engine), eventsAfterSettings(baseline.engine)) {
					t.Fatalf("events %v, want %v", eventsAfterSettings(fixture.engine), eventsAfterSettings(baseline.engine))
				}
				if current, before := slice(t, fixture.engine), slice(t, baseline.engine); current.Status != before.Status || current.Rework != before.Rework || current.OptionalRerun != nil {
					t.Fatal(current.Status, before.Status, current.OptionalRerun)
				}
				if fixture.merges.reruns != baseline.merges.reruns {
					t.Fatal(fixture.merges, baseline.merges)
				}
			})
		}
	}
}

func TestOptionalRedIgnoreIsByteIdentical(t *testing.T) {
	baseline := baselineFixture(t)
	baseline.setChecks(greenBuild(), lint("FAILURE", lintFailureAt, 2))
	want, wantNotes := pollRecorded(t, baseline)

	fixture := newChecksPollFixture(t)
	setOptionalRed(t, fixture, "ignore")
	for _, event := range fixture.engine.EventsAfter(0, 0) {
		if event.Type == flow.EvWorkstreamMergeSet && strings.Contains(string(event.Data), `"on_optional_red":`) {
			t.Fatal("ignore must be stored empty", string(event.Data))
		}
	}
	fixture.setChecks(greenBuild(), lint("FAILURE", lintFailureAt, 2))
	got, notes := pollRecorded(t, fixture)
	if !slices.Equal(got, want) || notes != wantNotes || !strings.Contains(notes, "non-required checks failing on aaa (no rework, no re-run): lint") {
		t.Fatalf("recorded %v notes %q, want %v %q", got, notes, want, wantNotes)
	}
	if !slices.Equal(eventsAfterSettings(fixture.engine), eventsAfterSettings(baseline.engine)) {
		t.Fatalf("events %v, want %v", eventsAfterSettings(fixture.engine), eventsAfterSettings(baseline.engine))
	}
	current := slice(t, fixture.engine)
	if current.Status != flow.SliceInReview || current.Rework || current.OptionalRerun != nil || current.ChecksRerun != nil || fixture.merges.reruns != 0 {
		t.Fatal(current.Status, current.Rework, current.OptionalRerun, fixture.merges)
	}
}

func TestOptionalRedRerunOncePerHead(t *testing.T) {
	for _, outcome := range []string{"green", "failed again"} {
		t.Run(outcome, func(t *testing.T) {
			fixture := newChecksPollFixture(t)
			setOptionalRed(t, fixture, "rerun")
			fixture.setChecks(greenBuild(), lint("FAILURE", lintFailureAt, 2))
			got, notes := pollRecorded(t, fixture)
			if !slices.Contains(got, "optional-checks-rerun") || !strings.Contains(notes, "(no rework; re-run once per head: not re-run yet): lint") {
				t.Fatal(got, notes)
			}
			current := slice(t, fixture.engine)
			if current.Status != flow.SliceInReview || current.Rework || current.ChecksRerun != nil || current.ReworkGuard != nil ||
				!current.OptionalRerun.AtHead("aaa") || !slices.Equal(current.OptionalRerun.Checks, []string{"lint"}) || !slices.Equal(current.OptionalRerun.Runs, []int64{2}) {
				t.Fatal(current.Status, current.Rework, current.ChecksRerun, current.OptionalRerun)
			}
			if fixture.merges.reruns != 1 || !fixture.merges.scopes[0].Scoped || !slices.Equal(fixture.merges.scopes[0].Runs, []int64{2}) {
				t.Fatal(fixture.merges)
			}

			fixture.now = fixture.now.Add(time.Minute)
			fixture.setChecks(greenBuild(), lint("", fixture.now.Format(time.RFC3339), 2))
			if _, notes := pollRecorded(t, fixture); !strings.Contains(notes, "optional checks re-run on aaa: re-run requested; waiting for the result: lint") {
				t.Fatal(notes)
			}

			fixture.now = fixture.now.Add(time.Minute)
			want := "optional checks re-run on aaa: green after the re-run: lint"
			if outcome == "failed again" {
				fixture.setChecks(greenBuild(), lint("FAILURE", fixture.now.Format(time.RFC3339), 2))
				want = "(no rework; re-run once per head: failed again after the re-run): lint"
			} else {
				fixture.setChecks(greenBuild(), lint("SUCCESS", fixture.now.Format(time.RFC3339), 2))
			}
			for range 2 {
				got, notes := pollRecorded(t, fixture)
				if len(got) != 0 || !strings.Contains(notes, want) {
					t.Fatal(got, notes)
				}
			}
			current = slice(t, fixture.engine)
			if current.Status != flow.SliceInReview || current.Rework || current.PR.HeadSHA != "aaa" || !current.PR.ChecksGreen || fixture.merges.reruns != 1 {
				t.Fatal(current.Status, current.Rework, current.PR, fixture.merges)
			}
		})
	}
}

func TestOptionalRerunNeitherSpendsNorDelaysTheRequiredRerun(t *testing.T) {
	fixture := newChecksPollFixture(t)
	rerunBeforeApproval(t, fixture)
	setOptionalRed(t, fixture, "rerun")
	fixture.setChecks(greenBuild(), lint("FAILURE", lintFailureAt, 2))
	if got, _ := pollRecorded(t, fixture); !slices.Contains(got, "optional-checks-rerun") {
		t.Fatal(got)
	}
	fixture.now = fixture.now.Add(time.Minute)
	build := greenBuild()
	build.conclusion, build.started = "FAILURE", fixture.now.Format(time.RFC3339)
	fixture.setChecks(build, lint("FAILURE", lintFailureAt, 2))
	if got, _ := pollRecorded(t, fixture); !slices.Equal(got, []string{"checks-rerun"}) {
		t.Fatal(got)
	}
	current := slice(t, fixture.engine)
	if current.ChecksRerun == nil || current.ChecksRerun.HeadSHA != "aaa" || !current.OptionalRerun.AtHead("aaa") || fixture.merges.reruns != 2 ||
		!slices.Equal(fixture.merges.scopes[0].Runs, []int64{2}) || !slices.Equal(fixture.merges.scopes[1].Runs, []int64{sharedRun}) {
		t.Fatal(current.ChecksRerun, current.OptionalRerun, fixture.merges)
	}
}

func TestOneActionsRunWithRequiredAndOptionalFailuresIsRerunOnce(t *testing.T) {
	fixture := newChecksPollFixture(t)
	rerunBeforeApproval(t, fixture)
	setOptionalRed(t, fixture, "rerun")
	build := greenBuild()
	build.conclusion = "FAILURE"
	fixture.setChecks(build, lint("FAILURE", lintFailureAt, sharedRun))
	if got, _ := pollRecorded(t, fixture); !slices.Equal(got, []string{"pr-opened", "checks-rerun"}) {
		t.Fatal(got)
	}
	fixture.now = fixture.now.Add(time.Minute)
	if got, _ := pollRecorded(t, fixture); len(got) != 0 {
		t.Fatal(got)
	}
	fixture.now = fixture.now.Add(time.Minute)
	rerunAt := fixture.now.Format(time.RFC3339)
	rerunBuild := greenBuild()
	rerunBuild.started = rerunAt
	fixture.setChecks(rerunBuild, lint("FAILURE", rerunAt, sharedRun))
	for range 2 {
		pollRecorded(t, fixture)
		fixture.now = fixture.now.Add(time.Minute)
	}
	current := slice(t, fixture.engine)
	if fixture.merges.reruns != 1 || !slices.Equal(fixture.merges.scopes[0].Runs, []int64{sharedRun}) || current.OptionalRerun != nil || current.Status != flow.SliceInReview {
		t.Fatal("the shared run must be re-run once at the head", fixture.merges, current.OptionalRerun, current.Status)
	}
}

func TestOptionalRedEnforceFailingOptionalCheckReworks(t *testing.T) {
	fixture := newChecksPollFixture(t)
	setOptionalRed(t, fixture, "enforce")
	fixture.setChecks(greenBuild(), lint("FAILURE", lintFailureAt, 2))
	got, notes := pollRecorded(t, fixture)
	if !slices.Equal(got, []string{"pr-opened", "checks"}) || !strings.Contains(notes, "gating like required checks (merge.on_optional_red: enforce): lint") {
		t.Fatal(got, notes)
	}
	wantChecksRework(t, fixture.engine, "")
	current := slice(t, fixture.engine)
	if current.PR.ChecksGreen || current.ChecksStreak == nil || !slices.Contains(current.ChecksStreak.Checks, "lint") || fixture.merges.reruns != 0 {
		t.Fatal(current.PR, current.ChecksStreak, fixture.merges)
	}
}

func TestOptionalRedEnforceRerunsFirstThenReworks(t *testing.T) {
	fixture := newChecksPollFixture(t)
	rerunBeforeApproval(t, fixture)
	setOptionalRed(t, fixture, "enforce")
	fixture.setChecks(greenBuild(), lint("FAILURE", lintFailureAt, 2))
	if got, _ := pollRecorded(t, fixture); !slices.Equal(got, []string{"pr-opened", "checks-rerun"}) {
		t.Fatal(got)
	}
	if fixture.merges.reruns != 1 || !slices.Equal(fixture.merges.scopes[0].Runs, []int64{2}) || slice(t, fixture.engine).OptionalRerun != nil {
		t.Fatal(fixture.merges)
	}
	fixture.now = fixture.now.Add(time.Minute)
	fixture.setChecks(greenBuild(), lint("FAILURE", fixture.now.Format(time.RFC3339), 2))
	if got, _ := pollRecorded(t, fixture); !slices.Equal(got, []string{"checks"}) {
		t.Fatal(got)
	}
	wantChecksRework(t, fixture.engine, "failed again after re-run")
}

func TestOptionalRedEnforceUnrerunnableOptionalCheckReworks(t *testing.T) {
	fixture := newChecksPollFixture(t)
	rerunBeforeApproval(t, fixture)
	setOptionalRed(t, fixture, "enforce")
	fixture.setChecks(greenBuild())
	fixture.rollup += `,{"__typename":"StatusContext","context":"policy","state":"FAILURE"}`
	fixture.nodes += `,{"__typename":"StatusContext","context":"policy","state":"FAILURE","isRequired":false}`
	if got, _ := pollRecorded(t, fixture); !slices.Equal(got, []string{"pr-opened", "checks"}) {
		t.Fatal(got)
	}
	wantChecksRework(t, fixture.engine, "re-run not possible: policy: not a GitHub Actions run")
	if fixture.merges.reruns != 0 {
		t.Fatal(fixture.merges)
	}
}

func TestOptionalRedEnforcePendingOptionalCheckHoldsReviewEntry(t *testing.T) {
	fixture := newChecksPollFixture(t)
	setOptionalRed(t, fixture, "enforce")
	fixture.setChecks(greenBuild(), lint("", lintFailureAt, 2))
	for range 2 {
		if got, _ := pollRecorded(t, fixture); !slices.Equal(got, []string{"pr-opened"}) && len(got) != 0 {
			t.Fatal(got)
		}
		if current := slice(t, fixture.engine); current.Status != flow.SlicePROpen || current.PR.ChecksRecorded {
			t.Fatal("a pending optional check must hold review entry", current.Status, current.PR)
		}
		fixture.now = fixture.now.Add(time.Minute)
	}
	fixture.setChecks(greenBuild(), lint("SUCCESS", lintFailureAt, 2))
	if got, _ := pollRecorded(t, fixture); !slices.Equal(got, []string{"checks", "ready-for-review"}) {
		t.Fatal(got)
	}
}

func TestOptionalRedEnforcePendingOptionalCheckHoldsTheSettleRule(t *testing.T) {
	for _, mode := range []string{"ignore", "enforce"} {
		t.Run(mode, func(t *testing.T) {
			fixture := newChecksPollFixture(t)
			behind := "rework"
			result, err := fixture.engine.SetMergeSettings(t.Context(), "operator", "", "default", flow.PartialMergeSettings{OnBehind: &behind})
			must(t, result, err)
			setOptionalRed(t, fixture, mode)
			fixture.behind = true
			fixture.setChecks(greenBuild(), lint("", lintFailureAt, 2))
			polled := pollMerge(t, fixture.poller)
			queued := slice(t, fixture.engine).ReworkReason == flow.ResumeBehindBase
			if mode == "ignore" {
				if !queued {
					t.Fatal("an optional check must not hold the push by default", polled.Notes)
				}
				return
			}
			if queued || !strings.Contains(strings.Join(polled.Notes, "\n"), "behind base at aaa; rework push held") || !slices.Contains(polled.RequiredChecksRunning, "acme/app#7") {
				t.Fatal(polled.Notes, polled.RequiredChecksRunning)
			}
			fixture.now = fixture.now.Add(time.Minute)
			fixture.setChecks(greenBuild(), lint("SUCCESS", lintFailureAt, 2))
			pollMerge(t, fixture.poller)
			if slice(t, fixture.engine).ReworkReason != flow.ResumeBehindBase {
				t.Fatal("the push must start once the optional check is terminal")
			}
		})
	}
}

func TestOptionalRerunRequestStaysWithinTheEngineLimits(t *testing.T) {
	fixture := newChecksPollFixture(t)
	setOptionalRed(t, fixture, "rerun")
	specs := []checkSpec{greenBuild(), {name: "lint\nsecond line", status: "COMPLETED", conclusion: "FAILURE", started: lintFailureAt, run: 9999}}
	for i := range 150 {
		specs = append(specs, checkSpec{name: fmt.Sprintf("lint-%03d", i), status: "COMPLETED", conclusion: "FAILURE", started: lintFailureAt, run: int64(1000 + i)})
	}
	fixture.setChecks(specs...)
	got, notes := pollRecorded(t, fixture)
	if !slices.Contains(got, "optional-checks-rerun") || !strings.Contains(notes, "over the limit of 100 checks and 100 runs per re-run") ||
		!strings.Contains(notes, "1 optional checks on aaa not re-run: name empty, not a single line or over 200 bytes") {
		t.Fatal(got, notes)
	}
	current := slice(t, fixture.engine)
	if !current.OptionalRerun.AtHead("aaa") || len(current.OptionalRerun.Checks) != flow.MaxOptionalRerunChecks || len(current.OptionalRerun.Runs) != flow.MaxOptionalRerunChecks ||
		slices.Contains(current.OptionalRerun.Checks, "lint\nsecond line") {
		t.Fatal(current.OptionalRerun)
	}
	if fixture.merges.reruns != 1 || len(fixture.merges.scopes[0].Runs) != flow.MaxOptionalRerunChecks {
		t.Fatal(fixture.merges)
	}
	fixture.now = fixture.now.Add(time.Minute)
	if got, _ := pollRecorded(t, fixture); len(got) != 0 || fixture.merges.reruns != 1 {
		t.Fatal(got, fixture.merges)
	}
}

func TestOptionalRerunProviderFailureLeavesTheHeadToRetry(t *testing.T) {
	fixture := newChecksPollFixture(t)
	setOptionalRed(t, fixture, "rerun")
	fixture.merges.err = errors.New("rerun unavailable")
	fixture.setChecks(greenBuild(), lint("FAILURE", lintFailureAt, 2))
	got, notes := pollRecorded(t, fixture)
	if slices.Contains(got, "optional-checks-rerun") || !strings.Contains(notes, "optional checks re-run request failed on aaa: rerun unavailable; will ask again on the next poll") ||
		strings.Contains(notes, "waiting for the result") || !strings.Contains(notes, "re-run once per head: not re-run yet") {
		t.Fatal(got, notes)
	}
	if current := slice(t, fixture.engine); current.OptionalRerun != nil || fixture.merges.reruns != 1 {
		t.Fatal("a failed request must not mark the head done", current.OptionalRerun, fixture.merges)
	}
	fixture.merges.err = nil
	fixture.now = fixture.now.Add(time.Minute)
	if got, _ := pollRecorded(t, fixture); !slices.Equal(got, []string{"optional-checks-rerun"}) {
		t.Fatal(got)
	}
	if current := slice(t, fixture.engine); !current.OptionalRerun.AtHead("aaa") || fixture.merges.reruns != 2 {
		t.Fatal(current.OptionalRerun, fixture.merges)
	}
	fixture.now = fixture.now.Add(time.Minute)
	if got, _ := pollRecorded(t, fixture); len(got) != 0 || fixture.merges.reruns != 2 {
		t.Fatal(got, fixture.merges)
	}
}

func TestOptionalRerunTrackerWriteLossDoesNotAskTheProviderAgain(t *testing.T) {
	for _, test := range []struct {
		name   string
		commit bool
	}{
		{"lost write", false},
		{"lost acknowledgment", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newChecksPollFixture(t)
			setOptionalRed(t, fixture, "rerun")
			fixture.poller.ReviewCache = &github.ReviewCache{}
			transport := &trackerWriteLoss{RoundTripper: fixture.poller.Client.HTTP.Transport, path: "/v1/github/optional-checks-rerun", commit: test.commit}
			fixture.poller.Client.HTTP.Transport = transport
			fixture.setChecks(greenBuild(), lint("FAILURE", lintFailureAt, 2))
			res, err := fixture.poller.Once(t.Context())
			if err != nil || len(res.Errors) != 1 || fixture.merges.reruns != 1 ||
				!strings.Contains(strings.Join(res.Notes, "\n"), "optional checks re-run accepted on aaa but not recorded; will record it on the next poll without asking again") {
				t.Fatal(res, err, fixture.merges)
			}
			fixture.now = fixture.now.Add(time.Minute)
			got, _ := pollRecorded(t, fixture)
			if test.commit {
				if len(got) != 0 || len(transport.requests) != 1 {
					t.Fatal(got, transport.requests)
				}
			} else if !slices.Equal(got, []string{"optional-checks-rerun"}) || len(transport.requests) != 2 || transport.requests[0] != transport.requests[1] {
				t.Fatal(got, transport.requests)
			}
			if current := slice(t, fixture.engine); !current.OptionalRerun.AtHead("aaa") || !slices.Equal(current.OptionalRerun.Runs, []int64{2}) || fixture.merges.reruns != 1 {
				t.Fatal(current.OptionalRerun, fixture.merges)
			}
			fixture.now = fixture.now.Add(time.Minute)
			if got, _ := pollRecorded(t, fixture); len(got) != 0 || fixture.merges.reruns != 1 {
				t.Fatal(got, fixture.merges)
			}
		})
	}
}

// trackerRaceOnRetry loses the tracker's response to the first POST to path and runs race before forwarding each later
// one, so a retried record meets a tracker that changed since the poller read it.
type trackerRaceOnRetry struct {
	http.RoundTripper
	path     string
	race     func()
	requests int
}

func (transport *trackerRaceOnRetry) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method != http.MethodPost || req.URL.Path != transport.path {
		return transport.RoundTripper.RoundTrip(req)
	}
	transport.requests++
	if transport.requests == 1 {
		return nil, errors.New("tracker response unavailable")
	}
	transport.race()
	return transport.RoundTripper.RoundTrip(req)
}

func TestOptionalRerunTrackerConflictDropsTheAcceptedRerun(t *testing.T) {
	fixture := newChecksPollFixture(t)
	setOptionalRed(t, fixture, "rerun")
	fixture.poller.ReviewCache = &github.ReviewCache{}
	// Between the poller reading merge.on_optional_red and posting the retried record, the setting stops being
	// rerun, so the tracker refuses the record with a conflict.
	transport := &trackerRaceOnRetry{RoundTripper: fixture.poller.Client.HTTP.Transport, path: "/v1/github/optional-checks-rerun",
		race: func() { setOptionalRed(t, fixture, "ignore") }}
	fixture.poller.Client.HTTP.Transport = transport
	fixture.setChecks(greenBuild(), lint("FAILURE", lintFailureAt, 2))
	const pending = "optional checks re-run accepted on aaa but not recorded"
	if res, err := fixture.poller.Once(t.Context()); err != nil || fixture.merges.reruns != 1 || !strings.Contains(strings.Join(res.Notes, "\n"), pending) {
		t.Fatal(res, err, fixture.merges)
	}
	fixture.now = fixture.now.Add(time.Minute)
	res, err := fixture.poller.Once(t.Context())
	if err != nil || len(res.Errors) != 0 || transport.requests != 2 || strings.Contains(strings.Join(res.Notes, "\n"), pending) {
		t.Fatalf("a refused record must be dropped without the not-recorded note: %v %v %d", res, err, transport.requests)
	}
	// Re-enabled, the head no longer carries the dropped record: the poller asks the provider afresh rather than
	// posting the refused record again.
	setOptionalRed(t, fixture, "rerun")
	fixture.now = fixture.now.Add(time.Minute)
	transport.race = func() {}
	if got, _ := pollRecorded(t, fixture); !slices.Equal(got, []string{"optional-checks-rerun"}) || transport.requests != 3 || fixture.merges.reruns != 2 {
		t.Fatal(got, transport.requests, fixture.merges)
	}
	if current := slice(t, fixture.engine); !current.OptionalRerun.AtHead("aaa") {
		t.Fatal(current.OptionalRerun)
	}
}
