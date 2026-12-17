package github_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/github"
)

func baseBuild(result string) string {
	return fmt.Sprintf(`{"__typename":"CheckRun","name":"build","status":"COMPLETED","conclusion":%q,"startedAt":"2026-12-01T08:00:00Z","checkSuite":{"workflowRun":{"databaseId":9,"workflow":{"name":"CI"}}}}`, result)
}

func checksFailures(t *testing.T, eng *flow.Engine) []json.RawMessage {
	t.Helper()
	var failing []json.RawMessage
	for _, event := range eng.EventsAfter(0, 0) {
		if event.Type != flow.EvChecksCompleted {
			continue
		}
		var data struct {
			Success bool            `json:"success"`
			Failing json.RawMessage `json:"failing"`
		}
		if err := json.Unmarshal(event.Data, &data); err != nil {
			t.Fatal(err)
		}
		if !data.Success {
			failing = append(failing, data.Failing)
		}
	}
	return failing
}

func TestPollBaseRedRaisesOneAskWithoutRerunOrRework(t *testing.T) {
	for _, rerunFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("rerun before approval %v", rerunFirst), func(t *testing.T) {
			fixture := newChecksPollFixture(t)
			if rerunFirst {
				rerunBeforeApproval(t, fixture)
			}
			fixture.checks("FAILURE", buildFailureAt)
			fixture.baseNodes = baseBuild("FAILURE")
			first := pollMerge(t, fixture.poller)
			wantRecorded(t, first, "pr-opened", "base-checks")
			if !strings.Contains(strings.Join(first.Notes, "\n"), "also red on the base branch") {
				t.Fatal(first.Notes)
			}
			current := slice(t, fixture.engine)
			if current.Status != flow.SlicePROpen || current.Rework || current.ChecksRerun != nil || fixture.merges.reruns != 0 {
				t.Fatalf("base-red head was re-run or sent to rework: %s rework=%v merges=%+v", current.Status, current.Rework, fixture.merges)
			}
			if current.BaseRed == nil || current.BaseRed.BaseSHA != baseHeadSHA || !slices.Equal(current.BaseRed.Checks, []string{"build"}) || openAsks(fixture) != 1 {
				t.Fatalf("want one base-red ask, got %+v and %d asks", current.BaseRed, openAsks(fixture))
			}
			for range 2 {
				fixture.now = fixture.now.Add(time.Hour)
				wantRecorded(t, pollMerge(t, fixture.poller))
			}
			if openAsks(fixture) != 1 || fixture.merges.reruns != 0 || len(checksFailures(t, fixture.engine)) != 0 || slice(t, fixture.engine).Rework {
				t.Fatal("a still-red base must not raise another ask, re-run or rework", openAsks(fixture), fixture.merges)
			}

			fixture.baseHead = strings.Repeat("c", 40)
			wantRecorded(t, pollMerge(t, fixture.poller), "base-checks")
			if openAsks(fixture) != 1 || slice(t, fixture.engine).BaseRed.BaseSHA != fixture.baseHead {
				t.Fatal("a new base head that is still red replaces the ask")
			}
		})
	}
}

func TestPollBaseRedReplacesAskWhenAnotherCheckTurnsRedAtSameHeads(t *testing.T) {
	fixture := newChecksPollFixture(t)
	fixture.checks("FAILURE", buildFailureAt)
	fixture.baseNodes = baseBuild("FAILURE")
	wantRecorded(t, pollMerge(t, fixture.poller), "pr-opened", "base-checks")
	fields := `"__typename":"CheckRun","name":"test","status":"COMPLETED","conclusion":"FAILURE","startedAt":"2026-12-01T09:01:30Z"`
	fixture.rollup += `,{` + fields + `,"workflowName":"CI"}`
	fixture.nodes += `,{` + fields + `,"isRequired":true,"checkSuite":{"workflowRun":{"databaseId":3,"workflow":{"name":"CI"}}}}`
	fixture.baseNodes += `,{"__typename":"CheckRun","name":"test","status":"COMPLETED","conclusion":"FAILURE","startedAt":"2026-12-01T08:00:00Z","checkSuite":{"workflowRun":{"databaseId":9,"workflow":{"name":"CI"}}}}`
	fixture.now = fixture.now.Add(time.Minute)
	wantRecorded(t, pollMerge(t, fixture.poller), "base-checks")
	current := slice(t, fixture.engine)
	if current.BaseRed == nil || !slices.Equal(current.BaseRed.Checks, []string{"build", "test"}) || openAsks(fixture) != 1 {
		t.Fatalf("a newly red check at the same heads must replace the ask: %+v, %d asks", current.BaseRed, openAsks(fixture))
	}
	if current.Rework || fixture.merges.reruns != 0 || len(checksFailures(t, fixture.engine)) != 0 {
		t.Fatal("the grown base-red set must still hold re-runs and rework", fixture.merges)
	}
	fixture.now = fixture.now.Add(time.Hour)
	wantRecorded(t, pollMerge(t, fixture.poller))
}

