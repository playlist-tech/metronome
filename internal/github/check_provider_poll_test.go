package github_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/github"
)

type reportingProvider struct {
	github.Source
	reports   []flow.CheckReport
	failedAt  time.Time
	requests  []github.RerunRequest
	baseState string
	baseErr   error
}

func (provider *reportingProvider) RequiredChecks(_ context.Context, snap *github.Snapshot) error {
	snap.ChecksRead, snap.AnyRequired, snap.HeadChecks, snap.FailedAt = true, true, github.ChecksFailure, provider.failedAt
	snap.RerunScope = github.RerunScope{Scoped: true}
	snap.FailingChecks, snap.RequiredPending, snap.FailureSignature = nil, nil, ""
	for _, report := range provider.reports {
		snap.FailingChecks = append(snap.FailingChecks, report.Name)
		snap.FailureSignature = report.Name + "=" + report.Signature
	}
	snap.SetCheckReports(slices.Clone(provider.reports))
	return nil
}

func (provider *reportingProvider) BaseChecks(_ context.Context, snap *github.Snapshot) error {
	if provider.baseErr != nil {
		return provider.baseErr
	}
	reportBase(snap, provider.baseState)
	return nil
}

func reportBase(snap *github.Snapshot, state string) {
	snap.BaseBranchRead, snap.BaseBranchHead, snap.BaseBranchChecks = true, baseHeadSHA, nil
	for _, report := range snap.CheckReports {
		if report.Required && report.State == flow.BaseCheckFailure {
			snap.BaseBranchChecks = append(snap.BaseBranchChecks, flow.BaseCheck{Name: report.Name, State: state})
		}
	}
}

func (provider *reportingProvider) RerunChecks(_ context.Context, req github.RerunRequest) error {
	provider.requests = append(provider.requests, req)
	return nil
}

func providerFixture(t *testing.T, report flow.CheckReport) (*checksPollFixture, *reportingProvider) {
	t.Helper()
	fixture := newChecksPollFixture(t)
	fixture.checks("FAILURE", buildFailureAt)
	report.Required, report.State = true, flow.BaseCheckFailure
	provider := &reportingProvider{Source: branchOnlySource{fixture.gh}, reports: []flow.CheckReport{report}, failedAt: fixture.now.Add(-time.Minute),
		baseState: flow.BaseCheckSuccess}
	fixture.poller.Source = provider
	return fixture, provider
}

func TestPollRerunsANonActionsCheckTheProviderReportsRerunnable(t *testing.T) {
	fixture, provider := providerFixture(t, flow.CheckReport{Name: "external-ci", Signature: "FAILURE", Rerun: flow.RerunCapable})
	rerunBeforeApproval(t, fixture)
	wantRecorded(t, pollMerge(t, fixture.poller), "pr-opened", "checks-rerun")
	if len(provider.requests) != 1 || fixture.merges.reruns != 0 {
		t.Fatalf("the provider's re-run action must be used, not the Actions fallback: %+v, %d", provider.requests, fixture.merges.reruns)
	}
	req := provider.requests[0]
	if req.Repo != "acme/app" || req.HeadSHA != "aaa" || len(req.Checks) != 1 || req.Checks[0].Name != "external-ci" || req.Checks[0].Actions {
		t.Fatalf("%+v", req)
	}
	if current := slice(t, fixture.engine); current.ChecksRerun == nil || current.ChecksRerun.HeadSHA != "aaa" || current.Rework {
		t.Fatalf("the tracker must record its one re-run for the head: %+v", current.ChecksRerun)
	}
	wantRecorded(t, pollMerge(t, fixture.poller))
	if len(provider.requests) != 1 {
		t.Fatal("a head is re-run once")
	}
}

func TestPollProviderThatCannotRerunQueuesReworkWithItsReason(t *testing.T) {
	fixture, provider := providerFixture(t, flow.CheckReport{Name: "external-ci", Signature: "FAILURE", Rerun: flow.RerunNotCapable,
		RerunReason: "the external suite offers no re-run"})
	rerunBeforeApproval(t, fixture)
	wantRecorded(t, pollMerge(t, fixture.poller), "pr-opened", "checks")
	wantChecksRework(t, fixture.engine, "re-run not possible: external-ci: the external suite offers no re-run")
	if len(provider.requests) != 0 || fixture.merges.reruns != 0 {
		t.Fatal("nothing may be re-run", provider.requests, fixture.merges.reruns)
	}
}

