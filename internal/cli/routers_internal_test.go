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

func routerManagementApp(t *testing.T) (func(actor string, args ...string) (string, error), *flow.Engine) {
	t.Helper()
	config := flow.DefaultConfig()
	config.Operators = []string{"operator"}
	registry, err := (instance.Config{Commands: []instance.RegisteredCommand{
		{Name: "router", Kind: "route", Command: []string{"true"}, Actor: "operator", Params: []instance.Parameter{{Name: "team", Pattern: "[a-z]+"}}},
		{Name: "advice", Kind: "advise", Command: []string{"true"}, Actor: "operator"},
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
	service := api.NewService()
	service.Ready(engine, storage)
	run := func(actor string, args ...string) (string, error) {
		var out bytes.Buffer
		a := &app{client: &api.Client{BaseURL: "http://metronome.test", Actor: actor, HTTP: api.LocalHTTP(service)},
			out: &out, errOut: io.Discard, dispatchSecrets: &dispatchSecrets{}, envSecrets: []string{}}
		err := a.route(t.Context(), args)
		return out.String(), err
	}
	return run, engine
}

func storedRouter(engine *flow.Engine) *flow.StoredRoute {
	var found *flow.StoredRoute
	engine.View(func(st *flow.State) {
		if r := st.Workstreams["default"].Routes["owners"]; r != nil {
			copy := *r
			found = &copy
		}
	})
	return found
}

func TestRouteCLIManagement(t *testing.T) {
	run, engine := routerManagementApp(t)
	if _, err := run("pat", "add", "default", "owners", "--command", "router", "--every", "2m", "--batch", "5", "--concurrency", "2", "--timeout", "30s",
		"--max-failures", "3", "--param", "team=data"); err != nil {
		t.Fatal(err)
	}
	if r := storedRouter(engine); r == nil || r.Every != "2m" || r.Batch != 5 || r.Concurrency != 2 || r.Timeout != "30s" || r.MaxFailures != 3 || r.Params["team"] != "data" {
		t.Fatalf("added: %+v", r)
	}
	out, err := run("pat", "list", "default")
	if err != nil || !strings.Contains(out, "NAME") || !strings.Contains(out, "owners") || !strings.Contains(out, "team=data") || !strings.Contains(out, "30s") {
		t.Fatalf("list: %s %v", out, err)
	}
	if _, err := run("operator", "set", "default", "owners", "--batch", "7", "--no-params"); err != nil {
		t.Fatal(err)
	}
	if r := storedRouter(engine); r.Batch != 7 || len(r.Params) != 0 || r.Every != "2m" {
		t.Fatalf("set: %+v", r)
	}
	if _, err := run("pat", "pause", "default", "owners"); err != nil || !storedRouter(engine).Paused {
		t.Fatal("pause", err)
	}
	if _, err := run("pat", "resume", "default", "owners"); err != nil || storedRouter(engine).Paused {
		t.Fatal("resume", err)
	}
	out, err = run("pat", "list", "default", "--json")
	var views []api.RouteView
	if err != nil || json.Unmarshal([]byte(out), &views) != nil || len(views) != 1 || views[0].Batch != 7 || views[0].Revision == 0 {
		t.Fatalf("list --json: %s %v", out, err)
	}
	if _, err := run("pat", "remove", "default", "owners"); err != nil || storedRouter(engine) != nil {
		t.Fatal("remove", err)
	}
}

func TestRouteCLIRefusals(t *testing.T) {
	run, engine := routerManagementApp(t)
	before := engine.LastSeq()
	for _, tc := range []struct {
		actor string
		args  []string
		want  string
	}{
		{"pat", []string{"add", "default", "owners", "--command", "advice"}, "command advice is not registered for route"},
		{"pat", []string{"add", "default", "owners"}, "--command must name an operator-registered command"},
		{"pat", []string{"add", "default", "owners", "--command", "router", "--", "sh"}, "raw commands are not accepted"},
		{"pat", []string{"add", "default", "owners", "--command", "router", "--batch", "0"}, "batch must be 1 to 50"},
		{"pat", []string{"add", "default", "owners", "--command", "router", "--recheck", "1h"}, "flag provided but not defined"},
		{"pat", []string{"add", "default", "owners", "--command", "router", "--param", "team=data", "--no-params"}, "cannot be used together"},
		{"pat", []string{"pause", "default", "missing"}, "unknown router"},
		{"pat", []string{"remove", "bad/name", "owners"}, "invalid workstream or router name"},
		{"stranger", []string{"add", "default", "owners", "--command", "router"}, "owner or operator"},
		{"pat", []string{"explode", "default"}, "usage: route"},
		{"pat", nil, "usage: route"},
	} {
		if _, err := run(tc.actor, tc.args...); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v: %v, want %q", tc.args, err, tc.want)
		}
	}
	if engine.LastSeq() != before {
		t.Fatal("a refused route command wrote events")
	}
}