func TestPollBaseRedClearsWhenBaseTurnsGreen(t *testing.T) {
	fixture := newChecksPollFixture(t)
	fixture.checks("FAILURE", buildFailureAt)
	fixture.baseNodes = baseBuild("FAILURE")
	wantRecorded(t, pollMerge(t, fixture.poller), "pr-opened", "base-checks")
	fixture.baseNodes = baseBuild("SUCCESS")
	wantRecorded(t, pollMerge(t, fixture.poller), "base-checks", "checks")
	current := slice(t, fixture.engine)
	if openAsks(fixture) != 0 || current.BaseRed != nil {
		t.Fatalf("base-green must clear the ask: %+v", current.BaseRed)
	}
	if current.Status != flow.SliceStalled || !current.Rework || current.ReworkReason != flow.ResumeChecksFailed {
		t.Fatalf("a check green on the base is the PR's and follows the ordinary rework path: %s %v", current.Status, current.Rework)
	}
}

func TestPollBaseRedClearsWhenHeadTurnsGreenAtSameSHA(t *testing.T) {
	fixture := newChecksPollFixture(t)
	fixture.checks("SUCCESS", buildFailureAt)
	wantRecorded(t, pollMerge(t, fixture.poller), "pr-opened", "checks", "ready-for-review")
	fixture.now = fixture.now.Add(time.Minute)
	fixture.checks("FAILURE", fixture.now.Format(time.RFC3339))
	fixture.baseNodes = baseBuild("FAILURE")
	wantRecorded(t, pollMerge(t, fixture.poller), "base-checks")
	if current := slice(t, fixture.engine); current.BaseRed == nil || !current.PR.ChecksGreen || openAsks(fixture) != 1 {
		t.Fatalf("want a base-red ask over the earlier green record: %+v green=%v", current.BaseRed, current.PR.ChecksGreen)
	}
	fixture.now = fixture.now.Add(time.Minute)
	fixture.checks("SUCCESS", fixture.now.Format(time.RFC3339))
	wantRecorded(t, pollMerge(t, fixture.poller), "checks")
	if current := slice(t, fixture.engine); current.BaseRed != nil || openAsks(fixture) != 0 || !current.PR.ChecksGreen {
		t.Fatalf("a green head at the same SHA must clear the base-red ask: %+v, %d asks", current.BaseRed, openAsks(fixture))
	}
	fixture.now = fixture.now.Add(time.Hour)
	wantRecorded(t, pollMerge(t, fixture.poller))
}

func TestPollBaseRedClearsWhenHeadMoves(t *testing.T) {
	fixture := newChecksPollFixture(t)
	fixture.checks("FAILURE", buildFailureAt)
	fixture.baseNodes = baseBuild("FAILURE")
	wantRecorded(t, pollMerge(t, fixture.poller), "pr-opened", "base-checks")
	fixture.head = "ddd"
	fixture.checks("SUCCESS", fixture.now.Format(time.RFC3339))
	wantRecorded(t, pollMerge(t, fixture.poller), "pr-opened", "checks", "ready-for-review")
	if current := slice(t, fixture.engine); openAsks(fixture) != 0 || current.BaseRed != nil || current.PR.HeadSHA != "ddd" {
		t.Fatalf("head move must clear the base-red ask: %+v", current.BaseRed)
	}
}

func TestPollRedOnHeadOnlyFollowsOrdinaryPath(t *testing.T) {
	for name, base := range map[string]string{"green on base": baseBuild("SUCCESS"), "absent on base": ""} {
		t.Run(name, func(t *testing.T) {
			fixture := newChecksPollFixture(t)
			fixture.checks("FAILURE", buildFailureAt)
			fixture.baseNodes = base
			wantRecorded(t, pollMerge(t, fixture.poller), "pr-opened", "checks")
			wantChecksRework(t, fixture.engine, "")
			if fixture.baseReads != 1 || openAsks(fixture) != 0 {
				t.Fatal(fixture.baseReads, openAsks(fixture))
			}
			failing := checksFailures(t, fixture.engine)
			if len(failing) != 1 || string(failing[0]) != `{"checks":["build"],"signature":"build=FAILURE"}` {
				t.Fatalf("the failure must carry the provider's failing checks and signature: %s", failing)
			}
		})
	}
}

func TestPollBaseRedWaitsWhileBaseIsRunning(t *testing.T) {
	fixture := newChecksPollFixture(t)
	fixture.checks("FAILURE", buildFailureAt)
	fixture.baseNodes = `{"__typename":"CheckRun","name":"build","status":"IN_PROGRESS","startedAt":"2026-12-01T08:00:00Z","checkSuite":{"workflowRun":{"databaseId":9,"workflow":{"name":"CI"}}}}`
	res := pollMerge(t, fixture.poller)
	wantRecorded(t, res, "pr-opened", "base-checks")
	if !strings.Contains(strings.Join(res.Notes, "\n"), "still running on the base branch") || slice(t, fixture.engine).Rework || openAsks(fixture) != 0 {
		t.Fatal(res.Notes)
	}
	fixture.now = fixture.now.Add(time.Minute)
	wantRecorded(t, pollMerge(t, fixture.poller))
}

