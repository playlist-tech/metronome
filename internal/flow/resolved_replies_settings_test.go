package flow_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
)

func TestResolvedRepliesSettingDefaultOverrideAndInheritance(t *testing.T) {
	if got := flow.DefaultReviewSettings(); got.ResolvedReplies != "" || got.ResolvedRepliesMode() != flow.ResolvedRepliesIgnore {
		t.Fatalf("default resolved_replies = %q (%s)", got.ResolvedReplies, got.ResolvedRepliesMode())
	}
	h := newHarness(t, nil)
	check := func(want, source string) {
		t.Helper()
		view := workstreamView(h.eng, "default")
		if view.Review.ResolvedRepliesMode() != want || view.Sources["review.resolved_replies"] != source {
			t.Fatalf("resolved_replies %q from %q, want %q from %q", view.Review.ResolvedRepliesMode(), view.Sources["review.resolved_replies"], want, source)
		}
	}
	check(flow.ResolvedRepliesIgnore, flow.SettingSourceBuiltIn)
	for _, mode := range []string{flow.ResolvedRepliesPoller, flow.ResolvedRepliesAny, flow.ResolvedRepliesIgnore} {
		h.ok(h.eng.SetReviewSettings(ctx(), "operator", "", "default", flow.PartialReviewSettings{ResolvedReplies: new(mode)}))
		h.eng = h.reload()
		check(mode, flow.SettingSourceWorkstream)
	}
	for _, invalid := range []string{"all", "Poller", "none", "bots", "anyone"} {
		_, err := h.eng.SetReviewSettings(ctx(), "operator", "", "default", flow.PartialReviewSettings{ResolvedReplies: &invalid})
		if err == nil || !strings.Contains(err.Error(), "review resolved_replies must be ignore, poller or any") {
			t.Fatalf("resolved_replies=%q: %v", invalid, err)
		}
	}
	h.ok(h.eng.SetReviewSettings(ctx(), "operator", "", "default", flow.PartialReviewSettings{ResolvedReplies: new(flow.ResolvedRepliesAny)}))
	h.ok(h.eng.InheritWorkstreamSettings(ctx(), "operator", "", "default", []string{"review.resolved_replies"}))
	h.eng = h.reload()
	check(flow.ResolvedRepliesIgnore, flow.SettingSourceBuiltIn)
}

func TestResolvedRepliesSettingFromInstanceDefaults(t *testing.T) {
	h := newHarness(t, func(cfg *flow.Config) {
		cfg.WorkstreamDefaults.Review.ResolvedReplies = new(flow.ResolvedRepliesPoller)
	})
	view := workstreamView(h.eng, "default")
	if view.Review.ResolvedReplies != flow.ResolvedRepliesPoller || view.Sources["review.resolved_replies"] != flow.SettingSourceDefaults {
		t.Fatal(view)
	}
	h.ok(h.eng.SetReviewSettings(ctx(), "operator", "", "default", flow.PartialReviewSettings{ResolvedReplies: new(flow.ResolvedRepliesAny)}))
	view = workstreamView(h.reload(), "default")
	if view.Review.ResolvedReplies != flow.ResolvedRepliesAny || view.Sources["review.resolved_replies"] != flow.SettingSourceWorkstream {
		t.Fatal(view)
	}
	h.ok(h.eng.InheritWorkstreamSettings(ctx(), "operator", "", "default", []string{"review.resolved_replies"}))
	view = workstreamView(h.reload(), "default")
	if view.Review.ResolvedReplies != flow.ResolvedRepliesPoller || view.Sources["review.resolved_replies"] != flow.SettingSourceDefaults {
		t.Fatal(view)
	}
}

// A review-settings event recorded before review.resolved_replies existed carries no
// resolved_replies key and replays as ignore.
func TestResolvedRepliesLegacyEventReplaysIgnore(t *testing.T) {
	h := newHarness(t, nil)
	appendHistoricalSettings(t, h, flow.EvWorkstreamReviewSet, map[string]any{"workstream": "default", "settings": json.RawMessage(`{"changes_requested":true,"command":"/legacy fix","quiet_seconds":600,"trust":"auto","reopen_cap":2}`)})
	view := workstreamView(h.reload(), "default")
	if view.Review.Command != "/legacy fix" || view.Review.ResolvedReplies != "" || view.Review.ResolvedRepliesMode() != flow.ResolvedRepliesIgnore {
		t.Fatal(view)
	}
}
