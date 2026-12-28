package api_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/instance"
	"github.com/jystringfellow/metronome/internal/store"
)

func routerService(t *testing.T) (*flow.Engine, http.Handler) {
	t.Helper()
	config := flow.DefaultConfig()
	config.Operators = []string{"operator"}
	registry, err := (instance.Config{Commands: []instance.RegisteredCommand{
		{Name: "router", Kind: "route", Command: []string{"true"}, Actor: "operator"},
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
	clienv.MustDispatch(t)(engine.SeedOwners(t.Context(), "operator", map[string][]string{"default": {"pat"}}))
	service := api.NewService()
	service.Ready(engine, storage)
	return engine, service
}

func TestRouterManagementRoutes(t *testing.T) {
	engine, service := routerService(t)
	client := &api.Client{BaseURL: "http://metronome.test", Actor: "pat", HTTP: &http.Client{Transport: clienv.HandlerTransport{Handler: service}}}
	var views []api.RouteView
	if err := client.Get(t.Context(), "/v1/workstreams/default/routes", &views); err != nil || views == nil || len(views) != 0 {
		t.Fatalf("empty list: %+v %v", views, err)
	}
	if err := client.Post(t.Context(), "/v1/workstreams/default/routes", "", map[string]any{"name": "owners", "command": "router"}, nil); err != nil {
		t.Fatal(err)
	}
	raw := map[string]any{"name": "other", "command": []string{"sh", "-c", "true"}}
	if err := client.Post(t.Context(), "/v1/workstreams/default/routes", "", raw, nil); err == nil || !strings.Contains(err.Error(), "raw commands are not accepted") {
		t.Fatal(err)
	}
	batch := 3
	if err := client.Post(t.Context(), "/v1/workstreams/default/routes/owners", "", flow.RoutePatch{Batch: &batch}, nil); err != nil {
		t.Fatal(err)
	}
	if err := client.Post(t.Context(), "/v1/workstreams/default/routes/owners/pause", "", struct{}{}, nil); err != nil {
		t.Fatal(err)
	}
	if err := client.Get(t.Context(), "/v1/workstreams/default/routes", &views); err != nil || len(views) != 1 || views[0].Batch != 3 || !views[0].Paused ||
		views[0].Timeout != flow.DefaultRouteTimeout || views[0].MaxFailures != flow.DefaultRouteMaxFailures || views[0].Every != flow.DefaultRouteEvery {
		t.Fatalf("list: %+v %v", views, err)
	}
	if err := client.Post(t.Context(), "/v1/workstreams/default/routes/owners/resume", "", struct{}{}, nil); err != nil {
		t.Fatal(err)
	}
	stranger := *client
	stranger.Actor = "stranger"
	before := engine.LastSeq()
	for _, path := range []string{"/v1/workstreams/default/routes/owners/remove", "/v1/workstreams/default/routes/owners/pause", "/v1/workstreams/default/routes/owners"} {
		if err := stranger.Post(t.Context(), path, "", struct{}{}, nil); flow.CodeOf(err) != flow.CodeForbidden {
			t.Fatal(path, err)
		}
	}
	if engine.LastSeq() != before {
		t.Fatal("a refused router change wrote events")
	}
	if err := client.Post(t.Context(), "/v1/workstreams/default/routes/owners/remove", "", struct{}{}, nil); err != nil {
		t.Fatal(err)
	}
	if err := client.Post(t.Context(), "/v1/workstreams/default/routes/owners/remove", "", struct{}{}, nil); flow.CodeOf(err) != flow.CodeNotFound {
		t.Fatal(err)
	}
	if err := client.Get(t.Context(), "/v1/workstreams/missing/routes", &views); flow.CodeOf(err) != flow.CodeNotFound {
		t.Fatal(err)
	}
}
