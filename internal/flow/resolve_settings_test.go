package flow_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

func TestResolveSettingDefaultOverrideAndInheritance(t *testing.T) {
	if got := flow.DefaultReviewSettings().Resolve; got != flow.ResolveAll {
		t.Fatalf("default resolve = %q", got)
	}
	h := newHarness(t, nil)
	check := func(want, source string) {
		t.Helper()
		view := workstreamView(h.eng, "default")
		if view.Review.Resolve != want || view.Sources["review.resolve"] != source {
			t.Fatal(view)
		}
	}
	check(flow.ResolveAll, flow.SettingSourceBuiltIn)
	for _, mode := range []string{flow.ResolveBots, flow.ResolveNone, flow.ResolveAll} {
		h.ok(h.eng.SetReviewSettings(ctx(), "operator", "", "default", flow.PartialReviewSettings{Resolve: new(mode)}))
		h.eng = h.reload()
		check(mode, flow.SettingSourceWorkstream)
	}
	for _, invalid := range []string{"", "bot", "All", "people", "some"} {
		_, err := h.eng.SetReviewSettings(ctx(), "operator", "", "default", flow.PartialReviewSettings{Resolve: &invalid})
		if err == nil || !strings.Contains(err.Error(), "review resolve must be all, bots or none") {
			t.Fatalf("resolve=%q: %v", invalid, err)
		}
	}
	h.ok(h.eng.InheritWorkstreamSettings(ctx(), "operator", "", "default", []string{"review.resolve"}))
	h.eng = h.reload()
	check(flow.ResolveAll, flow.SettingSourceBuiltIn)
}

func TestResolveSettingFromInstanceDefaults(t *testing.T) {
	h := newHarness(t, func(cfg *flow.Config) {
		cfg.WorkstreamDefaults.Review.Resolve = new(flow.ResolveNone)
	})
	view := workstreamView(h.eng, "default")
	if view.Review.Resolve != flow.ResolveNone || view.Sources["review.resolve"] != flow.SettingSourceDefaults {
		t.Fatal(view)
	}
	h.ok(h.eng.SetReviewSettings(ctx(), "operator", "", "default", flow.PartialReviewSettings{Resolve: new(flow.ResolveBots)}))
	view = workstreamView(h.reload(), "default")
	if view.Review.Resolve != flow.ResolveBots || view.Sources["review.resolve"] != flow.SettingSourceWorkstream {
		t.Fatal(view)
	}
	h.ok(h.eng.InheritWorkstreamSettings(ctx(), "operator", "", "default", []string{"review.resolve"}))
	view = workstreamView(h.reload(), "default")
	if view.Review.Resolve != flow.ResolveNone || view.Sources["review.resolve"] != flow.SettingSourceDefaults {
		t.Fatal(view)
	}
}

func TestResolveSettingLegacyEventReplaysAll(t *testing.T) {
	h := newHarness(t, nil)
	appendHistoricalSettings(t, h, flow.EvWorkstreamReviewSet, map[string]any{"workstream": "default", "settings": json.RawMessage(`{"changes_requested":true,"command":"/legacy fix","quiet_seconds":600,"trust":"auto"}`)})
	view := workstreamView(h.reload(), "default")
	if view.Review.Command != "/legacy fix" || view.Review.Resolve != flow.ResolveAll {
		t.Fatal(view)
	}
}

