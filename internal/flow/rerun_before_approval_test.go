package flow_test

import (
	"encoding/json"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
)

func TestOnRedBeforeApprovalSetting(t *testing.T) {
	defaults := flow.DefaultMergeSettings()
	if defaults.OnRedBeforeApproval != "" || defaults.RerunsBeforeApproval() {
		t.Fatal("re-run before approval must default off", defaults)
	}
	for input, want := range map[string]string{"": "", "rework": "", "rerun_then_rework": "rerun_then_rework"} {
		got, err := (flow.PartialMergeSettings{OnRedBeforeApproval: &input}).Merge(defaults)
		if err != nil || got.OnRedBeforeApproval != want || got.RerunsBeforeApproval() != (want != "") {
			t.Fatal(input, got, err)
		}
	}
	for _, input := range []string{"rerun", "ignore", "REWORK", "rerun_then_ask"} {
		_, err := (flow.PartialMergeSettings{OnRedBeforeApproval: &input}).Merge(defaults)
		wantCode(t, err, flow.CodeInvalid)
	}
	encoded, err := json.Marshal(defaults)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(encoded, &fields); err != nil {
		t.Fatal(err)
	}
	if _, present := fields["on_red_before_approval"]; present {
		t.Fatal("the default must be omitted so existing merge-setting events replay unchanged", string(encoded))
	}

	h := newHarness(t, nil)
	bad := "unexpected"
	_, err = h.eng.SetMergeSettings(ctx(), "operator", "", "default", flow.PartialMergeSettings{OnRedBeforeApproval: &bad})
	wantCode(t, err, flow.CodeInvalid)
	rerun := "rerun_then_rework"
	wantEventTypes(t, h.ok(h.eng.SetMergeSettings(ctx(), "operator", "", "default", flow.PartialMergeSettings{OnRedBeforeApproval: &rerun})), flow.EvWorkstreamMergeSet)
	h.eng.View(func(s *flow.State) {
		ws := s.Workstreams["default"]
		if !ws.MergeSettings().RerunsBeforeApproval() || ws.SourcesForSettings()["merge.on_red_before_approval"] != flow.SettingSourceWorkstream {
			t.Fatal(ws.MergeSettings(), ws.SourcesForSettings())
		}
	})
}

func TestChecksRerunBeforeApprovalOncePerHeadThenRework(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	id := h.claim("runner").SliceID
	h.toReview(id)
	head := "sha-" + id
	_, err := h.eng.ChecksRerunRequested(ctx(), "github", "off", id, head, h.clock.Now())
	wantCode(t, err, flow.CodeConflict)
	if sl := h.slice(id); sl.ChecksRerun != nil {
		t.Fatal("setting off must not record a before-approval re-run", sl.ChecksRerun)
	}

	rerun := "rerun_then_rework"
	h.ok(h.eng.SetMergeSettings(ctx(), "operator", "", "default", flow.PartialMergeSettings{OnRedBeforeApproval: &rerun}))
	failedAt := h.clock.Now()
	h.ok(h.eng.ChecksRerunRequested(ctx(), "github", "first", id, head, failedAt))
	sl := h.slice(id)
	if sl.Status != flow.SliceInReview || sl.ChecksRerun == nil || sl.ChecksRerun.HeadSHA != head || !sl.ChecksRerun.FailedAt.Equal(failedAt) {
		t.Fatal(sl.Status, sl.ChecksRerun)
	}
	_, err = h.eng.ChecksRerunRequested(ctx(), "github", "second", id, head, h.clock.Now())
	wantCode(t, err, flow.CodeConflict)

	_, err = h.eng.ChecksCompletedWithDetail(ctx(), "github", "", id, head, true, true, "failed again after re-run")
	wantCode(t, err, flow.CodeInvalid)
	result := h.ok(h.eng.ChecksCompletedWithDetail(ctx(), "github", "repeat", id, head, false, false, "failed again after re-run"))
	wantEventTypes(t, result, flow.EvChecksCompleted)
	var payload struct {
		Detail string `json:"detail"`
	}
	if err := json.Unmarshal(result.Events[0].Data, &payload); err != nil || payload.Detail != "failed again after re-run" {
		t.Fatal(string(result.Events[0].Data), err)
	}
	sl = h.slice(id)
	if sl.Status != flow.SliceStalled || !sl.Rework || sl.ReworkReason != flow.ResumeChecksFailed || sl.Resume != flow.ResumeChecksFailed || sl.FailedHead != head {
		t.Fatal(sl.Status, sl.Rework, sl.ReworkReason, sl.Resume, sl.FailedHead)
	}
}