func TestPollBaseWaitGraceStartsAtFirstObservation(t *testing.T) {
	fixture := newChecksPollFixture(t)
	fixture.now = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	fixture.checks("FAILURE", buildFailureAt)
	fixture.baseNodes = `{"__typename":"CheckRun","name":"build","status":"IN_PROGRESS","startedAt":"2026-12-01T08:00:00Z","checkSuite":{"workflowRun":{"databaseId":9,"workflow":{"name":"CI"}}}}`
	first := pollMerge(t, fixture.poller)
	wantRecorded(t, first, "pr-opened", "base-checks")
	if len(first.BaseChecksStalled) != 0 || openAsks(fixture) != 0 {
		t.Fatal("a head job that ran past the grace must not pre-age the base wait", first.BaseChecksStalled, first.Notes)
	}
	if wait := slice(t, fixture.engine).BaseWait; wait == nil || !wait.Since.Equal(fixture.now) {
		t.Fatalf("the base wait must start at the first poll that sees it running: %+v", wait)
	}
	fixture.now = fixture.now.Add(flow.BaseWaitGrace - time.Second)
	quiet := pollMerge(t, fixture.poller)
	wantRecorded(t, quiet)
	if len(quiet.BaseChecksStalled) != 0 || openAsks(fixture) != 0 {
		t.Fatal("the base wait must hold quietly for the full grace", quiet.BaseChecksStalled)
	}
	fixture.now = fixture.now.Add(time.Second)
	stalled := pollMerge(t, fixture.poller)
	wantRecorded(t, stalled, "base-checks")
	if !slices.Equal(stalled.BaseChecksStalled, []string{"acme/app#7"}) || openAsks(fixture) != 1 {
		t.Fatal("the ask fires once the grace has passed since the first observation", stalled.BaseChecksStalled, openAsks(fixture))
	}
}

func TestPollInconclusiveBaseResultIsNotBaseRed(t *testing.T) {
	for _, conclusion := range []string{"CANCELLED", "TIMED_OUT", "STALE", "ACTION_REQUIRED"} {
		t.Run(conclusion, func(t *testing.T) {
			fixture := newChecksPollFixture(t)
			fixture.checks("FAILURE", buildFailureAt)
			fixture.baseNodes = baseBuild(conclusion)
			wantRecorded(t, pollMerge(t, fixture.poller), "pr-opened", "checks")
			wantChecksRework(t, fixture.engine, "")
			if current := slice(t, fixture.engine); current.BaseRed != nil || openAsks(fixture) != 0 {
				t.Fatalf("an inconclusive base run must not hide the PR's failure: %+v, %d asks", current.BaseRed, openAsks(fixture))
			}
		})
	}
}

func TestPollUnreadableBaseFailsClosed(t *testing.T) {
	for _, rerunFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("rerun before approval %v", rerunFirst), func(t *testing.T) {
			fixture := newChecksPollFixture(t)
			if rerunFirst {
				rerunBeforeApproval(t, fixture)
			}
			fixture.checks("FAILURE", buildFailureAt)
			fixture.baseError = fmt.Errorf("read failed: ghs_%s", strings.Repeat("x", 36))
			res := pollMerge(t, fixture.poller)
			wantRecorded(t, res, "pr-opened", "checks-incomplete")
			notes := strings.Join(res.Notes, "\n")
			if !slices.Equal(res.BaseChecksUnavailable, []string{"acme/app#7"}) || !strings.Contains(notes, "no re-run, no rework") || strings.Contains(notes, "ghs_") {
				t.Fatal(res.BaseChecksUnavailable, notes)
			}
			current := slice(t, fixture.engine)
			if current.Status != flow.SlicePROpen || current.Rework || current.ChecksRerun != nil || fixture.merges.reruns != 0 || openAsks(fixture) != 1 || !current.ChecksIncompleteAt("aaa") {
				t.Fatalf("an unreadable base result must fire neither re-run nor rework, and ask once: %s %v %+v", current.Status, current.Rework, fixture.merges)
			}
			wantRecorded(t, pollMerge(t, fixture.poller))
			if openAsks(fixture) != 1 {
				t.Fatalf("a second unreadable round asked again: %d asks", openAsks(fixture))
			}
			fixture.baseError = nil
			if rerunFirst {
				wantRecorded(t, pollMerge(t, fixture.poller), "checks-rerun", "checks-complete")
			} else {
				wantRecorded(t, pollMerge(t, fixture.poller), "checks", "checks-complete")
			}
			if current := slice(t, fixture.engine); current.ChecksIncomplete != nil || openAsks(fixture) != 0 {
				t.Fatalf("a complete report must clear the ask: %+v, %d asks", current.ChecksIncomplete, openAsks(fixture))
			}
		})
	}
}

