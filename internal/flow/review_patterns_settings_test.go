package flow_test

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

func TestReviewPatternSettingsDefaultEmpty(t *testing.T) {
	defaults := flow.DefaultReviewSettings()
	if len(defaults.CICommandPrefixes) != 0 || len(defaults.NoFindingsPatterns) != 0 {
		t.Fatalf("defaults = %+v", defaults)
	}
	view := workstreamView(newHarness(t, nil).eng, "default")
	if len(view.Review.CICommandPrefixes) != 0 || len(view.Review.NoFindingsPatterns) != 0 {
		t.Fatalf("default workstream = %+v", view.Review)
	}
	if view.Sources["review.ci_command_prefixes"] != flow.SettingSourceBuiltIn || view.Sources["review.no_findings_patterns"] != flow.SettingSourceBuiltIn {
		t.Fatalf("sources = %v", view.Sources)
	}
}

func TestReviewPatternSettingsRejectInvalidEntries(t *testing.T) {
	tooLongPrefix := "/" + strings.Repeat("a", flow.MaxCICommandPrefixLength)
	tooLongPattern := strings.Repeat("a", flow.MaxNoFindingsPatternLength+1)
	tooManyPrefixes := make([]string, flow.MaxCICommandPrefixes+1)
	for i := range tooManyPrefixes {
		tooManyPrefixes[i] = "/ci-" + strings.Repeat("x", i+1)
	}
	tooManyPatterns := make([]string, flow.MaxNoFindingsPatterns+1)
	for i := range tooManyPatterns {
		tooManyPatterns[i] = "all clear " + strings.Repeat("x", i+1)
	}
	for _, tc := range []struct {
		name    string
		partial flow.PartialReviewSettings
		want    string
	}{
		{name: "empty prefix", partial: flow.PartialReviewSettings{CICommandPrefixes: &[]string{"/retest", ""}}, want: "CI command prefix must not be empty"},
		{name: "blank prefix", partial: flow.PartialReviewSettings{CICommandPrefixes: &[]string{"   "}}, want: "CI command prefix must not be empty"},
		{name: "prefix with a control character", partial: flow.PartialReviewSettings{CICommandPrefixes: &[]string{"/ci\x00run"}}, want: "invalid CI command prefix"},
		{name: "prefix with a newline", partial: flow.PartialReviewSettings{CICommandPrefixes: &[]string{"/ci\nrun"}}, want: "invalid CI command prefix"},
		{name: "prefix with a tab", partial: flow.PartialReviewSettings{CICommandPrefixes: &[]string{"/ci\trun"}}, want: "invalid CI command prefix"},
		{name: "prefix with surrounding whitespace", partial: flow.PartialReviewSettings{CICommandPrefixes: &[]string{" /retest"}}, want: "invalid CI command prefix"},
		{name: "prefix that is not UTF-8", partial: flow.PartialReviewSettings{CICommandPrefixes: &[]string{"/ci\xff"}}, want: "invalid CI command prefix"},
		{name: "prefix too long", partial: flow.PartialReviewSettings{CICommandPrefixes: &[]string{tooLongPrefix}}, want: "CI command prefix is longer than"},
		{name: "prefix listed twice", partial: flow.PartialReviewSettings{CICommandPrefixes: &[]string{"/retest", "/retest"}}, want: "listed twice"},
		{name: "too many prefixes", partial: flow.PartialReviewSettings{CICommandPrefixes: &tooManyPrefixes}, want: "at most 20 CI command prefixes"},
		{name: "empty pattern", partial: flow.PartialReviewSettings{NoFindingsPatterns: &[]string{"no issues", ""}}, want: "no-findings pattern must not be empty"},
		{name: "blank pattern", partial: flow.PartialReviewSettings{NoFindingsPatterns: &[]string{" \t "}}, want: "no-findings pattern must not be empty"},
		{name: "pattern with a control character", partial: flow.PartialReviewSettings{NoFindingsPatterns: &[]string{"no\x07issues"}}, want: "invalid no-findings pattern"},
		{name: "pattern with a format character", partial: flow.PartialReviewSettings{NoFindingsPatterns: &[]string{"no\u200bissues"}}, want: "invalid no-findings pattern"},
		{name: "pattern with surrounding whitespace", partial: flow.PartialReviewSettings{NoFindingsPatterns: &[]string{"no issues "}}, want: "invalid no-findings pattern"},
		{name: "pattern that is not UTF-8", partial: flow.PartialReviewSettings{NoFindingsPatterns: &[]string{"\xffno issues"}}, want: "invalid no-findings pattern"},
		{name: "pattern too long", partial: flow.PartialReviewSettings{NoFindingsPatterns: &[]string{tooLongPattern}}, want: "no-findings pattern is longer than"},
		{name: "pattern listed twice in another case", partial: flow.PartialReviewSettings{NoFindingsPatterns: &[]string{"All clear", "all clear"}}, want: "listed twice"},
		{name: "too many patterns", partial: flow.PartialReviewSettings{NoFindingsPatterns: &tooManyPatterns}, want: "at most 20 no-findings patterns"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, nil)
			_, err := h.eng.SetReviewSettings(ctx(), "operator", "", "default", tc.partial)
			wantCode(t, err, flow.CodeInvalid)
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error %q does not mention %q", err, tc.want)
			}
			view := workstreamView(h.eng, "default")
			if len(view.Review.CICommandPrefixes) != 0 || len(view.Review.NoFindingsPatterns) != 0 || view.Sources["review.ci_command_prefixes"] != flow.SettingSourceBuiltIn || view.Sources["review.no_findings_patterns"] != flow.SettingSourceBuiltIn {
				t.Fatalf("rejected settings were stored: %+v %v", view.Review, view.Sources)
			}
		})
	}
}

