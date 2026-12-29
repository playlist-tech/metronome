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

func advisorService(t *testing.T) (*flow.Engine, http.Handler) {
	t.Helper()
	config := flow.DefaultConfig()
	config.Operators = []string{"operator"}
	registry, err := (instance.Config{Commands: []instance.RegisteredCommand{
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
	clienv.MustDispatch(t)(engine.SeedOwners(t.Context(), "operator", map[string][]string{"default": {"pat"}}))
	mode := flow.RecommendationShow
	clienv.MustDispatch(t)(engine.SetWorkstreamRecommendation(t.Context(), "pat", "", "default", flow.PartialRecommendationSettings{Mode: &mode}))
	clienv.MustDispatch(t)(engine.SyncBacklog(t.Context(), "pat", "", "default", []flow.BacklogItem{{Ref: "ACME-1", Title: "Example", Owner: "pat"}}))
	clienv.MustDispatch(t)(engine.RaiseFlag(t.Context(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskAnswer, "Which database?", "pat"))
	service := api.NewService()
	service.Ready(engine, storage)
	return engine, service
}

func TestAdvisorManagementRoutes(t *testing.T) {
	engine, service := advisorService(t)
	client := &api.Client{BaseURL: "http://metronome.test", Actor: "pat", HTTP: &http.Client{Transport: clienv.HandlerTransport{Handler: service}}}
	spec := flow.DefaultAdvisorSpec()
	spec.Name, spec.Command = "advice", "advice"
	if err := client.Post(t.Context(), "/v1/workstreams/default/advisors", "", spec, nil); err != nil {
		t.Fatal(err)
	}
	raw := map[string]any{"name": "other", "command": []string{"sh", "-c", "true"}}
	if err := client.Post(t.Context(), "/v1/workstreams/default/advisors", "", raw, nil); err == nil || !strings.Contains(err.Error(), "raw commands are not accepted") {
		t.Fatal(err)
	}
	batch := 3
	if err := client.Post(t.Context(), "/v1/workstreams/default/advisors/advice", "", flow.AdvisorPatch{Batch: &batch}, nil); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{"pause", "resume"} {
		if err := client.Post(t.Context(), "/v1/workstreams/default/advisors/advice/"+action, "", struct{}{}, nil); err != nil {
			t.Fatal(action, err)
		}
	}
	var views []api.AdvisorView
	if err := client.Get(t.Context(), "/v1/workstreams/default/advisors", &views); err != nil || len(views) != 1 || views[0].Batch != 3 || views[0].Paused {
		t.Fatalf("list: %+v %v", views, err)
	}
	stranger := *client
	stranger.Actor = "stranger"
	before := engine.LastSeq()
	if err := stranger.Post(t.Context(), "/v1/workstreams/default/advisors/advice/remove", "", struct{}{}, nil); flow.CodeOf(err) != flow.CodeForbidden {
		t.Fatal(err)
	}
	if engine.LastSeq() != before {
		t.Fatal("a refused remove wrote events")
	}
	if err := client.Post(t.Context(), "/v1/workstreams/default/advisors/advice/remove", "", struct{}{}, nil); err != nil {
		t.Fatal(err)
	}
}

func TestAdvisorLoopRoutesAreInProcessOnly(t *testing.T) {
	engine, service := advisorService(t)
	spec := flow.DefaultAdvisorSpec()
	spec.Name, spec.Command = "advice", "advice"
	clienv.MustDispatch(t)(engine.AddAdvisor(t.Context(), "pat", "", "default", spec))
	remote := &api.Client{BaseURL: "http://metronome.test", Actor: "operator", HTTP: &http.Client{Transport: clienv.HandlerTransport{Handler: service}}}
	local := &api.Client{BaseURL: "http://metronome.test", Actor: "operator", HTTP: api.LocalHTTP(service)}
	path := "/v1/workstreams/default/advisors/advice"

	var batch flow.AdvisorBatch
	if err := remote.Get(t.Context(), path+"/batch", &batch); flow.CodeOf(err) != flow.CodeForbidden || !strings.Contains(err.Error(), "in-process loop") {
		t.Fatal("a remote client read an advisor batch", err)
	}
	outsider := *local
	outsider.Actor = "stranger"
	if err := outsider.Get(t.Context(), path+"/batch", &batch); flow.CodeOf(err) != flow.CodeForbidden || len(batch.Asks) != 0 {
		t.Fatal("an advisor whose actor cannot attach was handed asks", batch.Asks, err)
	}
	if err := local.Get(t.Context(), path+"/batch?limit=5", &batch); err != nil || len(batch.Asks) != 1 || batch.Asks[0].FlagID != "F1" {
		t.Fatalf("batch: %+v %v", batch, err)
	}
	if err := local.Get(t.Context(), path+"/batch?limit=many", &batch); flow.CodeOf(err) != flow.CodeInvalid {
		t.Fatal(err)
	}
	ask := batch.Asks[0]
	reply := flow.AdvisorReply{FlagID: ask.FlagID, Token: ask.Token, Answer: "postgres", Reason: "the item stores rows", Confidence: "low"}
	before := engine.LastSeq()
	if err := remote.Post(t.Context(), path+"/attach", "", reply, nil); flow.CodeOf(err) != flow.CodeForbidden {
		t.Fatal("a remote client attached through the advisor route", err)
	}
	delivered := api.AdvisorAdvanceRequest{Asks: []flow.AdvisorDelivered{{FlagID: ask.FlagID, Token: ask.Token}}}
	for _, route := range []string{"/advance", "/dispatched", "/finished", "/failed"} {
		if err := remote.Post(t.Context(), path+route, "", delivered, nil); flow.CodeOf(err) != flow.CodeForbidden {
			t.Fatal("a remote client recorded advisor asks through", route, err)
		}
	}
	if engine.LastSeq() != before {
		t.Fatal("refused advisor loop routes wrote events")
	}
	var revision int64
	engine.View(func(st *flow.State) { revision = st.Workstreams["default"].Advisors["advice"].CursorRevision })
	requestID := flow.AdvisorRequestID("default", "advice", revision, ask.FlagID, ask.Token, ask.Delivery)
	if err := local.Post(t.Context(), path+"/attach", "", flow.AdvisorAttach{AdvisorReply: reply, AdvisorRevision: revision + 1}, nil); flow.CodeOf(err) != flow.CodeConflict ||
		!strings.Contains(err.Error(), "reconfigured") {
		t.Fatal("a reply read under another advisor definition was attached", err)
	}
	attach := flow.AdvisorAttach{AdvisorReply: reply, AdvisorRevision: revision, Delivery: ask.Delivery}
	if err := local.Post(t.Context(), path+"/attach", requestID, attach, nil); err != nil {
		t.Fatal(err)
	}
	if err := local.Post(t.Context(), path+"/attach", requestID, attach, nil); err != nil {
		t.Fatal("a retried attach", err)
	}
	var rec *flow.Recommendation
	engine.View(func(st *flow.State) { rec = st.CurrentRecommendation("F1") })
	if rec == nil || rec.By != "operator" || rec.Advisor != "advice" || rec.ConfidenceLevel != "low" || rec.ID != "F1.r1" {
		t.Fatalf("attached: %+v", rec)
	}
	if err := local.Post(t.Context(), path+"/advance", "", delivered, nil); err != nil {
		t.Fatal(err)
	}
	if err := local.Get(t.Context(), path+"/batch", &batch); err != nil || len(batch.Asks) != 0 {
		t.Fatalf("an advanced ask was offered again: %+v %v", batch.Asks, err)
	}
	clienv.MustDispatch(t)(engine.SetOwner(t.Context(), "pat", "", "I1", "operator"))
	stale := attach
	stale.Reason = "a later reason"
	if err := local.Post(t.Context(), path+"/attach", "", stale, nil); flow.CodeOf(err) != flow.CodeConflict || !strings.Contains(err.Error(), "stale") {
		t.Fatal("a stale reply was attached", err)
	}
}