func TestPollProviderWithoutBaseResultsFailsClosed(t *testing.T) {
	fixture := newChecksPollFixture(t)
	fixture.poller.Source = struct {
		branchOnlySource
		github.RequiredCheckReader
	}{branchOnlySource{fixture.gh}, fixture.gh}
	fixture.checks("FAILURE", buildFailureAt)
	res := pollMerge(t, fixture.poller)
	wantRecorded(t, res, "pr-opened", "checks-incomplete")
	if !slices.Equal(res.BaseChecksUnavailable, []string{"acme/app#7"}) || slice(t, fixture.engine).Rework || openAsks(fixture) != 1 {
		t.Fatal(res.BaseChecksUnavailable, res.Notes)
	}
}

func TestPollReworkGuardDoesNotRerunBaseRedHead(t *testing.T) {
	fixture := guardedFixture(t)
	fixture.baseNodes = baseBuild("FAILURE")
	res := pollMerge(t, fixture.poller)
	wantRecorded(t, res, "base-checks")
	if fixture.merges.reruns != 0 || !strings.Contains(strings.Join(res.Notes, "\n"), "rework loop guard held: base-branch results hold") {
		t.Fatal(fixture.merges, res.Notes)
	}
	if _, ok := claimGuarded(t, fixture); ok {
		t.Fatal("rework claimed at a base-red head")
	}
	fixture.baseNodes = baseBuild("SUCCESS")
	wantRecorded(t, pollMerge(t, fixture.poller), "base-checks", "rework-guard")
	if fixture.merges.reruns != 1 || openAsks(fixture) != 0 {
		t.Fatal("once the base is green the guard decides as before", fixture.merges, openAsks(fixture))
	}
}

func TestPollUnreadRequiredSetHoldsChecksRecord(t *testing.T) {
	fixture := newChecksPollFixture(t)
	fixture.checks("FAILURE", buildFailureAt)
	fixture.unavailable = true
	res := pollMerge(t, fixture.poller)
	wantRecorded(t, res, "pr-opened")
	if failing := checksFailures(t, fixture.engine); len(failing) != 0 || fixture.baseReads != 0 || slice(t, fixture.engine).Rework {
		t.Fatalf("an unread required set must record no failure and queue no rework: %s", failing)
	}
	if !strings.Contains(strings.Join(res.Notes, "\n"), "checks failed on aaa; rework push held: required checks could not be read") {
		t.Fatal(res.Notes)
	}
	fixture.unavailable = false
	wantRecorded(t, pollMerge(t, fixture.poller), "checks")
}

