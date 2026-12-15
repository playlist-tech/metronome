package api_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

func TestSendBackWithCriteriaAPI(t *testing.T) {
	ctx := context.Background()
	storage := store.NewMemory()
	engine, err := flow.NewEngine(ctx, flow.DefaultConfig(), storage, nil)
	if err != nil {
		t.Fatal(err)
	}
	must := func(_ flow.Result, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(engine.SyncBacklog(ctx, "pat", "", "", []flow.BacklogItem{{Ref: "acme#1", Title: "Example", Owner: "pat"}}))
	must(engine.StartPlan(ctx, "pat", "", "", "I1"))
	must(engine.ProposePlan(ctx, "planner", "", "I1", []flow.SliceSpec{{Title: "Slice", Repo: "acme/app"}}, ""))
	service := api.NewService()
	service.Ready(engine, storage)
	server := httptest.NewServer(service)
	defer server.Close()
	client := api.Client{BaseURL: server.URL, Actor: "pat"}
	path := "/v1/items/I1/plan/send-back"
	before := engine.LastSeq()
	for _, body := range [][]byte{
		[]byte(`{"reason":"Split","criteria":{"revision":0,"criteria":["bad \xff"]}}`),
		[]byte(`{"reason":"Split","criteria":{"revision":0,"criteria":["CSV"],"extra":true}}`),
	} {
		request, err := http.NewRequest(http.MethodPost, server.URL+path, bytes.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set(api.HeaderActor, "pat")
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		if response.StatusCode != http.StatusBadRequest || engine.LastSeq() != before {
			t.Fatalf("%s: status %d", body, response.StatusCode)
		}
	}
	revision := int64(0)
	if err := client.Post(ctx, path, "", api.SendBackRequest{Reason: "Split\nby format", Criteria: &flow.SendBackCriteria{Revision: &revision, Criteria: []string{"CSV"}}}, nil); err != nil {
		t.Fatal(err)
	}
	engine.View(func(state *flow.State) {
		it := state.ItemView("I1")
		if !reflect.DeepEqual(it.Criteria, []string{"CSV"}) || it.CriteriaRevision != 1 || len(it.SendBacks) != 1 || it.SendBacks[0].CriteriaRevision != 1 || it.SendBackReason != "Split\nby format" {
			t.Fatal(it)
		}
	})
}