func TestPollUnreadRerunCapabilityAsksOnceAndActsNot(t *testing.T) {
	for _, rerunFirst := range []bool{false, true} {
		fixture, provider := providerFixture(t, flow.CheckReport{Name: "external-ci", Signature: "FAILURE", Rerun: flow.RerunUnread})
		if rerunFirst {
			rerunBeforeApproval(t, fixture)
		}
		wantRecorded(t, pollMerge(t, fixture.poller), "pr-opened", "checks-incomplete")
		wantRecorded(t, pollMerge(t, fixture.poller))
		current := slice(t, fixture.engine)
		if current.Rework || current.ChecksRerun != nil || current.PR.ChecksRecorded || len(provider.requests) != 0 || openAsks(fixture) != 1 || !current.ChecksIncompleteAt("aaa") {
			t.Fatalf("an unread capability must fire no re-run and no rework and ask once (rerun first %v): %+v %d asks", rerunFirst, current, openAsks(fixture))
		}
	}
}

func TestPollSignatureMatchedFailureRerunsOncePerHead(t *testing.T) {
	fixture := newChecksPollFixture(t)
	fixture.rules = `{"failure_signatures":[{"id":"build-flake","check":"build","conclusion":"FAILURE"}]}`
	fixture.checks("FAILURE", buildFailureAt)
	wantRecorded(t, pollMerge(t, fixture.poller), "pr-opened", "checks-rerun")
	current := slice(t, fixture.engine)
	if fixture.merges.reruns != 1 || current.ChecksRerun == nil || !current.ChecksRerun.Signatures || current.Rework || len(current.ChecksRerun.Runs) == 0 {
		t.Fatalf("a failure matching the repository's signature rule must be re-run once with the default setting: %+v %d", current.ChecksRerun, fixture.merges.reruns)
	}
	wantRecorded(t, pollMerge(t, fixture.poller))
	fixture.checks("FAILURE", "2026-12-01T09:05:00Z")
	wantRecorded(t, pollMerge(t, fixture.poller), "checks")
	wantChecksRework(t, fixture.engine, "failed again after re-run")
	if fixture.merges.reruns != 1 {
		t.Fatal("the head's one re-run is spent", fixture.merges.reruns)
	}
}

func TestPollUnmatchedFailureKeepsTheReworkSetting(t *testing.T) {
	fixture := newChecksPollFixture(t)
	fixture.rules = `{"failure_signatures":[{"id":"lint-flake","check":"lint"}]}`
	fixture.checks("FAILURE", buildFailureAt)
	wantRecorded(t, pollMerge(t, fixture.poller), "pr-opened", "checks")
	wantChecksRework(t, fixture.engine, "")
	if fixture.merges.reruns != 0 {
		t.Fatal("a failure no repository rule matches is not re-run under the default setting")
	}
}

func TestPollUnreadableSignatureRulesAskOnceAndActNot(t *testing.T) {
	fixture := newChecksPollFixture(t)
	fixture.rulesError = errors.New("gh: Server Error (HTTP 500)")
	fixture.checks("FAILURE", buildFailureAt)
	res := pollMerge(t, fixture.poller)
	wantRecorded(t, res, "pr-opened", "checks-incomplete")
	if !slices.Equal(res.RequiredChecksUnavailable, []string{"acme/app#7"}) {
		t.Fatal(res.RequiredChecksUnavailable, res.Notes)
	}
	asks := 0
	fixture.engine.View(func(s *flow.State) {
		for _, f := range s.Flags {
			if !f.Closed && f.Subject.ID == "I1.1" && f.Ask == flow.AskDecide && strings.Contains(f.Question, "failure-signature rules could not be read") {
				asks++
			}
		}
	})
	current := slice(t, fixture.engine)
	if asks != 1 || current.Rework || current.PR.ChecksRecorded || fixture.merges.reruns != 0 {
		t.Fatalf("an unreadable signature must fire no re-run and no rework and ask once: %d asks %+v", asks, current)
	}
	wantRecorded(t, pollMerge(t, fixture.poller))
	fixture.rulesError = nil
	wantRecorded(t, pollMerge(t, fixture.poller), "checks", "checks-complete")
	wantChecksRework(t, fixture.engine, "")
	if openAsks(fixture) != 0 {
		t.Fatal("a complete report clears the ask")
	}
}