func TestBaseChecksRead(t *testing.T) {
	required := `{"__typename":"CheckRun","name":"build","status":"COMPLETED","conclusion":"FAILURE","startedAt":"2026-12-01T09:00:00Z","isRequired":true,"checkSuite":{"workflowRun":{"databaseId":1,"workflow":{"name":"CI"}}}},` +
		`{"__typename":"StatusContext","context":"policy","state":"ERROR","createdAt":"2026-12-01T09:00:00Z","isRequired":true},` +
		`{"__typename":"CheckRun","name":"lint","status":"COMPLETED","conclusion":"FAILURE","startedAt":"2026-12-01T09:00:00Z","isRequired":false,"checkSuite":{"workflowRun":{"databaseId":2,"workflow":{"name":"CI"}}}}`
	read := func(base string) (*github.Snapshot, error) {
		var queries []string
		gh := github.GH{Run: func(_ context.Context, args ...string) ([]byte, error) {
			query := strings.Join(args, " ")
			queries = append(queries, query)
			if strings.Contains(query, "isRequired") {
				return requiredNodesPage("aaa", required), nil
			}
			if args[1] == "repos/acme/app/contents/"+github.CheckRulesPath {
				return checkRulesFile("")
			}
			return []byte(base), nil
		}}
		snap := &github.Snapshot{Repo: "acme/app", Number: 7, HeadSHA: "aaa"}
		if err := gh.RequiredChecks(t.Context(), snap); err != nil {
			t.Fatal(err)
		}
		if snap.FailureSignature != "build=FAILURE, policy=ERROR" || !slices.Equal(snap.FailingChecks, []string{"build", "policy"}) {
			t.Fatal(snap.FailureSignature, snap.FailingChecks)
		}
		err := gh.BaseChecks(t.Context(), snap)
		if len(queries) != 3 || queries[1] != "api repos/acme/app/contents/"+github.CheckRulesPath || !strings.Contains(queries[2], "baseRef{target{oid") {
			t.Fatal(queries)
		}
		return snap, err
	}
	snap, err := read(string(baseNodesPage("aaa", baseHeadSHA, baseBuild("FAILURE")+`,{"__typename":"StatusContext","context":"policy","state":"SUCCESS","createdAt":"2026-12-01T08:00:00Z"}`)))
	want := []flow.BaseCheck{{Name: "build", State: flow.BaseCheckFailure}, {Name: "policy", State: flow.BaseCheckSuccess}}
	if err != nil || !snap.BaseBranchRead || snap.BaseBranchHead != baseHeadSHA || !slices.Equal(snap.BaseBranchChecks, want) {
		t.Fatal(snap.BaseBranchChecks, err)
	}
	for _, inconclusive := range []string{"CANCELLED", "TIMED_OUT", "STALE", "ACTION_REQUIRED"} {
		snap, err = read(string(baseNodesPage("aaa", baseHeadSHA, baseBuild(inconclusive)+`,{"__typename":"StatusContext","context":"policy","state":"ERROR","createdAt":"2026-12-01T08:00:00Z"}`)))
		want = []flow.BaseCheck{{Name: "build", State: flow.BaseCheckAbsent}, {Name: "policy", State: flow.BaseCheckAbsent}}
		if err != nil || !slices.Equal(snap.BaseBranchChecks, want) {
			t.Fatalf("an inconclusive %s base run or errored status must not read as red: %+v %v", inconclusive, snap.BaseBranchChecks, err)
		}
	}
	snap, err = read(string(baseNodesPage("aaa", baseHeadSHA, baseBuild("STARTUP_FAILURE")+`,{"__typename":"StatusContext","context":"policy","state":"FAILURE","createdAt":"2026-12-01T08:00:00Z"}`)))
	want = []flow.BaseCheck{{Name: "build", State: flow.BaseCheckFailure}, {Name: "policy", State: flow.BaseCheckFailure}}
	if err != nil || !slices.Equal(snap.BaseBranchChecks, want) {
		t.Fatal("a conclusive base failure reads as red", snap.BaseBranchChecks, err)
	}
	snap, err = read(`{"data":{"repository":{"pullRequest":{"headRefOid":"aaa","baseRef":{"target":{"oid":"` + baseHeadSHA + `","statusCheckRollup":null}}}}}}`)
	want = []flow.BaseCheck{{Name: "build", State: flow.BaseCheckAbsent}, {Name: "policy", State: flow.BaseCheckAbsent}}
	if err != nil || !snap.BaseBranchRead || !slices.Equal(snap.BaseBranchChecks, want) {
		t.Fatal("a base head with no checks reports every check absent", snap.BaseBranchChecks, err)
	}
	for name, response := range map[string]string{
		"no base ref":   `{"data":{"repository":{"pullRequest":{"headRefOid":"aaa","baseRef":null}}}}`,
		"head moved":    string(baseNodesPage("bbb", baseHeadSHA, "")),
		"graphql error": `{"errors":[{"message":"boom"}]}`,
		"no rollup":     `{"data":{"repository":{"pullRequest":{"headRefOid":"aaa","baseRef":{"target":{"oid":"` + baseHeadSHA + `"}}}}}}`,
		"bad base oid":  string(baseNodesPage("aaa", "not-a-sha", "")),
		"truncated":     `{"data":{"repository":{"pullRequest":{"headRefOid":"aaa","baseRef":{"target":{"oid":"` + baseHeadSHA + `","statusCheckRollup":{"contexts":{"pageInfo":{"hasNextPage":true},"nodes":[]}}}}}}}}`,
	} {
		if snap, err := read(response); err == nil || snap.BaseBranchRead {
			t.Fatalf("%s: want an unreadable base result, got %+v", name, snap.BaseBranchChecks)
		}
	}
}

func TestPollReworkRunCapStopsPushedRunsWithUnchangedFailures(t *testing.T) {
	fixture := newChecksPollFixture(t)
	fixture.checks("FAILURE", buildFailureAt)
	wantRecorded(t, pollMerge(t, fixture.poller), "pr-opened", "checks")
	for _, head := range []string{"bbb", "ccc"} {
		claim, ok := claimGuarded(t, fixture)
		if !ok {
			t.Fatalf("rework run before %s was not claimable", head)
		}
		fixture.now = fixture.now.Add(time.Minute)
		res, err := fixture.engine.Submit(t.Context(), "laptop", "", claim.RunID, "metronome/I1.1")
		must(t, res, err)
		fixture.head = head
		fixture.checks("FAILURE", fixture.now.Format(time.RFC3339))
		wantRecorded(t, pollMerge(t, fixture.poller), "pr-opened", "checks")
	}
	if streak := slice(t, fixture.engine).ChecksStreak; streak == nil || streak.Runs != 2 || streak.Signature != "build=FAILURE" {
		t.Fatalf("want two counted runs with an unchanged signature, got %+v", streak)
	}
	if _, ok := claimGuarded(t, fixture); ok {
		t.Fatal("a third rework run started with the same required checks failing")
	}
	result, err := fixture.engine.Tick(t.Context())
	must(t, result, err)
	if openAsks(fixture) != 1 {
		t.Fatalf("want one ask at the run cap, got %d", openAsks(fixture))
	}
}