func TestReviewPatternSettingsSetInheritAndReplay(t *testing.T) {
	h := newHarness(t, func(cfg *flow.Config) {
		cfg.WorkstreamDefaults.Review.NoFindingsPatterns = &[]string{"Nothing to flag"}
	})
	view := workstreamView(h.eng, "default")
	if !slices.Equal(view.Review.NoFindingsPatterns, []string{"Nothing to flag"}) || view.Sources["review.no_findings_patterns"] != flow.SettingSourceDefaults {
		t.Fatalf("defaults view = %+v %v", view.Review, view.Sources)
	}
	prefixes, patterns := []string{"/retest", "/ci run"}, []string{"All clear from example-reviewer"}
	h.ok(h.eng.SetReviewSettings(ctx(), "operator", "", "default", flow.PartialReviewSettings{CICommandPrefixes: &prefixes, NoFindingsPatterns: &patterns}))
	for _, eng := range []*flow.Engine{h.eng, h.reload()} {
		view := workstreamView(eng, "default")
		if !slices.Equal(view.Review.CICommandPrefixes, prefixes) || !slices.Equal(view.Review.NoFindingsPatterns, patterns) {
			t.Fatalf("set view = %+v", view.Review)
		}
		if view.Sources["review.ci_command_prefixes"] != flow.SettingSourceWorkstream || view.Sources["review.no_findings_patterns"] != flow.SettingSourceWorkstream {
			t.Fatalf("set sources = %v", view.Sources)
		}
	}
	var ws flow.Workstream
	h.eng.View(func(s *flow.State) { ws = *s.Workstreams["default"] })
	got := ws.ReviewSettings()
	got.CICommandPrefixes[0], got.NoFindingsPatterns[0] = "/changed", "changed"
	if again := ws.ReviewSettings(); again.CICommandPrefixes[0] != "/retest" || again.NoFindingsPatterns[0] != patterns[0] {
		t.Fatalf("review settings share their pattern lists: %+v", again)
	}
	h.ok(h.eng.SetReviewSettings(ctx(), "operator", "", "default", flow.PartialReviewSettings{CICommandPrefixes: &[]string{}}))
	if view := workstreamView(h.reload(), "default"); len(view.Review.CICommandPrefixes) != 0 || view.Sources["review.ci_command_prefixes"] != flow.SettingSourceWorkstream {
		t.Fatalf("cleared view = %+v %v", view.Review, view.Sources)
	}
	h.ok(h.eng.InheritWorkstreamSettings(ctx(), "operator", "", "default", []string{"review.ci_command_prefixes", "review.no_findings_patterns"}))
	for _, eng := range []*flow.Engine{h.eng, h.reload()} {
		view := workstreamView(eng, "default")
		if len(view.Review.CICommandPrefixes) != 0 || view.Sources["review.ci_command_prefixes"] != flow.SettingSourceBuiltIn {
			t.Fatalf("inherited prefixes = %+v %v", view.Review, view.Sources)
		}
		if !slices.Equal(view.Review.NoFindingsPatterns, []string{"Nothing to flag"}) || view.Sources["review.no_findings_patterns"] != flow.SettingSourceDefaults {
			t.Fatalf("inherited patterns = %+v %v", view.Review, view.Sources)
		}
	}
}

func stripReviewPatternFields(value any) any {
	switch typed := value.(type) {
	case map[string]any:
		delete(typed, "ci_command_prefixes")
		delete(typed, "no_findings_patterns")
		for key, nested := range typed {
			typed[key] = stripReviewPatternFields(nested)
		}
	case []any:
		kept := typed[:0]
		for _, nested := range typed {
			if nested == "review.ci_command_prefixes" || nested == "review.no_findings_patterns" {
				continue
			}
			kept = append(kept, stripReviewPatternFields(nested))
		}
		return kept
	}
	return value
}

