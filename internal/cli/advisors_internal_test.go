package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/instance"
	"github.com/jystringfellow/metronome/internal/store"
)

func advisorManagementApp(t *testing.T, mode string) (func(actor string, args ...string) (string, error), *flow.Engine) {
	t.Helper()
	config := flow.DefaultConfig()
	config.Operators = []string{"operator"}
	registry, err := (instance.Config{Commands: []instance.RegisteredCommand{
		{Name: "advice", Kind: "advise", Command: []string{"true"}, Actor: "operator", Params: []instance.Parameter{{Name: "model", Pattern: "[a-z]+"}}},
		{Name: "chat", Kind: "publish", Command: []string{"true"}},
	}}).LoopPolicy(nil)
	if err != nil {
		t.Fatal(err)
	}
	config.Loops = registry
	storage := store.NewMemory()
	engine, err := flow.NewEngine(t.Context(), config, storage, nil)
	if err != nil {
		t.Fatal(err)
	}
	mustAdvise(t)(engine.SeedOwners(t.Context(), "operator", map[string][]string{"default": {"pat"}}))
	if mode != "" {
		mustAdvise(t)(engine.SetWorkstreamRecommendation(t.Context(), "pat", "", "default", flow.PartialRecommendationSettings{Mode: &mode}))
	}
	service := api.NewService()
	service.Ready(engine, storage)
	run := func(actor string, args ...string) (string, error) {
		var out bytes.Buffer
		a := &app{client: &api.Client{BaseURL: "http://metronome.test", Actor: actor, HTTP: api.LocalHTTP(service)},
			out: &out, errOut: io.Discard, dispatchSecrets: &dispatchSecrets{}, envSecrets: []string{}}
		err := a.advisor(t.Context(), args)
		return out.String(), err
	}
	return run, engine
}

func storedAdvice(engine *flow.Engine) *flow.StoredAdvisor {
	var found *flow.StoredAdvisor
	engine.View(func(st *flow.State) {
		if a := st.Workstreams["default"].Advisors["advice"]; a != nil {
			copy := *a
			found = &copy
		}
	})
	return found
}

func TestAdvisorCLIManagement(t *testing.T) {
	run, engine := advisorManagementApp(t, flow.RecommendationRecord)
	if _, err := run("pat", "add", "default", "advice", "--command", "advice", "--every", "2m", "--batch", "5", "--concurrency", "2", "--timeout", "30s",
		"--max-failures", "3", "--recheck", "6h", "--param", "model=small"); err != nil {
		t.Fatal(err)
	}
	if a := storedAdvice(engine); a == nil || a.Every != "2m" || a.Batch != 5 || a.Concurrency != 2 || a.Timeout != "30s" || a.MaxFailures != 3 || a.Recheck != "6h" || a.Params["model"] != "small" {
		t.Fatalf("added: %+v", a)
	}
	out, err := run("pat", "list", "default")
	if err != nil || !strings.Contains(out, "NAME") || !strings.Contains(out, "advice") || !strings.Contains(out, "model=small") || !strings.Contains(out, "6h") {
		t.Fatalf("list: %s %v", out, err)
	}
	if _, err := run("operator", "set", "default", "advice", "--batch", "7", "--no-params", "--recheck", ""); err != nil {
		t.Fatal(err)
	}
	if a := storedAdvice(engine); a.Batch != 7 || len(a.Params) != 0 || a.Recheck != "" || a.Every != "2m" {
		t.Fatalf("set: %+v", a)
	}
	if _, err := run("pat", "pause", "default", "advice"); err != nil || !storedAdvice(engine).Paused {
		t.Fatal("pause", err)
	}
	if _, err := run("pat", "resume", "default", "advice"); err != nil || storedAdvice(engine).Paused {
		t.Fatal("resume", err)
	}
	out, err = run("pat", "list", "default", "--json")
	var views []api.AdvisorView
	if err != nil || json.Unmarshal([]byte(out), &views) != nil || len(views) != 1 || views[0].Batch != 7 || views[0].Revision == 0 {
		t.Fatalf("list --json: %s %v", out, err)
	}
	if _, err := run("pat", "remove", "default", "advice"); err != nil || storedAdvice(engine) != nil {
		t.Fatal("remove", err)
	}
}

func TestAdvisorCLIRefusals(t *testing.T) {
	run, engine := advisorManagementApp(t, "")
	if _, err := run("pat", "add", "default", "advice", "--command", "advice"); err == nil || !strings.Contains(err.Error(), "recommendation.mode off") {
		t.Fatal(err)
	}
	mode := flow.RecommendationShow
	mustAdvise(t)(engine.SetWorkstreamRecommendation(t.Context(), "pat", "", "default", flow.PartialRecommendationSettings{Mode: &mode}))
	before := engine.LastSeq()
	for _, tc := range []struct {
		actor string
		args  []string
		want  string
	}{
		{"pat", []string{"add", "default", "advice", "--command", "chat"}, "command chat is not registered for advise"},
		{"pat", []string{"add", "default", "advice"}, "--command must name an operator-registered command"},
		{"pat", []string{"add", "default", "advice", "--command", "advice", "--", "sh"}, "raw commands are not accepted"},
		{"pat", []string{"add", "default", "advice", "--command", "advice", "--batch", "0"}, "batch must be 1 to 50"},
		{"pat", []string{"add", "default", "advice", "--command", "advice", "--param", "model=small", "--no-params"}, "cannot be used together"},
		{"pat", []string{"pause", "default", "missing"}, "unknown advisor"},
		{"stranger", []string{"add", "default", "advice", "--command", "advice"}, "owner or operator"},
		{"pat", []string{"explode", "default"}, "usage: advisor"},
	} {
		if _, err := run(tc.actor, tc.args...); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v: %v, want %q", tc.args, err, tc.want)
		}
	}
	if engine.LastSeq() != before {
		t.Fatal("a refused advisor command wrote events")
	}
}

func mustAdvise(t *testing.T) func(flow.Result, error) {
	return func(_ flow.Result, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
}
