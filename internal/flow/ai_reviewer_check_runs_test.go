package flow_test

import (
	"bytes"
	"reflect"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
)

func checkRunsPartial(on bool) flow.PartialReviewSettings {
	return flow.PartialReviewSettings{AIReviewerCheckRuns: &on}
}

func TestAIReviewerCheckRunsSetting(t *testing.T) {
	h := newHarness(t, nil)
	check := func(want bool, source string) {
		t.Helper()
		view := workstreamView(h.reload(), "default")
		if view.Review.AIReviewerCheckRuns != want || view.Sources["review.ai_reviewer_check_runs"] != source {
			t.Fatalf("check runs %v from %q, want %v from %q", view.Review.AIReviewerCheckRuns, view.Sources["review.ai_reviewer_check_runs"], want, source)
		}
	}
	check(false, flow.SettingSourceBuiltIn)
	result := h.ok(h.eng.SetReviewSettings(ctx(), "operator", "check-runs-on", "default", checkRunsPartial(true)))
	wantEventTypes(t, result, flow.EvWorkstreamReviewSet)
	if data := string(result.Events[0].Data); !strings.Contains(data, `"ai_reviewer_check_runs":true`) {
		t.Fatalf("on event %s", data)
	}
	check(true, flow.SettingSourceWorkstream)
	result = h.ok(h.eng.SetReviewSettings(ctx(), "operator", "check-runs-off", "default", checkRunsPartial(false)))
	if data := string(result.Events[0].Data); strings.Contains(data, `"ai_reviewer_check_runs":`) {
		t.Fatalf("off event %s", data)
	}
	check(false, flow.SettingSourceWorkstream)
	h.ok(h.eng.SetReviewSettings(ctx(), "operator", "check-runs-on-again", "default", checkRunsPartial(true)))
	h.ok(h.eng.InheritWorkstreamSettings(ctx(), "operator", "inherit-check-runs", "default", []string{"review.ai_reviewer_check_runs"}))
	check(false, flow.SettingSourceBuiltIn)
}

func TestAIReviewerCheckRunsChangeClosesReviewAsk(t *testing.T) {
	h, req := reviewAskHarness(t)
	h.raiseReview(req)
	askID := h.inbox("pat")[0].ID
	result := h.ok(h.eng.SetReviewSettings(ctx(), "operator", "set-check-runs", "default", checkRunsPartial(true)))
	wantEventTypes(t, result, flow.EvWorkstreamReviewSet, flow.EvFlagResolved)
	if data := string(result.Events[1].Data); !strings.Contains(data, `"flag_id":"`+askID+`"`) || !strings.Contains(data, `"answer":"review settings changed"`) || len(h.inbox("pat")) != 0 {
		t.Fatalf("review ask not closed: %s %v", data, h.inbox("pat"))
	}
}

func TestAIReviewerCheckRunsReplay(t *testing.T) {
	h := newHarness(t, nil)
	reviewers := []string{"acme-reviewer"}
	h.ok(h.eng.SetReviewSettings(ctx(), "operator", "reviewers", "default", flow.PartialReviewSettings{RequiredAIReviewers: &reviewers}))
	before := workstreamView(h.eng, "default")
	events, err := h.store.Load(ctx())
	if err != nil {
		t.Fatal(err)
	}
	var recorded []byte
	for _, event := range events {
		if event.Type == flow.EvWorkstreamReviewSet {
			recorded = event.Data
		}
	}
	if recorded == nil || bytes.Contains(recorded, []byte("ai_reviewer_check_runs")) {
		t.Fatalf("recorded %s", recorded)
	}
	replayed := workstreamView(h.reload(), "default")
	if replayed.Review.AIReviewerCheckRuns || before.Review.AIReviewerCheckRuns || !reflect.DeepEqual(before, replayed) {
		t.Fatalf("replay changed state: %+v vs %+v", before, replayed)
	}
	const golden = `{"own":["review.required_ai_reviewers"],"workstream":"default","settings":{"ready_requires":"checks","promote_drafts":"off","resolve":"all","changes_requested":true,"command":"/metronome fix","quiet_seconds":600,"hold_ask_after_seconds":1800,"reopen_cap":2,"trust":"auto","trusted_bots":[],"required_ai_reviewers":["acme-reviewer"],"fallback_approvers":[],"reply_footer":"","pr_footer":""}}`
	if string(recorded) != golden {
		t.Fatalf("recorded %s, want %s", recorded, golden)
	}
}
