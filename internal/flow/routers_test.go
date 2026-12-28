package flow_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/instance"
)

var routeEvents = []string{flow.EvRouteSet, flow.EvRouteRemoved, flow.EvRoutePaused, flow.EvRouteResumed}

func routerHarness(t *testing.T) *harness {
	t.Helper()
	registry, err := (instance.Config{
		Commands: []instance.RegisteredCommand{
			{Name: "router", Kind: "route", Command: []string{"true"}, Actor: "operator", Params: []instance.Parameter{{Name: "team", Pattern: "[a-z]+"}}},
			{Name: "advice", Kind: "advise", Command: []string{"true"}, Actor: "operator"},
			{Name: "chat", Kind: "publish", Command: []string{"true"}},
		},
	}).LoopPolicy(nil)
	if err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, func(cfg *flow.Config) { cfg.Loops = registry })
	h.ok(h.eng.SeedOwners(ctx(), "operator", map[string][]string{"default": {"owner"}}))
	return h
}

func routeSpec(edit func(*flow.RouteSpec)) flow.RouteSpec {
	spec := flow.DefaultRouteSpec()
	spec.Name, spec.Command = "owners", "router"
	if edit != nil {
		edit(&spec)
	}
	return spec
}

func (h *harness) storedRoute(name string) *flow.StoredRoute {
	var found *flow.StoredRoute
	h.eng.View(func(st *flow.State) {
		if r := st.Workstreams["default"].Routes[name]; r != nil {
			copy := *r
			found = &copy
		}
	})
	return found
}

func TestRouterManagement(t *testing.T) {
	h := routerHarness(t)
	for want, edit := range map[string]func(*flow.RouteSpec){
		"command advice is not registered for route":  func(s *flow.RouteSpec) { s.Command = "advice" },
		"command chat is not registered for route":    func(s *flow.RouteSpec) { s.Command = "chat" },
		"command missing is not registered":           func(s *flow.RouteSpec) { s.Command = "missing" },
		"command router has an undeclared parameter":  func(s *flow.RouteSpec) { s.Params = map[string]string{"token": "x"} },
		"command router has an invalid parameter":     func(s *flow.RouteSpec) { s.Params = map[string]string{"team": "Big!"} },
		"batch must be 1 to 50":                       func(s *flow.RouteSpec) { s.Batch = 51 },
		"concurrency must be 1 to 4":                  func(s *flow.RouteSpec) { s.Concurrency = 0 },
		"timeout must be a duration from 1s to 30m0s": func(s *flow.RouteSpec) { s.Timeout = "31m" },
		"max_failures must be 1 to 20":                func(s *flow.RouteSpec) { s.MaxFailures = 21 },
		"every must be a positive duration":           func(s *flow.RouteSpec) { s.Every = "soon" },
		"only a source can be a watcher":              func(s *flow.RouteSpec) { s.Watch = &flow.WatchSpec{} },
	} {
		refused(h, flow.CodeInvalid, want, func() (flow.Result, error) {
			return h.eng.AddRoute(ctx(), "owner", "", "default", routeSpec(edit))
		})
	}
	for _, actor := range []string{"stranger", ""} {
		refused(h, flow.CodeForbidden, "owner or operator", func() (flow.Result, error) {
			return h.eng.AddRoute(ctx(), actor, "", "default", routeSpec(nil))
		})
	}
	h.ok(h.eng.AddRoute(ctx(), "owner", "", "default", routeSpec(func(s *flow.RouteSpec) { s.Params = map[string]string{"team": "data"} })))
	added := h.storedRoute("owners")
	if added == nil || added.Every != "1m" || added.Batch != 10 || added.Concurrency != 1 || added.Timeout != "2m" || added.MaxFailures != 5 || added.Paused {
		t.Fatalf("added router: %+v", added)
	}
	refused(h, flow.CodeConflict, "a stored loop with this name already exists", func() (flow.Result, error) {
		return h.eng.AddRoute(ctx(), "owner", "", "default", routeSpec(nil))
	})
	publisher := flow.DefaultPublisherSpec()
	publisher.Name, publisher.Command = "owners", "chat"
	refused(h, flow.CodeConflict, "a stored loop with this name already exists", func() (flow.Result, error) {
		return h.eng.AddPublisher(ctx(), "owner", "", "default", publisher)
	})
	refused(h, flow.CodeNotFound, "router", func() (flow.Result, error) {
		return h.eng.SetRoute(ctx(), "owner", "", "default", "missing", flow.RoutePatch{})
	})
	before := h.eng.LastSeq()
	h.ok(h.eng.SetRoute(ctx(), "owner", "", "default", "owners", flow.RoutePatch{}))
	if h.eng.LastSeq() != before {
		t.Fatal("an unchanged router wrote an event")
	}
	batch, timeout := 3, "5m"
	h.ok(h.eng.SetRoute(ctx(), "operator", "", "default", "owners", flow.RoutePatch{Batch: &batch, Timeout: &timeout}))
	set := h.storedRoute("owners")
	if set.Batch != 3 || set.Timeout != "5m" || set.Params["team"] != "data" || set.Revision <= added.Revision {
		t.Fatalf("set router: %+v", set)
	}
	refused(h, flow.CodeForbidden, "owner or operator", func() (flow.Result, error) {
		return h.eng.PauseRoute(ctx(), "stranger", "", "default", "owners")
	})
	h.ok(h.eng.PauseRoute(ctx(), "owner", "", "default", "owners"))
	paused := h.storedRoute("owners")
	if !paused.Paused || paused.Revision != set.Revision {
		t.Fatalf("paused router: %+v", paused)
	}
	before = h.eng.LastSeq()
	h.ok(h.eng.PauseRoute(ctx(), "owner", "", "default", "owners"))
	if h.eng.LastSeq() != before {
		t.Fatal("pausing a paused router wrote an event")
	}
	h.ok(h.eng.SetRoute(ctx(), "owner", "", "default", "owners", flow.RoutePatch{MaxFailures: intp(7)}))
	if changed := h.storedRoute("owners"); !changed.Paused || changed.MaxFailures != 7 {
		t.Fatalf("a set unpaused the router: %+v", changed)
	}
	h.ok(h.eng.ResumeRoute(ctx(), "owner", "", "default", "owners"))
	resumed := h.storedRoute("owners")
	if resumed.Paused || resumed.Revision <= paused.Revision {
		t.Fatalf("resumed router: %+v", resumed)
	}
	h.ok(h.eng.ResumeRoute(ctx(), "owner", "", "default", "owners"))
	if again := h.storedRoute("owners"); again.Paused || again.Revision <= resumed.Revision {
		t.Fatalf("resume on a running router: %+v", again)
	}
	want := *h.storedRoute("owners")
	h.eng = h.reload()
	if replayed := h.storedRoute("owners"); replayed == nil || replayed.Batch != want.Batch || replayed.Revision != want.Revision ||
		replayed.MaxFailures != 7 || replayed.Params["team"] != "data" || replayed.Paused {
		t.Fatalf("replayed router: %+v, want %+v", replayed, want)
	}
	refused(h, flow.CodeConflict, "stored routers", func() (flow.Result, error) {
		return h.eng.ArchiveWorkstream(ctx(), "operator", "", "default")
	})
	h.ok(h.eng.RemoveRoute(ctx(), "owner", "", "default", "owners"))
	if h.storedRoute("owners") != nil {
		t.Fatal("router not removed")
	}
	refused(h, flow.CodeNotFound, "router", func() (flow.Result, error) {
		return h.eng.RemoveRoute(ctx(), "owner", "", "default", "owners")
	})
	h.eng = h.reload()
	if h.storedRoute("owners") != nil {
		t.Fatal("removed router replayed")
	}
	for _, event := range routeEvents {
		if !flow.KnownEventType(event) || len(h.loggedEvents(event)) == 0 {
			t.Fatalf("%s: known %t, logged %d", event, flow.KnownEventType(event), len(h.loggedEvents(event)))
		}
	}
}

