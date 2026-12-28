package clirun_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

func sliceRetryCreateEnv(t *testing.T) (*env, *flow.Engine) {
	t.Helper()
	clock := clienv.NewRunClock()
	ctx := t.Context()
	storage := store.NewMemory()
	eng, err := flow.NewEngine(ctx, clienv.OperatedConfig(), storage, clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []func() (flow.Result, error){
		func() (flow.Result, error) {
			return eng.SyncBacklog(ctx, "pat", "", "default", []flow.BacklogItem{{Ref: "ACME-1", Title: "Example", Owner: "pat"}})
		},
		func() (flow.Result, error) { return eng.StartPlan(ctx, "pat", "", "default", "I1") },
		func() (flow.Result, error) {
			return eng.ProposePlan(ctx, "test", "", "I1", []flow.SliceSpec{{Title: "slice 1", Repo: "acme/app"}}, "")
		},
		func() (flow.Result, error) { return eng.ApprovePlan(ctx, "pat", "", "I1", nil) },
	} {
		if _, err := step(); err != nil {
			t.Fatal(err)
		}
	}
	svc := api.NewService()
	svc.Ready(eng, storage)
	return &env{T: t, HTTP: &http.Client{Transport: clienv.HandlerTransport{Handler: svc}}, Dir: t.TempDir(), Clock: clock}, eng
}

func countCreateRetried(eng *flow.Engine) (n int) {
	events := eng.EventsAfter(0, 100000)
	for _, ev := range events {
		if ev.Type == flow.EvSliceCreateRetried {
			n++
		}
	}
	return n
}

func TestSliceRetryCreateCLI(t *testing.T) {
	e, eng := sliceRetryCreateEnv(t)
	posts := recordPosts(e)

	for name, args := range map[string][]string{
		"no reason":        {"slice", "retry-create", "I1.1"},
		"bulk no source":   {"slice", "retry-creates", "--code", "create_failed", "--reason", "go"},
		"bulk no code":     {"slice", "retry-creates", "--source", "ado", "--reason", "go"},
		"bulk no reason":   {"slice", "retry-creates", "--source", "ado", "--code", "create_failed"},
		"bulk no workflow": {"slice", "retry-creates"},
	} {
		if out, code := e.Run("pat", args...); code == 0 {
			t.Fatalf("%s was accepted:\n%s", name, out)
		}
	}
	if len(*posts) != 0 {
		t.Fatalf("usage errors posted: %+v", *posts)
	}

	if out, code := e.Run("sam", "slice", "retry-create", "I1.1", "--reason", "go"); code == 0 || !strings.Contains(out, "item owner or an operator") {
		t.Fatalf("stranger retry exited %d:\n%s", code, out)
	}
	if out, code := e.Run("pat", "slice", "retry-create", "I1.1", "--reason", "two\nlines"); code == 0 || !strings.Contains(out, "reason") {
		t.Fatalf("multi-line reason exited %d:\n%s", code, out)
	}
	if out, code := e.Run("pat", "slice", "retry-create", "I1.1", "--reason", "go", "--code", "bound"); code == 0 || !strings.Contains(out, "invalid terminal code") {
		t.Fatalf("bad code exited %d:\n%s", code, out)
	}
	if out, code := e.Run("pat", "slice", "retry-creates", "--source", "ado", "--code", "create_failed", "--reason", "go"); code == 0 || !strings.Contains(out, "operator") {
		t.Fatalf("owner bulk retry exited %d:\n%s", code, out)
	}
	if countCreateRetried(eng) != 0 {
		t.Fatal("refusals appended events")
	}

	e.OK("pat", "--request-id", "r1", "slice", "retry-create", "I1.1", "--reason", "  ADO fixed the field  ", "--code", "create_failed")
	got := (*posts)[len(*posts)-1]
	if got.path != "/v1/slices/I1.1/retry-create" || got.body != `{"reason":"  ADO fixed the field  ","code":"create_failed"}` {
		t.Fatalf("posted %+v", got)
	}
	e.OK("pat", "--request-id", "r1", "slice", "retry-create", "I1.1", "--reason", "ADO fixed the field", "--code", "create_failed")
	if n := countCreateRetried(eng); n != 1 {
		t.Fatalf("slice_create_retried events = %d, want 1 (the repeated request id is a duplicate)", n)
	}
	if out, code := e.Run("pat", "--request-id", "r1", "slice", "retry-create", "I1.1", "--reason", "ADO fixed the field", "--code", "create_config"); code == 0 || !strings.Contains(out, "request ID r1 was used for a different command") {
		t.Fatalf("reused request id with a different --code exited %d:\n%s", code, out)
	}
	if n := countCreateRetried(eng); n != 1 {
		t.Fatalf("slice_create_retried events = %d, want 1 (a different --code conflicts)", n)
	}
	if out, code := e.Run("operator", "slice", "retry-creates", "--source", "ADO", "--code", "create_failed", "--reason", "bulk"); code == 0 || !strings.Contains(out, "no live slices") {
		t.Fatalf("bulk retry of a source with no slices exited %d:\n%s", code, out)
	}
	if got := (*posts)[len(*posts)-1]; got.path != "/v1/workstreams/default/sources/ADO/retry-creates" {
		t.Fatalf("posted %+v", got)
	}
}
