package cli_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

func TestWorkstreamSetPromotionFailuresFlag(t *testing.T) {
	env := clienv.NewEnv(t)
	check := func(want, source string) {
		t.Helper()
		out := env.OK("pat", "workstream", "list", "--json")
		var views []flow.WorkstreamView
		if err := json.Unmarshal([]byte(out), &views); err != nil || len(views) != 1 ||
			views[0].Review.PromotionFailureMode() != want || views[0].Sources["review.promotion_failures"] != source {
			t.Fatalf("want promotion_failures %q from %q: %s (%v)", want, source, out, err)
		}
	}
	check(flow.PromotionFailuresOff, flow.SettingSourceBuiltIn)
	env.OK("operator", "workstream", "set", "default", "--promotion-failures", flow.PromotionFailuresRecord)
	check(flow.PromotionFailuresRecord, flow.SettingSourceWorkstream)
	for _, value := range []string{"ask", "bogus"} {
		if out, code := env.Run("operator", "workstream", "set", "default", "--promotion-failures", value); code == 0 || !strings.Contains(out, "promotion_failures must be off or record") {
			t.Fatalf("invalid promotion_failures %q: code %d, output %q", value, code, out)
		}
	}
	check(flow.PromotionFailuresRecord, flow.SettingSourceWorkstream)
	env.OK("operator", "workstream", "set", "default", "--inherit", "review.promotion_failures")
	check(flow.PromotionFailuresOff, flow.SettingSourceBuiltIn)
	help := env.OK("pat", "help")
	if !strings.Contains(help, "--promotion-failures off|record") || strings.Contains(help, "ask_after") || strings.Contains(help, "promotion-failure-ask") {
		t.Fatal("usage does not list --promotion-failures off|record alone")
	}
}

func TestStatusShowsPromotionFailure(t *testing.T) {
	ctx := context.Background()
	eng, err := flow.NewEngine(ctx, clienv.OperatedConfig(), store.NewMemory(), nil)
	if err != nil {
		t.Fatal(err)
	}
	check := func(_ flow.Result, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(eng.SyncBacklog(ctx, "pat", "", "default", []flow.BacklogItem{{Ref: "EX-1", Title: "Example work", Owner: "pat",
		Slices: []flow.SliceSpec{{Title: "Example slice", Repo: "acme/app"}}}}))
	check(eng.StartPlan(ctx, "pat", "", "default", "I1"))
	check(eng.ApprovePlan(ctx, "pat", "", "I1", nil))
	check(eng.Claim(ctx, "runner", "", "runner", "", "I1.1"))
	check(eng.Submit(ctx, "runner", "", "R1", "example"))
	check(eng.PROpened(ctx, "github", "", "I1.1", "acme/app", 7, "head-a"))
	record := flow.PromotionFailuresRecord
	check(eng.SetReviewSettings(ctx, "operator", "", "default", flow.PartialReviewSettings{PromotionFailures: &record}))
	req := flow.RecordPromotionFailureRequest{SliceID: "I1.1", Repo: "acme/app", Number: 7, Head: "head-a", Path: flow.PromotionFailureMark, Reason: "Resource not accessible by integration"}
	check(eng.RecordPromotionFailure(ctx, "github", req.RequestID(), req))
	env := &env{T: t, HTTP: &http.Client{Transport: clienv.HandlerTransport{Handler: api.Handler(eng)}}, Dir: t.TempDir()}

	text := env.OK("pat", "status", "I1.1")
	if !strings.Contains(text, "I1.1: draft promotion failing since ") || !strings.Contains(text, ": Resource not accessible by integration (acme/app#7)") {
		t.Fatal(text)
	}
	board, err := json.Marshal(env.Board())
	if err != nil {
		t.Fatal(err)
	}
	for _, out := range []string{env.OK("pat", "status", "I1.1", "--json"), string(board)} {
		if !strings.Contains(out, `"promotion_failure"`) || !strings.Contains(out, `"reason":`) || !strings.Contains(out, `"since":`) || !strings.Contains(out, "Resource not accessible by integration") {
			t.Fatal(out)
		}
	}
}
