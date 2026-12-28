package cli

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/instance"
	"github.com/jystringfellow/metronome/internal/store"
	"github.com/jystringfellow/metronome/internal/supervise"
)

// heldRouteAsk returns an engine whose stored router "owners" holds one routed ask, with that ask's id and handoff.
func heldRouteAsk(t *testing.T) (*flow.Engine, flow.RouteHandoffRef) {
	t.Helper()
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
	return engine, batch.Tokens[0]
}

func routeFlag(engine *flow.Engine, id string) flow.Flag {
	var f flow.Flag
	engine.View(func(st *flow.State) { f = st.FlagView(st.Flags[id]) })
	return f
}

func routeReturns(f flow.Flag) []string {
	var reasons []string
	if f.RouteLog != nil {
		for _, ret := range f.RouteLog.Returns {
			reasons = append(reasons, ret.Reason)
		}
	}
	return reasons
}

func routeLoopStatus(health *supervise.Health) supervise.LoopStatus {
	for _, loop := range health.Snapshot().Loops {
		if loop.Name == api.StoredRouteLoopName("default", "owners") {
			return loop
		}
	}
	return supervise.LoopStatus{}
}

// assertRoutableAgain checks that the router, once resumed, is handed the returned ask again at the same revision.
func assertRoutableAgain(t *testing.T, engine *flow.Engine, ref flow.RouteHandoffRef) {
	t.Helper()
	if _, err := engine.ResumeRoute(t.Context(), "owner", "", "default", "owners"); err != nil {
		t.Fatal(err)
	}
	again, err := engine.RouteBatch(t.Context(), "operator", "default", "owners", 10)
	if err != nil || len(again.Tokens) != 1 || again.Tokens[0].FlagID != ref.FlagID || again.Tokens[0].HandoffID != ref.HandoffID {
		t.Fatalf("the returned ask is not routable again at its revision: %+v, %v", again, err)
	}
}

func unresolvedRouteLoops(t *testing.T) (*storedLoops, *supervise.Health) {
	t.Helper()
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
	return &storedLoops{app: a, registry: missing, super: super, health: health, current: map[string]int64{}}, health
}

// A router whose command no longer resolves is disabled, and the asks it holds go back to their owners once, without
// being retired, so the fixed router routes them again. Later reconciles of the disabled loop return nothing more.
func TestDisabledRouterReturnsTheAsksItHolds(t *testing.T) {
	engine, ref := heldRouteAsk(t)
	loops, health := unresolvedRouteLoops(t)
	loops.reconcile(engine)
	if status := routeLoopStatus(health); status.State != "stopped" {
		t.Fatalf("router loop = %+v, want it disabled", status)
	}
	f := routeFlag(engine, ref.FlagID)
	if f.Routed != nil || f.Closed || strings.Join(routeReturns(f), ",") != flow.RouteReturnUnresolved {
		t.Fatalf("held ask not returned as unresolved: routed=%+v log=%+v", f.Routed, f.RouteLog)
	}
	again, err := engine.RouteBatch(t.Context(), "operator", "default", "owners", 10)
	if err != nil || len(again.Tokens) != 1 || again.Tokens[0].HandoffID != ref.HandoffID {
		t.Fatalf("the returned ask is not routable again at its revision: %+v, %v", again, err)
	}
	if _, err := engine.HandOffRoute(t.Context(), "operator", "default", "owners", again.Tokens); err != nil {
		t.Fatal(err)
	}
	loops.reconcile(engine)
	loops.reconcile(engine)
	if f := routeFlag(engine, ref.FlagID); f.Routed == nil || len(routeReturns(f)) != 1 {
		t.Fatalf("a later reconcile of the disabled router returned its asks again: routed=%+v log=%+v", f.Routed, f.RouteLog)
	}
}

// A failed hand-back when a router is disabled is tried again on the next reconcile, and loop health says so in the
// meantime, rather than leaving the ask routed to a router that will never answer.
func TestDisabledRouterRetriesAFailedReturn(t *testing.T) {
	engine, ref := heldRouteAsk(t)
	loops, health := unresolvedRouteLoops(t)
	release := releaseUnresolvedRoute
	t.Cleanup(func() { releaseUnresolvedRoute = release })
	releaseUnresolvedRoute = func(*flow.Engine, string, string) error { return errors.New("store unavailable") }
	loops.reconcile(engine)
	if status := routeLoopStatus(health); status.State != "stopped" || !strings.Contains(status.LastError, errRouteRelease.Error()) {
		t.Fatalf("router loop = %+v, want it disabled with the failed return named", status)
	}
	if f := routeFlag(engine, ref.FlagID); f.Routed == nil {
		t.Fatalf("ask returned although the return failed: %+v", f.RouteLog)
	}
	releaseUnresolvedRoute = release
	loops.reconcile(engine)
	f := routeFlag(engine, ref.FlagID)
	if f.Routed != nil || strings.Join(routeReturns(f), ",") != flow.RouteReturnUnresolved {
		t.Fatalf("the next reconcile did not return the held ask: routed=%+v log=%+v", f.Routed, f.RouteLog)
	}
	if status := routeLoopStatus(health); status.State != "stopped" || strings.Contains(status.LastError, errRouteRelease.Error()) {
		t.Fatalf("router loop = %+v, want the failed return cleared from its reason", status)
	}
	loops.reconcile(engine)
	if got := routeReturns(routeFlag(engine, ref.FlagID)); len(got) != 1 {
		t.Fatalf("returns = %v, want the ask returned once", got)
	}
}

// A router that stops after max_failures returns the asks it holds once, as stopped, before loop health records the
// stop; the resumed router routes them again at the same revision.
func TestStoppedRouterReturnsTheAsksItHoldsAndResumeRoutesThemAgain(t *testing.T) {
	engine, ref := heldRouteAsk(t)
	a := &app{client: &api.Client{BaseURL: "http://metronome.local", Actor: "operator", HTTP: api.LocalHTTP(api.Handler(engine))}, out: io.Discard, errOut: io.Discard}
	path := "/v1/workstreams/default/routes/owners"
	releases := 0
	round := routeRoundWith(2, func(context.Context, *app, *bool) error { return errRouteBatch }, func(ctx context.Context, local *app) error {
		releases++
		return local.releaseRoute(ctx, path, flow.RouteReturnStopped)
	})
	if err := round(t.Context(), a); !errors.Is(err, errRouteBatch) || releases != 0 {
		t.Fatalf("first failed round = %v (releases %d), want a plain failure", err, releases)
	}
	if f := routeFlag(engine, ref.FlagID); f.Routed == nil {
		t.Fatal("ask returned before the router stopped")
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- round(ctx, a) }()
	deadline := time.Now().Add(5 * time.Second)
	for routeFlag(engine, ref.FlagID).Routed != nil && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	if err := <-done; err == nil || !strings.Contains(err.Error(), "stopped after 2 failed rounds") {
		t.Fatalf("stopping round = %v", err)
	}
	f := routeFlag(engine, ref.FlagID)
	if f.Routed != nil || f.Closed || strings.Join(routeReturns(f), ",") != flow.RouteReturnStopped || releases != 1 {
		t.Fatalf("held ask not returned once as stopped: routed=%+v log=%+v releases=%d", f.Routed, f.RouteLog, releases)
	}
	assertRoutableAgain(t, engine, ref)
}
