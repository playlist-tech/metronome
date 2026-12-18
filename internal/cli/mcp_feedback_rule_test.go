package cli_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

func TestMCPListWorkShowsWhichFeedbackRuleASliceIsOnAndShowsTheMoveOnceItHasRun(t *testing.T) {
	ctx := t.Context()
	original := store.NewMemory()
	first, err := flow.NewEngine(ctx, clienv.OperatedConfig(), original, nil)
	if err != nil {
		t.Fatal(err)
	}
	check := func(result flow.Result, err error) { t.Helper(); clienv.MustWrite(t, result, err) }
	check(first.SyncBacklog(ctx, "pat", "", "", []flow.BacklogItem{{Ref: "ACME-1", Title: "Example", Owner: "pat",
		Slices: []flow.SliceSpec{{Title: "Example", Repo: "acme/app", Approvers: []string{"rev"}}}}}))
	check(first.StartPlan(ctx, "pat", "", "", "I1"))
	check(first.ApprovePlan(ctx, "pat", "", "I1", nil))
	check(first.Claim(ctx, "runner", "", "runner", "", "I1.1"))
	check(first.Submit(ctx, "runner", "", "R1", "branch"))
	check(first.PROpened(ctx, "github", "", "I1.1", "acme/app", 7, "head"))
	events, err := original.Load(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for i := range events {
		var data map[string]json.RawMessage
		if json.Unmarshal(events[i].Data, &data) == nil {
			delete(data, "feedback_any_time")
			events[i].Data, _ = json.Marshal(data)
		}
	}
	legacy := store.NewMemory()
	if _, err := legacy.Append(ctx, events); err != nil {
		t.Fatal(err)
	}
	eng, err := flow.NewEngine(ctx, clienv.OperatedConfig(), legacy, nil)
	if err != nil {
		t.Fatal(err)
	}
	e := &env{T: t, HTTP: &http.Client{Transport: clienv.HandlerTransport{Handler: api.Handler(eng)}}, Dir: t.TempDir()}
	p := clienv.StartMCP(t, e.Deps(), clienv.MCPArgs("pat")...)
	rule := func() string {
		t.Helper()
		var work struct {
			Slices []struct {
				ID           string `json:"id"`
				FeedbackRule string `json:"feedback_rule"`
			} `json:"slices"`
		}
		p.OK("list_work", nil, &work)
		if len(work.Slices) != 1 || work.Slices[0].ID != "I1.1" {
			t.Fatalf("list_work: %+v", work)
		}
		return work.Slices[0].FeedbackRule
	}
	if got := rule(); got != flow.FeedbackRuleTimeFloor {
		t.Fatalf("pre-change PR rule = %q", got)
	}
	if moved, err := eng.MigrateFeedbackAnyTime(ctx, flow.SystemActor); err != nil || len(moved) != 1 {
		t.Fatal(moved, err)
	}
	if got := rule(); got != flow.FeedbackRuleAnyTime {
		t.Fatalf("migrated PR rule = %q", got)
	}
}
