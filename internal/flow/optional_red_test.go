package flow_test

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
)

func TestOnOptionalRedSetting(t *testing.T) {
	defaults := flow.DefaultMergeSettings()
	if defaults.OnOptionalRed != "" || defaults.RerunsOptional() || defaults.EnforcesOptional() {
		t.Fatal("optional checks must default to ignore", defaults)
	}
	for input, want := range map[string]string{"": "", "ignore": "", "rerun": "rerun", "enforce": "enforce"} {
		got, err := (flow.PartialMergeSettings{OnOptionalRed: &input}).Merge(defaults)
		if err != nil || got.OnOptionalRed != want || got.RerunsOptional() != (want == "rerun") || got.EnforcesOptional() != (want == "enforce") {
			t.Fatal(input, got, err)
		}
	}
	for _, input := range []string{"rework", "IGNORE", "rerun_then_rework", "block"} {
		_, err := (flow.PartialMergeSettings{OnOptionalRed: &input}).Merge(defaults)
		wantCode(t, err, flow.CodeInvalid)
		if err == nil || !strings.Contains(err.Error(), "on_optional_red") {
			t.Fatal(input, err)
		}
	}
	encoded, err := json.Marshal(defaults)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "on_optional_red") {
		t.Fatal("the default must be omitted so existing merge-setting events replay unchanged", string(encoded))
	}
	var replayed flow.MergeSettings
	if err := json.Unmarshal(encoded, &replayed); err != nil || replayed.OnOptionalRed != "" || !reflect.DeepEqual(replayed.Normalized(), defaults.Normalized()) {
		t.Fatal(replayed, err)
	}

	h := newHarness(t, nil)
	bad := "unexpected"
	_, err = h.eng.SetMergeSettings(ctx(), "operator", "", "default", flow.PartialMergeSettings{OnOptionalRed: &bad})
	wantCode(t, err, flow.CodeInvalid)
	for _, mode := range []string{"rerun", "enforce"} {
		wantEventTypes(t, h.ok(h.eng.SetMergeSettings(ctx(), "operator", "", "default", flow.PartialMergeSettings{OnOptionalRed: &mode})), flow.EvWorkstreamMergeSet)
		h.eng = h.reload()
		h.eng.View(func(s *flow.State) {
			ws := s.Workstreams["default"]
			if ws.MergeSettings().OnOptionalRed != mode || ws.SourcesForSettings()["merge.on_optional_red"] != flow.SettingSourceWorkstream {
				t.Fatal(ws.MergeSettings(), ws.SourcesForSettings())
			}
		})
	}
	ignore := "ignore"
	h.ok(h.eng.SetMergeSettings(ctx(), "operator", "", "default", flow.PartialMergeSettings{OnOptionalRed: &ignore}))
	h.eng.View(func(s *flow.State) {
		if got := s.Workstreams["default"].MergeSettings().OnOptionalRed; got != "" {
			t.Fatal("ignore must be stored empty", got)
		}
	})
}

func TestOptionalChecksRerunOncePerHeadApartFromTheRequiredRerun(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	id := h.claim("runner").SliceID
	h.toReview(id)
	head := "sha-" + id
	req := flow.OptionalRerunRequest{SliceID: id, HeadSHA: head, FailedAt: h.clock.Now(), Checks: []string{"lint", "docs", "lint"}, Runs: []int64{7, 2, 7}}
	_, err := h.eng.OptionalChecksRerunRequested(ctx(), "github", "off", req)
	wantCode(t, err, flow.CodeConflict)
	for _, mode := range []string{"ignore", "enforce"} {
		h.ok(h.eng.SetMergeSettings(ctx(), "operator", "", "default", flow.PartialMergeSettings{OnOptionalRed: &mode}))
		_, err := h.eng.OptionalChecksRerunRequested(ctx(), "github", "mode-"+mode, req)
		wantCode(t, err, flow.CodeConflict)
	}
	rerun := "rerun"
	h.ok(h.eng.SetMergeSettings(ctx(), "operator", "", "default", flow.PartialMergeSettings{OnOptionalRed: &rerun}))
	for _, bad := range []flow.OptionalRerunRequest{{SliceID: id, HeadSHA: head}, {SliceID: id, HeadSHA: head, Checks: []string{"a\nb"}}, {SliceID: id, HeadSHA: head, Checks: []string{"lint"}, Runs: []int64{-1}}} {
		_, err := h.eng.OptionalChecksRerunRequested(ctx(), "github", "", bad)
		wantCode(t, err, flow.CodeInvalid)
	}
	_, err = h.eng.OptionalChecksRerunRequested(ctx(), "github", "", flow.OptionalRerunRequest{SliceID: id, HeadSHA: "other", Checks: []string{"lint"}})
	wantCode(t, err, flow.CodeConflict)

	before := h.slice(id)
	wantEventTypes(t, h.ok(h.eng.OptionalChecksRerunRequested(ctx(), "github", "first", req)), flow.EvOptionalChecksRerunRequested)
	sl := h.slice(id)
	if !sl.OptionalRerun.AtHead(head) || !slices.Equal(sl.OptionalRerun.Checks, []string{"docs", "lint"}) || !slices.Equal(sl.OptionalRerun.Runs, []int64{2, 7}) ||
		sl.ChecksRerun != nil || sl.ReworkGuard != nil || sl.Status != before.Status || sl.Version != before.Version || sl.Rework {
		t.Fatal(sl.OptionalRerun, sl.ChecksRerun, sl.Status, sl.Version)
	}
	_, err = h.eng.OptionalChecksRerunRequested(ctx(), "github", "second", req)
	wantCode(t, err, flow.CodeConflict)

	rerunFirst := "rerun_then_rework"
	h.ok(h.eng.SetMergeSettings(ctx(), "operator", "", "default", flow.PartialMergeSettings{OnRedBeforeApproval: &rerunFirst}))
	h.ok(h.eng.ChecksRerunRequested(ctx(), "github", "required", id, head, h.clock.Now()))
	h.eng = h.reload()
	sl = h.slice(id)
	if sl.ChecksRerun == nil || sl.ChecksRerun.HeadSHA != head || !sl.OptionalRerun.AtHead(head) {
		t.Fatal("the optional record must not spend the head's required re-run", sl.ChecksRerun, sl.OptionalRerun)
	}
}
