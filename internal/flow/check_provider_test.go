package flow_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

func failingReport(name string, mutate func(*flow.CheckReport)) flow.CheckReport {
	report := flow.CheckReport{Name: name, Required: true, State: flow.BaseCheckFailure, Signature: "FAILURE", Rerun: flow.RerunCapable, Actions: true}
	if mutate != nil {
		mutate(&report)
	}
	return report
}

func TestDecideRerunIsTheSameForEveryProvider(t *testing.T) {
	notActions := func(report *flow.CheckReport) { report.Actions = false }
	cannot := func(report *flow.CheckReport) {
		report.Actions, report.Rerun, report.RerunReason = false, flow.RerunNotCapable, "the suite has no re-run API"
	}
	for _, test := range []struct {
		name    string
		reports []flow.CheckReport
		kind    string
		checks  []string
		reason  string
	}{
		{"actions runs re-run", []flow.CheckReport{failingReport("build", nil)}, flow.RerunDecisionRerun, []string{"build"}, ""},
		{"a non-Actions check reported rerunnable re-runs", []flow.CheckReport{failingReport("external-ci", notActions), failingReport("build", nil)},
			flow.RerunDecisionRerun, []string{"build", "external-ci"}, ""},
		{"a check the provider cannot re-run records the provider's reason", []flow.CheckReport{failingReport("build", nil), failingReport("policy", cannot)},
			flow.RerunDecisionNotCapable, []string{"policy"}, "re-run not possible: policy: the suite has no re-run API"},
		{"an unread capability is incomplete", []flow.CheckReport{failingReport("policy", cannot), failingReport("build", func(report *flow.CheckReport) { report.Rerun = flow.RerunUnread })},
			flow.RerunDecisionIncomplete, []string{"build"}, "failure signature or re-run capability unread for build"},
		{"an unread signature is incomplete", []flow.CheckReport{failingReport("build", func(report *flow.CheckReport) { report.Signature = "" })},
			flow.RerunDecisionIncomplete, []string{"build"}, "failure signature or re-run capability unread for build"},
		{"passing and non-required checks do not count", []flow.CheckReport{
			{Name: "lint", State: flow.BaseCheckFailure, Rerun: flow.RerunNotCapable},
			{Name: "build", Required: true, State: flow.BaseCheckSuccess, Rerun: flow.RerunUnread},
		}, "", nil, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			decision := flow.DecideRerun(test.reports)
			if decision.Kind != test.kind || !slices.Equal(decision.Checks, test.checks) || decision.Reason != test.reason {
				t.Fatalf("%+v", decision)
			}
		})
	}
}

func TestSignatureRulesNeedEveryFailingCheckMatched(t *testing.T) {
	matched := func(rule string) func(*flow.CheckReport) {
		return func(report *flow.CheckReport) { report.SignatureRule = rule }
	}
	if rules := flow.SignatureRules([]flow.CheckReport{failingReport("test", matched("go-flake")), failingReport("e2e", matched("browser-flake"))}); !slices.Equal(rules, []string{"browser-flake", "go-flake"}) {
		t.Fatal(rules)
	}
	if rules := flow.SignatureRules([]flow.CheckReport{failingReport("test", matched("go-flake")), failingReport("build", nil)}); rules != nil {
		t.Fatal("a failure no rule matches must not be re-run for a signature", rules)
	}
	if rules := flow.SignatureRules(nil); rules != nil {
		t.Fatal(rules)
	}
}

func TestChecksIncompleteRaisesOneAskPerHead(t *testing.T) {
	h, id, head := inReview(t)
	report := flow.ChecksIncompleteRequest{SliceID: id, HeadSHA: head, Detail: "failure signature or re-run capability unread for build"}
	wantEventTypes(t, h.ok(h.eng.ChecksReportIncomplete(ctx(), "github", "", report)), flow.EvFlagRaised, flow.EvChecksIncompleteRaised)
	asks := openDecideAsks(h, id)
	if len(asks) != 1 || asks[0].Owner != "pat" || !strings.Contains(asks[0].Question, "unread for build") || !strings.Contains(asks[0].Question, "no re-run, no rework") {
		t.Fatalf("want one incomplete-report ask to the owner, got %+v", asks)
	}
	if sl := h.slice(id); !sl.ChecksIncompleteAt(head) || sl.Rework || sl.ChecksRerun != nil {
		t.Fatalf("an incomplete report must take no automatic action: %+v", sl)
	}
	_, err := h.eng.ChecksReportIncomplete(ctx(), "github", "", report)
	wantCode(t, err, flow.CodeConflict)
	if len(openDecideAsks(h, id)) != 1 {
		t.Fatal("a repeated incomplete report must not ask again")
	}

	h.ok(h.eng.ChecksReportComplete(ctx(), "github", "", id, head, ""))
	if len(openDecideAsks(h, id)) != 0 || h.slice(id).ChecksIncomplete != nil {
		t.Fatal("a complete report must clear the ask")
	}
	_, err = h.eng.ChecksReportComplete(ctx(), "github", "", id, head, "")
	wantCode(t, err, flow.CodeConflict)

	h.ok(h.eng.ChecksReportIncomplete(ctx(), "github", "", report))
	flagID := h.slice(id).ChecksIncomplete.FlagID
	h.ok(h.eng.ChecksReportComplete(ctx(), "github", "", id, head, "no automatic action withheld"))
	var answer string
	h.eng.View(func(s *flow.State) { answer = s.Flags[flagID].Answer })
	if h.slice(id).ChecksIncomplete != nil || !strings.Contains(answer, "no automatic action withheld") {
		t.Fatalf("a clear must close the ask with the reason given: %q", answer)
	}

	h.ok(h.eng.ChecksReportIncomplete(ctx(), "github", "", report))
	h.newHead(id, "sha-next")
	if len(openDecideAsks(h, id)) != 0 || h.slice(id).ChecksIncomplete != nil {
		t.Fatal("a head move must clear the ask")
	}
	_, err = h.eng.ChecksReportIncomplete(ctx(), "github", "", flow.ChecksIncompleteRequest{SliceID: id, HeadSHA: "sha-next"})
	wantCode(t, err, flow.CodeInvalid)
	for _, event := range []string{flow.EvChecksIncompleteRaised, flow.EvChecksIncompleteCleared} {
		if !flow.KnownEventType(event) {
			t.Fatal("replay must know", event)
		}
	}
}