func TestPollBaseWaitPastGraceRaisesOneAskInPollHealth(t *testing.T) {
	running := map[string]string{
		"in progress": `{"__typename":"CheckRun","name":"build","status":"IN_PROGRESS","startedAt":"2026-12-01T08:00:00Z","checkSuite":{"workflowRun":{"databaseId":9,"workflow":{"name":"CI"}}}}`,
		"queued":      `{"__typename":"CheckRun","name":"build","status":"QUEUED","checkSuite":{"workflowRun":{"databaseId":9,"workflow":{"name":"CI"}}}}`,
	}
	resolutions := map[string]func(fixture *checksPollFixture) []string{
		"base turns green": func(fixture *checksPollFixture) []string {
			fixture.baseNodes = baseBuild("SUCCESS")
			return []string{"base-checks", "checks"}
		},
		"base turns red": func(fixture *checksPollFixture) []string {
			fixture.baseNodes = baseBuild("FAILURE")
			return []string{"base-checks"}
		},
		"head moves": func(fixture *checksPollFixture) []string {
			fixture.head = "ddd"
			fixture.checks("SUCCESS", fixture.now.Format(time.RFC3339))
			return []string{"pr-opened", "checks", "ready-for-review"}
		},
	}
	for runningName, base := range running {
		for resolution, resolve := range resolutions {
			t.Run(runningName+", "+resolution, func(t *testing.T) {
				fixture := newChecksPollFixture(t)
				fixture.checks("FAILURE", buildFailureAt)
				fixture.baseNodes = base
				brief := pollMerge(t, fixture.poller)
				wantRecorded(t, brief, "pr-opened", "base-checks")
				if len(brief.BaseChecksStalled) != 0 || openAsks(fixture) != 0 {
					t.Fatal("a brief base wait must hold quietly", brief.BaseChecksStalled)
				}

				fixture.now = fixture.now.Add(flow.BaseWaitGrace)
				stalled := pollMerge(t, fixture.poller)
				wantRecorded(t, stalled, "base-checks")
				if !slices.Equal(stalled.BaseChecksStalled, []string{"acme/app#7"}) || !strings.Contains(strings.Join(stalled.Notes, "\n"), "still running past the 15m0s grace") {
					t.Fatal(stalled.BaseChecksStalled, stalled.Notes)
				}
				current := slice(t, fixture.engine)
				if current.BaseRed == nil || !current.BaseRed.Waiting || openAsks(fixture) != 1 {
					t.Fatalf("want one base-wait ask, got %+v and %d asks", current.BaseRed, openAsks(fixture))
				}
				for range 2 {
					fixture.now = fixture.now.Add(time.Hour)
					again := pollMerge(t, fixture.poller)
					wantRecorded(t, again)
					if !slices.Equal(again.BaseChecksStalled, []string{"acme/app#7"}) {
						t.Fatal("a still-stalled base wait must stay in poll health", again.BaseChecksStalled)
					}
				}
				if current := slice(t, fixture.engine); openAsks(fixture) != 1 || fixture.merges.reruns != 0 || len(checksFailures(t, fixture.engine)) != 0 || current.Rework {
					t.Fatal("a stalled base wait must keep one ask and queue no re-run or rework", openAsks(fixture), fixture.merges)
				}

				want := resolve(fixture)
				resolved := pollMerge(t, fixture.poller)
				wantRecorded(t, resolved, want...)
				if len(resolved.BaseChecksStalled) != 0 {
					t.Fatal(resolved.BaseChecksStalled)
				}
				current = slice(t, fixture.engine)
				if resolution == "base turns red" {
					if current.BaseRed == nil || current.BaseRed.Waiting || openAsks(fixture) != 1 {
						t.Fatalf("a base that turns red must hold one base-red ask: %+v, %d asks", current.BaseRed, openAsks(fixture))
					}
					return
				}
				if current.BaseRed != nil || openAsks(fixture) != 0 {
					t.Fatalf("the base-wait ask must clear: %+v, %d asks", current.BaseRed, openAsks(fixture))
				}
			})
		}
	}
}

func reworkStopAsk(fixture *checksPollFixture) (question string, n int) {
	fixture.engine.View(func(s *flow.State) {
		for _, f := range s.Flags {
			if !f.Closed && f.Subject.ID == "I1.1" && f.Ask == flow.AskDecide {
				question, n = f.Question, n+1
			}
		}
	})
	return question, n
}

func TestPollReworkBudgetStopsReworkAtCap(t *testing.T) {
	fixture := newChecksPollFixture(t)
	budget, window, runCap := 2, "1h", 10
	result, err := fixture.engine.SetMergeSettings(t.Context(), "operator", "", "default",
		flow.PartialMergeSettings{ReworkBudget: &budget, ReworkBudgetWindow: &window, ReworkRunCap: &runCap})
	must(t, result, err)
	fixture.checks("FAILURE", buildFailureAt)
	wantRecorded(t, pollMerge(t, fixture.poller), "pr-opened", "checks")
	for _, head := range []string{"bbb", "ccc"} {
		claim, ok := claimGuarded(t, fixture)
		if !ok {
			t.Fatalf("rework run before %s was not claimable", head)
		}
		fixture.now = fixture.now.Add(time.Minute)
		res, err := fixture.engine.Submit(t.Context(), "laptop", "", claim.RunID, "metronome/I1.1")
		must(t, res, err)
		fixture.head = head
		fixture.checks("FAILURE", fixture.now.Format(time.RFC3339))
		wantRecorded(t, pollMerge(t, fixture.poller), "pr-opened", "checks")
	}
	if _, ok := claimGuarded(t, fixture); ok {
		t.Fatal("a third rework run started within the window at a budget of 2")
	}
	for range 2 {
		result, err := fixture.engine.Tick(t.Context())
		must(t, result, err)
	}
	if question, n := reworkStopAsk(fixture); n != 1 || !strings.Contains(question, "rework budget") {
		t.Fatalf("want one budget ask, got %d: %q", n, question)
	}
}