func TestLogWithoutReviewPatternFieldsReplaysToIdenticalState(t *testing.T) {
	build := func(withPatterns bool) *harness {
		h := newHarness(t, nil)
		defaultReview := flow.PartialReviewSettings{TrustedBots: &[]string{"example-bot"}, ApprovalChecks: &[]string{"Approval count"}}
		exampleReview := flow.PartialReviewSettings{Resolve: new(flow.ResolveBots)}
		if withPatterns {
			defaultReview.CICommandPrefixes = &[]string{"/retest", "/ci run"}
			defaultReview.NoFindingsPatterns = &[]string{"All clear from example-reviewer"}
			exampleReview.CICommandPrefixes = &[]string{"/rerun"}
			exampleReview.NoFindingsPatterns = &[]string{"Nothing to flag"}
		}
		h.ok(h.eng.CreateWorkstream(ctx(), "operator", "", "example", flow.PartialLimits{}))
		h.ok(h.eng.SetReviewSettings(ctx(), "operator", "", "default", defaultReview))
		h.ok(h.eng.SetReviewSettings(ctx(), "operator", "", "example", exampleReview))
		h.ok(h.eng.InheritWorkstreamSettings(ctx(), "operator", "", "default", []string{"review.trusted_bots"}))
		h.backlog(1)
		h.approvedItem("I1", 1)
		h.toReview(h.claim("example").SliceID)
		return h
	}
	snapshot := func(eng *flow.Engine) []byte {
		t.Helper()
		var data []byte
		eng.View(func(s *flow.State) {
			var err error
			if data, err = json.Marshal(struct {
				State       *flow.State
				Workstreams []flow.WorkstreamView
			}{s, s.WorkstreamViews()}); err != nil {
				t.Fatal(err)
			}
		})
		return data
	}
	strip := func(events []flow.Event) (stripped []string) {
		t.Helper()
		for i := range events {
			var data any
			if err := json.Unmarshal(events[i].Data, &data); err != nil {
				t.Fatal(err)
			}
			before, _ := json.Marshal(data)
			after, err := json.Marshal(stripReviewPatternFields(data))
			if err != nil {
				t.Fatal(err)
			}
			if string(before) != string(after) {
				stripped = append(stripped, events[i].Type)
			}
			events[i].Data = after
		}
		return stripped
	}

	baseline := build(false)
	want := snapshot(baseline.reload())
	baselineEvents, err := baseline.store.Load(ctx())
	if err != nil {
		t.Fatal(err)
	}
	if stripped := strip(baselineEvents); len(stripped) != 0 {
		t.Fatalf("events %v carried the new fields while they were empty, so a pre-change log is not byte-identical", stripped)
	}

	h := build(true)
	if string(snapshot(h.reload())) == string(want) {
		t.Fatal("pattern settings did not change state, so stripping them proves nothing")
	}
	events, err := h.store.Load(ctx())
	if err != nil {
		t.Fatal(err)
	}
	carried := 0
	for _, event := range events {
		if event.Type != flow.EvWorkstreamReviewSet {
			continue
		}
		var payload struct {
			Settings struct {
				CICommandPrefixes  []string `json:"ci_command_prefixes"`
				NoFindingsPatterns []string `json:"no_findings_patterns"`
			} `json:"settings"`
		}
		if err := json.Unmarshal(event.Data, &payload); err != nil {
			t.Fatal(err)
		}
		if len(payload.Settings.CICommandPrefixes) != 0 && len(payload.Settings.NoFindingsPatterns) != 0 {
			carried++
		}
	}
	if carried != 2 {
		t.Fatalf("%d %s events carried both pattern lists; want 2", carried, flow.EvWorkstreamReviewSet)
	}
	if stripped := strip(events); !slices.Equal(stripped, []string{flow.EvWorkstreamReviewSet, flow.EvWorkstreamReviewSet}) {
		t.Fatalf("stripped events = %v; want only the two %s events", stripped, flow.EvWorkstreamReviewSet)
	}
	h.store = store.NewMemory()
	if _, err := h.store.Append(ctx(), events); err != nil {
		t.Fatal(err)
	}
	replayed := h.reload()
	if got := snapshot(replayed); string(got) != string(want) {
		t.Fatalf("log without the new fields replayed to a different state:\n got %s\nwant %s", got, want)
	}
	for _, name := range []string{"default", "example"} {
		view := workstreamView(replayed, name)
		if view.Review.CICommandPrefixes != nil || view.Review.NoFindingsPatterns != nil {
			t.Fatalf("%s replayed with pattern settings: %+v", name, view.Review)
		}
	}
	if !reflect.DeepEqual(workstreamView(replayed, "example").Review.Resolve, flow.ResolveBots) {
		t.Fatal("replayed workstream lost its own review settings")
	}

}