func TestChecksIncompleteDoesNotHoldNonChecksRework(t *testing.T) {
	for _, reason := range []string{flow.ResumeConflictsWithBase, flow.ResumeBehindBase} {
		t.Run(reason, func(t *testing.T) {
			h, id, head := inReview(t)
			h.ok(h.eng.ChecksReportIncomplete(ctx(), "github", "", flow.ChecksIncompleteRequest{SliceID: id, HeadSHA: head, Detail: "the failure-signature rules could not be read"}))
			h.ok(h.eng.PRRework(ctx(), "github", "", id, head, reason, "rework", flow.ReworkOutcome{}))
			var view flow.Slice
			h.eng.View(func(s *flow.State) { view = s.SliceView(id) })
			if !view.Rework || view.ReworkReason != reason || len(view.HoldAsks) != 0 {
				t.Fatalf("the incomplete-report ask must not hold %s rework: rework=%v %s %+v", reason, view.Rework, view.ReworkReason, view.HoldAsks)
			}
			if h.claim("fixer").SliceID != id {
				t.Fatalf("%s rework must stay claimable while the report is incomplete", reason)
			}
			if asks := openDecideAsks(h, id); len(asks) != 1 {
				t.Fatalf("the incomplete-report ask stays open for the owner: %+v", asks)
			}
		})
	}
}

func TestChecksIncompleteHoldsQueuedChecksRework(t *testing.T) {
	h, id, head := inReview(t)
	h.ok(h.eng.ChecksCompleted(ctx(), "github", "", id, head, false))
	h.ok(h.eng.ChecksReportIncomplete(ctx(), "github", "", flow.ChecksIncompleteRequest{SliceID: id, HeadSHA: head, Detail: "the failure-signature rules could not be read"}))
	flagID := h.slice(id).ChecksIncomplete.FlagID
	var view flow.Slice
	h.eng.View(func(s *flow.State) { view = s.SliceView(id) })
	if !view.Rework || view.ReworkReason != flow.ResumeChecksFailed || len(view.HoldAsks) != 1 || view.HoldAsks[0].ID != flagID {
		t.Fatalf("the incomplete-report ask must hold checks rework: rework=%v %s %+v", view.Rework, view.ReworkReason, view.HoldAsks)
	}
	_, err := h.eng.Claim(ctx(), "fixer", "", "fixer", "", "")
	wantCode(t, err, flow.CodeNoWork)
}

func TestChecksRerunRecordsTheRunsItRerunAndReplaysThem(t *testing.T) {
	h, id, head := inReview(t)
	failedAt := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	h.ok(h.eng.ChecksRerunForRuns(ctx(), "github", "", id, head, failedAt, []string{"go-flake"}, []int64{47120291675}))
	if attempt := h.slice(id).ChecksRerun; attempt == nil || !slices.Equal(attempt.Runs, []int64{47120291675}) {
		t.Fatalf("the re-run must record the runs it re-ran: %+v", attempt)
	}
	h.eng = h.reload()
	if attempt := h.slice(id).ChecksRerun; attempt == nil || !slices.Equal(attempt.Runs, []int64{47120291675}) {
		t.Fatalf("the recorded runs must survive a replay: %+v", attempt)
	}
}

func TestSignatureMatchedFailureRerunsOncePerHeadWithReworkSetting(t *testing.T) {
	h, id, head := inReview(t)
	failedAt := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	_, err := h.eng.ChecksRerunRequested(ctx(), "github", "", id, head, failedAt)
	wantCode(t, err, flow.CodeConflict)
	wantEventTypes(t, h.ok(h.eng.ChecksRerunForSignatures(ctx(), "github", "", id, head, failedAt, []string{"go-flake"})), flow.EvChecksRerunRequested)
	if attempt := h.slice(id).ChecksRerun; attempt == nil || attempt.HeadSHA != head || !attempt.Signatures || !attempt.FailedAt.Equal(failedAt) {
		t.Fatalf("the signature re-run must be recorded at the head: %+v", attempt)
	}
	_, err = h.eng.ChecksRerunForSignatures(ctx(), "github", "", id, head, failedAt, []string{"go-flake"})
	wantCode(t, err, flow.CodeConflict)
}