func TestPollUnreadRequiredSetAfterReworkFailsClosed(t *testing.T) {
	fixture := newChecksPollFixture(t)
	fixture.checks("FAILURE", buildFailureAt)
	wantRecorded(t, pollMerge(t, fixture.poller), "pr-opened", "checks")
	claim, ok := claimGuarded(t, fixture)
	if !ok {
		t.Fatal("first rework run was not claimable")
	}
	fixture.now = fixture.now.Add(time.Minute)
	res, err := fixture.engine.Submit(t.Context(), "laptop", "", claim.RunID, "metronome/I1.1")
	must(t, res, err)
	fixture.head = "bbb"
	fixture.checks("FAILURE", fixture.now.Format(time.RFC3339))
	fixture.unavailable = true
	poll := pollMerge(t, fixture.poller)
	wantRecorded(t, poll, "pr-opened")
	if !strings.Contains(strings.Join(poll.Notes, "\n"), "checks failed on bbb; rework push held") || !strings.Contains(strings.Join(poll.Notes, "\n"), "no push") {
		t.Fatal(poll.Notes)
	}
	if _, ok := claimGuarded(t, fixture); ok {
		t.Fatal("rework started although the required set could not be read")
	}
}

func TestBaseChecksPreferUnfinishedRerunOverOlderCompletedRun(t *testing.T) {
	required := `{"__typename":"CheckRun","name":"build","status":"COMPLETED","conclusion":"FAILURE","startedAt":"2026-12-01T09:00:00Z","isRequired":true,"checkSuite":{"workflowRun":{"databaseId":1,"workflow":{"name":"CI"}}}}`
	read := func(base string) []flow.BaseCheck {
		gh := github.GH{Run: func(_ context.Context, args ...string) ([]byte, error) {
			if strings.Contains(strings.Join(args, " "), "isRequired") {
				return requiredNodesPage("aaa", required), nil
			}
			return baseNodesPage("aaa", baseHeadSHA, base), nil
		}}
		snap := &github.Snapshot{Repo: "acme/app", Number: 7, HeadSHA: "aaa"}
		if err := gh.RequiredChecks(t.Context(), snap); err != nil {
			t.Fatal(err)
		}
		if err := gh.BaseChecks(t.Context(), snap); err != nil {
			t.Fatal(err)
		}
		return snap.BaseBranchChecks
	}
	run := func(status, startedAt string) string {
		started := ""
		if startedAt != "" {
			started = fmt.Sprintf(`,"startedAt":%q`, startedAt)
		}
		return fmt.Sprintf(`{"__typename":"CheckRun","name":"build","status":%q%s,"checkSuite":{"workflowRun":{"databaseId":9,"workflow":{"name":"CI"}}}}`, status, started)
	}
	for name, tc := range map[string]struct {
		nodes string
		want  string
	}{
		"queued re-run without a start, listed after":  {baseBuild("FAILURE") + "," + run("QUEUED", ""), flow.BaseCheckPending},
		"queued re-run without a start, listed before": {run("QUEUED", "") + "," + baseBuild("FAILURE"), flow.BaseCheckPending},
		"re-run in progress since the failure":         {baseBuild("FAILURE") + "," + run("IN_PROGRESS", "2026-12-01T08:30:00Z"), flow.BaseCheckPending},
		"stuck run older than the failure":             {run("IN_PROGRESS", "2026-12-01T07:00:00Z") + "," + baseBuild("FAILURE"), flow.BaseCheckFailure},
		"completed re-run after the failure":           {baseBuild("FAILURE") + "," + strings.Replace(baseBuild("SUCCESS"), "08:00:00", "08:30:00", 1), flow.BaseCheckSuccess},
	} {
		if got := read(tc.nodes); len(got) != 1 || got[0].State != tc.want {
			t.Fatalf("%s: want build %s on the base, got %+v", name, tc.want, got)
		}
	}
}

func TestPollQueuedBaseRerunWaitsInsteadOfBaseRed(t *testing.T) {
	fixture := newChecksPollFixture(t)
	fixture.checks("FAILURE", buildFailureAt)
	fixture.baseNodes = baseBuild("FAILURE") + `,{"__typename":"CheckRun","name":"build","status":"QUEUED","checkSuite":{"workflowRun":{"databaseId":9,"workflow":{"name":"CI"}}}}`
	res := pollMerge(t, fixture.poller)
	wantRecorded(t, res, "pr-opened", "base-checks")
	if current := slice(t, fixture.engine); current.BaseRed != nil || current.BaseWait == nil || openAsks(fixture) != 0 ||
		!strings.Contains(strings.Join(res.Notes, "\n"), "still running on the base branch") {
		t.Fatalf("a queued base re-run must hold the quiet base wait, not raise a base-red ask: %+v %+v %v", current.BaseRed, current.BaseWait, res.Notes)
	}
}