func TestPollUnreadableSignatureRulesBehindABaseHoldAskNoIncompleteReport(t *testing.T) {
	running := `{"__typename":"CheckRun","name":"build","status":"IN_PROGRESS","startedAt":"2026-12-01T08:00:00Z","checkSuite":{"workflowRun":{"databaseId":9,"workflow":{"name":"CI"}}}}`
	for _, test := range []struct {
		name, base string
		asks       int
	}{
		{"base red", baseBuild("FAILURE"), 1},
		{"base running", running, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newChecksPollFixture(t)
			fixture.rulesError = errors.New("gh: Server Error (HTTP 500)")
			fixture.checks("FAILURE", buildFailureAt)
			fixture.baseNodes = test.base
			wantRecorded(t, pollMerge(t, fixture.poller), "pr-opened", "base-checks")
			current := slice(t, fixture.engine)
			if current.ChecksIncomplete != nil || openAsks(fixture) != test.asks {
				t.Fatalf("a base hold already withholds every action, so the incomplete report must not ask too: %+v, %d asks", current.ChecksIncomplete, openAsks(fixture))
			}
			if current.Rework || current.PR.ChecksRecorded || fixture.merges.reruns != 0 {
				t.Fatalf("the base hold must still fire no re-run and no rework: %+v", current)
			}
			fixture.now = fixture.now.Add(time.Minute)
			wantRecorded(t, pollMerge(t, fixture.poller))
		})
	}
}

func TestPollProviderBaseRedHoldsAndAsksOnce(t *testing.T) {
	fixture, provider := providerFixture(t, flow.CheckReport{Name: "external-ci", Signature: "FAILURE", Rerun: flow.RerunCapable})
	rerunBeforeApproval(t, fixture)
	provider.baseState = flow.BaseCheckFailure
	res := pollMerge(t, fixture.poller)
	wantRecorded(t, res, "pr-opened", "base-checks")
	current := slice(t, fixture.engine)
	if current.BaseRed == nil || !slices.Equal(current.BaseRed.Checks, []string{"external-ci"}) || openAsks(fixture) != 1 {
		t.Fatalf("a provider's base-red check must raise the base-red ask: %+v, %d asks", current.BaseRed, openAsks(fixture))
	}
	if current.Rework || current.ChecksRerun != nil || len(provider.requests) != 0 || fixture.merges.reruns != 0 {
		t.Fatalf("a check also red on the base must be neither re-run nor reworked: %+v %+v", current, provider.requests)
	}
}

func TestPollProviderUnreadBaseAsksAndActsNot(t *testing.T) {
	fixture, provider := providerFixture(t, flow.CheckReport{Name: "external-ci", Signature: "FAILURE", Rerun: flow.RerunCapable})
	rerunBeforeApproval(t, fixture)
	provider.baseErr = errors.New("external base results unavailable")
	res := pollMerge(t, fixture.poller)
	wantRecorded(t, res, "pr-opened", "checks-incomplete")
	current := slice(t, fixture.engine)
	if !slices.Equal(res.BaseChecksUnavailable, []string{"acme/app#7"}) || !current.ChecksIncompleteAt("aaa") || openAsks(fixture) != 1 {
		t.Fatalf("an unread base for a provider's report must ask once: %v %+v %d asks", res.BaseChecksUnavailable, current.ChecksIncomplete, openAsks(fixture))
	}
	if current.Rework || current.ChecksRerun != nil || len(provider.requests) != 0 {
		t.Fatalf("an unread base must fire no re-run and no rework: %+v %+v", current, provider.requests)
	}
}

func TestPollIncompleteReportAsksAgainAfterAClearAtTheSameHead(t *testing.T) {
	fixture, provider := providerFixture(t, flow.CheckReport{Name: "external-ci", Signature: "FAILURE", Rerun: flow.RerunCapable})
	rerunBeforeApproval(t, fixture)
	provider.baseErr = errors.New("external base results unavailable")
	wantRecorded(t, pollMerge(t, fixture.poller), "pr-opened", "checks-incomplete")
	provider.baseErr, provider.baseState = nil, flow.BaseCheckFailure
	wantRecorded(t, pollMerge(t, fixture.poller), "base-checks", "checks-complete")
	if slice(t, fixture.engine).ChecksIncomplete != nil {
		t.Fatal("a complete report clears the incomplete ask")
	}
	provider.baseErr = errors.New("external base results unavailable")
	wantRecorded(t, pollMerge(t, fixture.poller), "checks-incomplete")
	current := slice(t, fixture.engine)
	if !current.ChecksIncompleteAt("aaa") || current.Rework || len(provider.requests) != 0 {
		t.Fatalf("an incomplete report after a clear at the same head must raise a new ask: %+v", current.ChecksIncomplete)
	}
}