func TestReviewRepliesLeftOpenRecordsAnsweredThreads(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	claim := h.claim("example")
	h.toReview(claim.SliceID)
	sl := h.slice(claim.SliceID)
	h.clock.advance(time.Minute)
	comments := []flow.ReviewComment{
		{Kind: "thread", ID: "T1", Author: "pat", Text: "Add tests", CreatedAt: h.clock.Now()},
		{Kind: "thread", ID: "T2", Author: "pat", Text: "Rename this", CreatedAt: h.clock.Now()},
		{Kind: "conversation", ID: "C1", Author: "pat", Text: "Check docs", CreatedAt: h.clock.Now()},
	}
	rework := func(replies ...flow.ReviewReply) flow.Claim {
		t.Helper()
		h.ok(h.eng.ReviewRework(ctx(), "github", "", sl.ID, h.slice(sl.ID).PR.HeadSHA, "command", "pat", comments))
		run := h.claim("example")
		h.ok(h.eng.Submit(ctx(), "example", "", run.RunID, h.history(run.RunID).Branch, replies))
		h.clock.advance(time.Minute)
		head := "head-" + run.RunID
		h.ok(h.eng.PROpened(ctx(), "github", "", sl.ID, sl.PR.Repo, sl.PR.Number, head))
		return run
	}
	first := rework(flow.ReviewReply{Comment: "T1", Addressed: true}, flow.ReviewReply{Comment: "T2", Reason: "Needs a decision"}, flow.ReviewReply{Comment: "C1", Addressed: true})
	request := func(run flow.Claim, open ...flow.AnsweredThread) flow.ReviewRepliesRequest {
		return flow.ReviewRepliesRequest{SliceID: sl.ID, RunID: run.RunID, Replied: []string{"T1", "T2", "C1"}, Posted: []string{run.RunID + "-P1", run.RunID + "-P2", run.RunID + "-P3"}, LeftOpen: open}
	}
	for _, invalid := range [][]flow.AnsweredThread{
		{{Thread: "T2", Reply: first.RunID + "-P2"}},
		{{Thread: "C1", Reply: first.RunID + "-P3"}},
		{{Thread: "T1", Reply: "not-posted"}},
		{{Thread: "T1", Reply: first.RunID + "-P1"}, {Thread: "T1", Reply: first.RunID + "-P1"}},
		{{Thread: "unknown", Reply: first.RunID + "-P1"}},
	} {
		_, err := h.eng.ReviewRepliesPosted(ctx(), "github", "", request(first, invalid...))
		wantCode(t, err, flow.CodeInvalid)
	}
	h.ok(h.eng.ReviewRepliesPosted(ctx(), "github", "", request(first, flow.AnsweredThread{Thread: "T1", Reply: first.RunID + "-P1"})))
	h.ok(h.eng.ChecksCompleted(ctx(), "github", "", sl.ID, "head-"+first.RunID, true))
	h.ok(h.eng.ReadyForReview(ctx(), "github", "", sl.ID))
	want := []flow.AnsweredThread{{Thread: "T1", Reply: first.RunID + "-P1"}}
	if got := h.slice(sl.ID).ReviewAnswered; !reflect.DeepEqual(got, want) {
		t.Fatalf("answered %+v, want %+v", got, want)
	}
	before := h.slice(sl.ID)
	h.eng = h.reload()
	if !reflect.DeepEqual(before, h.slice(sl.ID)) {
		t.Fatal("answered threads changed on replay")
	}

	second := rework(flow.ReviewReply{Comment: "T1", Reason: "Reverted"}, flow.ReviewReply{Comment: "T2", Addressed: true}, flow.ReviewReply{Comment: "C1", Addressed: true})
	h.ok(h.eng.ReviewRepliesPosted(ctx(), "github", "", request(second, flow.AnsweredThread{Thread: "T2", Reply: second.RunID + "-P2"})))
	want = []flow.AnsweredThread{{Thread: "T2", Reply: second.RunID + "-P2"}}
	if got := h.slice(sl.ID).ReviewAnswered; !reflect.DeepEqual(got, want) {
		t.Fatalf("a later unaddressed reply must drop the answer: %+v, want %+v", got, want)
	}
	before = h.slice(sl.ID)
	h.eng = h.reload()
	if !reflect.DeepEqual(before, h.slice(sl.ID)) {
		t.Fatal("answered threads changed on replay")
	}
}
