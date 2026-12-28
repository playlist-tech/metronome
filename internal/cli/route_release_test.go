package cli

import (
	"io"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/instance"
	"github.com/jystringfellow/metronome/internal/store"
	"github.com/jystringfellow/metronome/internal/supervise"
)

// A router whose command no longer resolves is disabled, and the asks it holds go back to their owners without
// being retired, so the fixed router routes them again.
func TestDisabledRouterReturnsTheAsksItHolds(t *testing.T) {
	config := flow.DefaultConfig()
	config.Operators = []string{"operator"}
	registered, err := (instance.Config{Commands: []instance.RegisteredCommand{
		{Name: "router", Kind: "route", Command: []string{"true"}, Actor: "operator"},
	}}).LoopPolicy(nil)
	if err != nil {
		t.Fatal(err)
	}
	config.Loops = registered
	engine, err := flow.NewEngine(t.Context(), config, store.NewMemory(), nil)
	if err != nil {
		t.Fatal(err)
	}
	must := func(_ flow.Result, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(engine.SeedOwners(t.Context(), "operator", map[string][]string{"default": {"owner"}}))
	must(engine.SyncBacklog(t.Context(), "owner", "", "default", []flow.BacklogItem{{Ref: "ACME-1", Title: "Example", Owner: "pat"}}))
	spec := flow.DefaultRouteSpec()
	spec.Name, spec.Command = "owners", "router"
	must(engine.AddRoute(t.Context(), "owner", "", "default", spec))
	mode := flow.RoutingOn
	kinds, answerers := []string{"answer"}, []string{"lee"}
	must(engine.SetWorkstreamRouting(t.Context(), "owner", "", "default", flow.PartialRoutingSettings{Mode: &mode, Kinds: &kinds, Answerers: &answerers}))
	must(engine.RaiseFlag(t.Context(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskAnswer, "Which database?", "outside-team"))
	batch, err := engine.RouteBatch(t.Context(), "operator", "default", "owners", 10)
	if err != nil || len(batch.Tokens) != 1 {
		t.Fatalf("batch = %+v, %v", batch, err)
	}
	if out, err := engine.HandOffRoute(t.Context(), "operator", "default", "owners", batch.Tokens); err != nil || len(out.Routed) != 1 {
		t.Fatalf("handoff = %+v, %v", out, err)
	}
	flagID := batch.Tokens[0].FlagID

	// The instance file no longer registers the router's command.
	missing, err := (instance.Config{}).LoopPolicy(nil)
	if err != nil {
		t.Fatal(err)
	}
	service := api.NewService()
	health := supervise.NewHealth(time.Now, nil)
	a := &app{client: &api.Client{BaseURL: "http://metronome.local", Actor: "operator", HTTP: api.LocalHTTP(service)}, out: io.Discard, errOut: io.Discard,
		dispatchSecrets: &dispatchSecrets{}, envSecrets: []string{}}
	super := supervise.New(t.Context(), supervise.Options{Health: health})
	loops := &storedLoops{app: a, registry: missing, super: super, health: health, current: map[string]int64{}}
	loops.reconcile(engine)

	var status supervise.LoopStatus
	for _, loop := range health.Snapshot().Loops {
		if loop.Name == api.StoredRouteLoopName("default", "owners") {
			status = loop
		}
	}
	if status.State != "stopped" {
		t.Fatalf("router loop = %+v, want it disabled", status)
	}
	var f flow.Flag
	engine.View(func(st *flow.State) { f = *st.Flags[flagID] })
	if f.Routed != nil || f.Closed || f.RouteLog == nil || len(f.RouteLog.Returns) != 1 || f.RouteLog.Returns[0].Reason != flow.RouteReturnDisabled {
		t.Fatalf("held ask not returned as disabled: routed=%+v log=%+v", f.Routed, f.RouteLog)
	}
	again, err := engine.RouteBatch(t.Context(), "operator", "default", "owners", 10)
	if err != nil || len(again.Tokens) != 1 || again.Tokens[0].HandoffID != batch.Tokens[0].HandoffID {
		t.Fatalf("the returned ask is not routable again at its revision: %+v, %v", again, err)
	}
}