func TestPollIncompleteReportOnADraftAsksOnceAndHoldsItsRework(t *testing.T) {
	fixture := newChecksPollFixture(t)
	fixture.rulesError = errors.New("gh: Server Error (HTTP 500)")
	fixture.checks("FAILURE", buildFailureAt)
	fixture.draft = true
	res := pollMerge(t, fixture.poller)
	wantRecorded(t, res, "pr-opened", "checks-incomplete")
	if current := slice(t, fixture.engine); !current.ChecksIncompleteAt("aaa") || openAsks(fixture) != 1 || current.Rework || current.PR.ChecksRecorded || fixture.merges.reruns != 0 {
		t.Fatalf("a draft's checks-failed rework is withheld by the incomplete report, so it asks once: %+v %d asks", current.ChecksIncomplete, openAsks(fixture))
	}
	if !slices.Equal(res.RequiredChecksUnavailable, []string{"acme/app#7"}) {
		t.Fatal("the incomplete report is still reported as unavailable", res.RequiredChecksUnavailable)
	}
	for _, draft := range []bool{false, true} {
		fixture.draft = draft
		wantRecorded(t, pollMerge(t, fixture.poller))
		if current := slice(t, fixture.engine); !current.ChecksIncompleteAt("aaa") || openAsks(fixture) != 1 || current.Rework {
			t.Fatalf("a draft toggle at the same head with the report still incomplete keeps the one ask (draft %t): %+v %d asks", draft, current.ChecksIncomplete, openAsks(fixture))
		}
	}
	fixture.rulesError = nil
	wantRecorded(t, pollMerge(t, fixture.poller), "checks", "checks-complete")
	wantChecksRework(t, fixture.engine, "")
	if openAsks(fixture) != 0 {
		t.Fatal("a complete report clears the ask")
	}
}

func TestPollIncompleteReportKeepsItsAskThroughUnknownMergeability(t *testing.T) {
	fixture, provider := providerFixture(t, flow.CheckReport{Name: "external-ci", Signature: "FAILURE", Rerun: flow.RerunCapable})
	rerunBeforeApproval(t, fixture)
	provider.baseErr = errors.New("external base results unavailable")
	wantRecorded(t, pollMerge(t, fixture.poller), "pr-opened", "checks-incomplete")
	fixture.unknown = true
	wantRecorded(t, pollMerge(t, fixture.poller))
	if current := slice(t, fixture.engine); !current.ChecksIncompleteAt("aaa") || openAsks(fixture) != 1 {
		t.Fatalf("a transient UNKNOWN mergeability with the report still incomplete keeps the one ask: %+v %d asks", current.ChecksIncomplete, openAsks(fixture))
	}
	fixture.unknown = false
	wantRecorded(t, pollMerge(t, fixture.poller))
	current := slice(t, fixture.engine)
	if !current.ChecksIncompleteAt("aaa") || openAsks(fixture) != 1 || current.Rework || len(provider.requests) != 0 {
		t.Fatalf("mergeability settling asks no second time at the same head: %+v %d asks", current.ChecksIncomplete, openAsks(fixture))
	}
}

func TestPollIncompleteReportWhileInReworkAsksNot(t *testing.T) {
	fixture := newChecksPollFixture(t)
	fixture.checks("FAILURE", buildFailureAt)
	wantRecorded(t, pollMerge(t, fixture.poller), "pr-opened", "checks")
	wantChecksRework(t, fixture.engine, "")
	fixture.rulesError = errors.New("gh: Server Error (HTTP 500)")
	wantRecorded(t, pollMerge(t, fixture.poller))
	if current := slice(t, fixture.engine); current.ChecksIncomplete != nil || openAsks(fixture) != 0 {
		t.Fatalf("a slice already queued for rework has no action at the head for the report to withhold: %+v %d asks", current.ChecksIncomplete, openAsks(fixture))
	}
}
