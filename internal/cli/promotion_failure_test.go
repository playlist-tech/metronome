package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

func TestWorkstreamSetPromotionFailuresFlag(t *testing.T) {
	env := newEnv(t)
	check := func(want, source string) {
		t.Helper()
		out := env.ok("pat", "workstream", "list", "--json")
		var views []flow.WorkstreamView
		if err := json.Unmarshal([]byte(out), &views); err != nil || len(views) != 1 ||
			views[0].Review.PromotionFailureMode() != want || views[0].Sources["review.promotion_failures"] != source {
			t.Fatalf("want promotion_failures %q from %q: %s (%v)", want, source, out, err)
		}
	}
	check(flow.PromotionFailuresOff, flow.SettingSourceBuiltIn)
	env.ok("operator", "workstream", "set", "default", "--promotion-failures", flow.PromotionFailuresRecord)
	check(flow.PromotionFailuresRecord, flow.SettingSourceWorkstream)
	for _, value := range []string{"bogus"} {
		if out, code := env.run("operator", "workstream", "set", "default", "--promotion-failures", value); code == 0 || !strings.Contains(out, "promotion_failures must be off, record or ask") {
			t.Fatalf("invalid promotion_failures %q: code %d, output %q", value, code, out)
		}
	}
	check(flow.PromotionFailuresRecord, flow.SettingSourceWorkstream)
	env.ok("operator", "workstream", "set", "default", "--inherit", "review.promotion_failures")
	check(flow.PromotionFailuresOff, flow.SettingSourceBuiltIn)
	help := env.ok("pat", "help")
	if !strings.Contains(help, "--promotion-failures off|record|ask") || !strings.Contains(help, "--promotion-failure-ask-after") {
		t.Fatal("usage does not list --promotion-failures off|record|ask and --promotion-failure-ask-after")
	}
}

func TestStatusShowsPromotionFailure(t *testing.T) {
	ctx := context.Background()
	eng, err := flow.NewEngine(ctx, operatedConfig(), store.NewMemory(), nil)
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
	env := &env{t: t, http: &http.Client{Transport: handlerTransport{api.Handler(eng)}}, dir: t.TempDir()}

	text := env.ok("pat", "status", "I1.1")
	if !strings.Contains(text, "I1.1: draft promotion failing since ") || !strings.Contains(text, ": Resource not accessible by integration (acme/app#7)") {
		t.Fatal(text)
	}
	board, err := json.Marshal(env.board())
	if err != nil {
		t.Fatal(err)
	}
	for _, out := range []string{env.ok("pat", "status", "I1.1", "--json"), string(board)} {
		if !strings.Contains(out, `"promotion_failure"`) || !strings.Contains(out, `"reason":`) || !strings.Contains(out, `"since":`) || !strings.Contains(out, "Resource not accessible by integration") {
			t.Fatal(out)
		}
	}
}

type postRecorder struct {
	handlerTransport
	posts []string
}

func (pr *postRecorder) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method != http.MethodGet && r.Body != nil {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		pr.posts = append(pr.posts, r.URL.Path+" "+strings.TrimSpace(string(body)))
		r.Body = io.NopCloser(bytes.NewReader(body))
	}
	return pr.handlerTransport.RoundTrip(r)
}

func TestWorkstreamSetPromotionFailureAskFlags(t *testing.T) {
	eng, err := flow.NewEngine(context.Background(), operatedConfig(), store.NewMemory(), nil)
	if err != nil {
		t.Fatal(err)
	}
	recorder := &postRecorder{handlerTransport: handlerTransport{api.Handler(eng)}}
	env := &env{t: t, http: &http.Client{Transport: recorder}, dir: t.TempDir()}
	run := func(want string, args ...string) {
		t.Helper()
		recorder.posts = nil
		env.ok("operator", append([]string{"workstream", "set", "default"}, args...)...)
		if len(recorder.posts) != 1 || !strings.HasSuffix(recorder.posts[0], " "+want) {
			t.Fatalf("%v posted %v, want %s", args, recorder.posts, want)
		}
	}
	run(`{"promotion_failures":"ask"}`, "--promotion-failures", "ask")
	run(`{"promotion_failure_ask_after_seconds":60}`, "--promotion-failure-ask-after", "1m")
	var views []flow.WorkstreamView
	if err := json.Unmarshal([]byte(env.ok("pat", "workstream", "list", "--json")), &views); err != nil || len(views) != 1 ||
		views[0].Review.PromotionFailureMode() != flow.PromotionFailuresAsk || views[0].Review.PromotionFailureAskAfter() != time.Minute ||
		views[0].Sources["review.promotion_failure_ask_after"] != flow.SettingSourceWorkstream {
		t.Fatalf("views %+v (%v)", views, err)
	}
	recorder.posts = nil
	if out, code := env.run("operator", "workstream", "set", "default", "--promotion-failure-ask-after", "soon"); code != 2 || len(recorder.posts) != 0 {
		t.Fatalf("unparsable duration: code %d, output %q, posts %v", code, out, recorder.posts)
	}
	recorder.posts = nil
	env.ok("operator", "workstream", "set", "default", "--inherit", "review.promotion_failure_ask_after")
	if len(recorder.posts) != 1 || !strings.Contains(recorder.posts[0], "review.promotion_failure_ask_after") {
		t.Fatalf("inherit posted %v", recorder.posts)
	}
	views = nil
	if err := json.Unmarshal([]byte(env.ok("pat", "workstream", "list", "--json")), &views); err != nil ||
		views[0].Review.PromotionFailureAskAfter() != 15*time.Minute || views[0].Sources["review.promotion_failure_ask_after"] != flow.SettingSourceBuiltIn {
		t.Fatalf("views %+v (%v)", views, err)
	}
	help := env.ok("pat", "help")
	if !strings.Contains(help, "--promotion-failures off|record|ask") || !strings.Contains(help, "--promotion-failure-ask-after") {
		t.Fatal(help)
	}
}