func TestPollReworkGuardAsksOnceAtPushedRedHeadWhenBaseIsRed(t *testing.T) {
	fixture := pushedRedHead(t)
	fixture.baseNodes = baseBuild("FAILURE")
	wantRecorded(t, pollMerge(t, fixture.poller), "rework-guard")
	if fixture.merges.reruns != 0 || openAsks(fixture) != 1 {
		t.Fatalf("a pushed red head with a red base must ask once without a re-run: %v %d", fixture.merges, openAsks(fixture))
	}
	question := ""
	fixture.engine.View(func(s *flow.State) {
		for _, f := range s.Flags {
			if !f.Closed && f.Subject.ID == "I1.1" {
				question = f.Question
			}
		}
	})
	for _, want := range []string{"pushed a new head and ended", "bbb", "also red on the base branch at bbbbbbb"} {
		if !strings.Contains(question, want) {
			t.Fatalf("ask %q does not name %q", question, want)
		}
	}
	for range 2 {
		fixture.now = fixture.now.Add(time.Hour)
		wantRecorded(t, pollMerge(t, fixture.poller))
	}
	if fixture.merges.reruns != 0 || openAsks(fixture) != 1 {
		t.Fatal("later polls must not ask again or re-run", fixture.merges, openAsks(fixture))
	}
	if _, ok := claimGuarded(t, fixture); ok {
		t.Fatal("rework claimed while the ask is open")
	}
}

func TestPollReworkGuardAsksAtPushedRedHeadOnceBaseWaitPassesGrace(t *testing.T) {
	fixture := pushedRedHead(t)
	fixture.baseNodes = `{"__typename":"CheckRun","name":"build","status":"IN_PROGRESS","startedAt":"2026-12-01T08:00:00Z","checkSuite":{"workflowRun":{"databaseId":9,"workflow":{"name":"CI"}}}}`
	quiet := pollMerge(t, fixture.poller)
	wantRecorded(t, quiet, "base-checks")
	if openAsks(fixture) != 0 || !strings.Contains(strings.Join(quiet.Notes, "\n"), "base-branch results hold re-runs and rework (wait)") {
		t.Fatal("a running base must hold quietly within the grace", quiet.Notes)
	}
	fixture.now = fixture.now.Add(flow.BaseWaitGrace)
	wantRecorded(t, pollMerge(t, fixture.poller), "rework-guard")
	if fixture.merges.reruns != 0 || openAsks(fixture) != 1 {
		t.Fatalf("a base still running past the grace must ask once: %v %d", fixture.merges, openAsks(fixture))
	}
	fixture.now = fixture.now.Add(time.Hour)
	wantRecorded(t, pollMerge(t, fixture.poller))
	if openAsks(fixture) != 1 {
		t.Fatal("a later poll must not ask again", openAsks(fixture))
	}
}

func TestPollReworkGuardPushedHeadBaseWaitGraceRunsFromFirstObservation(t *testing.T) {
	fixture := pushedRedHead(t)
	runEnded := slice(t, fixture.engine).StalledAt
	fixture.baseNodes = `{"__typename":"CheckRun","name":"build","status":"IN_PROGRESS","startedAt":"2026-12-01T09:18:00Z","checkSuite":{"workflowRun":{"databaseId":9,"workflow":{"name":"CI"}}}}`
	fixture.now = runEnded.Add(flow.BaseWaitGrace + 5*time.Minute)
	first := pollMerge(t, fixture.poller)
	wantRecorded(t, first, "base-checks")
	current := slice(t, fixture.engine)
	since, seen := current.BaseWaitSince("bbb", current.BaseWait.BaseSHA, []flow.BaseCheck{{Name: "build", State: flow.BaseCheckPending}})
	if openAsks(fixture) != 0 || !seen || !since.Equal(fixture.now) || !current.ReworkGuardHeld() {
		t.Fatalf("a base first seen running after the run ended must hold without an ask, its grace starting now: %v %v %d %+v", since, seen, openAsks(fixture), current.BaseWait)
	}
	fixture.now = since.Add(flow.BaseWaitGrace - time.Minute)
	wantRecorded(t, pollMerge(t, fixture.poller))
	if held := slice(t, fixture.engine); openAsks(fixture) != 0 || !held.ReworkGuardHeld() {
		t.Fatal("no ask before the grace from the first observation has passed", openAsks(fixture))
	}
	fixture.now = since.Add(flow.BaseWaitGrace)
	wantRecorded(t, pollMerge(t, fixture.poller), "rework-guard")
	if fixture.merges.reruns != 0 || openAsks(fixture) != 1 {
		t.Fatalf("a base still running a grace after its first observation must ask once: %v %d", fixture.merges, openAsks(fixture))
	}
}