func TestRouterNeedsNoAdvisorOrRecommendationMode(t *testing.T) {
	h := routerHarness(t)
	h.ok(h.eng.AddRoute(ctx(), "owner", "", "default", routeSpec(nil)))
	var mode string
	var advisors int
	h.eng.View(func(st *flow.State) {
		ws := st.Workstreams["default"]
		mode, advisors = ws.RecommendationSettings().Mode, len(ws.Advisors)
	})
	if mode != flow.RecommendationOff || advisors != 0 || h.storedRoute("owners") == nil {
		t.Fatalf("mode %q, advisors %d, router %+v", mode, advisors, h.storedRoute("owners"))
	}
}

type askEvent struct {
	Type string
	Data string
}

// askPath raises an ask for a person and answers it, returning the events that path wrote.
func askPath(h *harness) []askEvent {
	h.t.Helper()
	from := h.eng.LastSeq()
	flag := h.questionAsk()
	h.ok(h.eng.ResolveFlag(ctx(), "pat", "", flag, "sqlite"))
	var events []askEvent
	for _, event := range h.eng.EventsAfter(from, 10000) {
		events = append(events, askEvent{Type: event.Type, Data: string(event.Data)})
	}
	return events
}

func TestWorkstreamWithNoRouterBehavesAsBefore(t *testing.T) {
	plain := routerHarness(t)
	got := askPath(plain)
	if len(got) < 2 {
		t.Fatalf("ask path wrote %v", got)
	}
	for _, event := range plain.eng.EventsAfter(0, 10000) {
		if slices.Contains(routeEvents, event.Type) {
			t.Fatalf("a workstream with no router wrote %s", event.Type)
		}
	}
	var view []byte
	plain.eng.View(func(st *flow.State) {
		ws := st.Workstreams["default"]
		if ws.Routes != nil {
			t.Fatalf("routes: %+v", ws.Routes)
		}
		var err error
		if view, err = json.Marshal(ws); err != nil {
			t.Fatal(err)
		}
	})
	if strings.Contains(string(view), `"routes"`) {
		t.Fatalf("a workstream with no router shows routes: %s", view)
	}

	routed := routerHarness(t)
	routed.ok(routed.eng.AddRoute(ctx(), "owner", "", "default", routeSpec(nil)))
	if with := askPath(routed); !slices.Equal(with, got) {
		t.Fatalf("a stored router changed the ask path:\nwith    %v\nwithout %v", with, got)
	}
}
