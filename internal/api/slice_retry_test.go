package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

func TestSliceRetryHTTPContract(t *testing.T) {
	storage := store.NewMemory()
	clock := &parkedHeldClock{now: time.Now().UTC()}
	cfg := operatedConfig()
	eng, err := flow.NewEngine(t.Context(), cfg, storage, clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	ok, ctx := boardRequireResult(t), t.Context()
	ok(eng.SyncBacklog(ctx, "pat", "", "default", []flow.BacklogItem{{Ref: "EX-1", Title: "Example work", Owner: "pat",
		Slices: []flow.SliceSpec{{Title: "Example slice", Repo: "acme/app"}, {Title: "Docs", Repo: "acme/docs"}}}}))
	ok(eng.StartPlan(ctx, "pat", "", "default", "I1"))
	ok(eng.ApprovePlan(ctx, "pat", "", "I1", nil))
	claimed, err := eng.Claim(ctx, "laptop", "", "laptop", "", "I1.1")
	if err != nil {
		t.Fatal(err)
	}
	claim, _ := flow.ClaimFrom(claimed)
	ok(eng.FlagRun(ctx, "laptop", "", claim.RunID, flow.AskAnswer, "Which endpoint?", ""))
	clock.advance(cfg.AskTimeout)
	ok(eng.Tick(ctx))
	live, err := eng.Claim(ctx, "cloud", "", "cloud", "", "I1.2")
	if err != nil {
		t.Fatal(err)
	}

	service := api.NewService()
	service.Ready(eng, storage)
	server := httptest.NewServer(service)
	defer server.Close()
	const path = "/v1/slices/I1.1/retry"
	client := api.Client{BaseURL: server.URL, HTTP: server.Client()}
	before := eng.LastSeq()

	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, server.URL+path, strings.NewReader(`{"reason":"go with v2"}`))
	req.Header.Set("Authorization", "Bearer "+live.RunToken)
	response, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusForbidden || eng.LastSeq() != before {
		t.Fatalf("run-token retry: %d", response.StatusCode)
	}

	for _, test := range []struct {
		actor  string
		reason string
		code   flow.ErrorCode
	}{
		{"lee", "go with v2", flow.CodeForbidden},
		{"pat", "", flow.CodeInvalid},
		{"pat", "invalid\nreason", flow.CodeInvalid},
		{"pat", "ghp_" + strings.Repeat("a", 36), flow.CodeInvalid},
		{"pat", live.RunToken, flow.CodeInvalid},
	} {
		client.Actor = test.actor
		err := client.Post(ctx, path, "retry", api.SliceRetryRequest{Reason: test.reason}, nil)
		if flow.CodeOf(err) != test.code || eng.LastSeq() != before {
			t.Fatal(test.actor, err, eng.LastSeq())
		}
		if (strings.HasPrefix(test.reason, "ghp_") || test.reason == live.RunToken) && strings.Contains(err.Error(), test.reason) {
			t.Fatal("credential echoed in rejection")
		}
	}
	client.Actor = "operator"
	if err := client.Post(ctx, "/v1/slices/I1.2/retry", "not-held", api.SliceRetryRequest{Reason: "go"}, nil); flow.CodeOf(err) != flow.CodeConflict {
		t.Fatal(err)
	}

	var original, replay flow.Result
	if err := client.Post(ctx, path, "retry", api.SliceRetryRequest{Reason: "go with v2"}, &original); err != nil {
		t.Fatal(err)
	}
	if len(original.Events) != 2 || original.Events[0].Type != flow.EvSliceRetried || original.Events[1].Type != flow.EvFlagResolved {
		t.Fatalf("events = %+v", original.Events)
	}
	seq := eng.LastSeq()
	if err := client.Post(ctx, path, "retry", api.SliceRetryRequest{Reason: "go with v2"}, &replay); err != nil || !replay.Duplicate || !reflect.DeepEqual(replay.Events, original.Events) {
		t.Fatal(err, replay)
	}
	if err := client.Post(ctx, path, "retry", api.SliceRetryRequest{Reason: "changed"}, nil); flow.CodeOf(err) != flow.CodeConflict {
		t.Fatal(err)
	}
	client.Actor = "pat"
	if err := client.Post(ctx, path, "retry", api.SliceRetryRequest{Reason: "go with v2"}, nil); flow.CodeOf(err) != flow.CodeConflict {
		t.Fatal(err)
	}
	if eng.LastSeq() != seq {
		t.Fatal("replays appended events")
	}

	board := httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/board", nil)
	board.Header.Set(api.HeaderActor, "pat")
	recorder := httptest.NewRecorder()
	api.Handler(eng).ServeHTTP(recorder, board)
	var view struct {
		Slices []struct {
			ID       string           `json:"id"`
			HoldAsks []map[string]any `json:"hold_asks"`
		} `json:"slices"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	for _, sl := range view.Slices {
		if sl.ID == "I1.1" && len(sl.HoldAsks) != 0 {
			t.Fatalf("hold asks after retry = %v", sl.HoldAsks)
		}
	}
	eng.View(func(st *flow.State) {
		var f *flow.Flag
		for _, candidate := range st.Flags {
			if candidate.Subject.ID == "I1.1" && candidate.Ask == flow.AskAnswer {
				f = candidate
			}
		}
		if f == nil || !f.Closed || f.AnsweredBy != "operator" || f.Retry == nil || f.Retry.By != "operator" || f.Retry.Reason != "go with v2" || f.Retry.At.IsZero() {
			t.Fatalf("flag = %+v", f)
		}
	})
}

func TestSliceRetryAuthRefusals(t *testing.T) {
	for _, anonymous := range []bool{false, true} {
		fixture := newBoardFixture(t, false)
		options := fixture.options
		options.AnonymousReads = anonymous
		fixture.use(options, false)
		session := fixture.signIn("operator", "operator-sub", time.Hour)
		ok := boardRequireResult(t)
		ok(fixture.eng.SyncBacklog(t.Context(), "operator", "", "", []flow.BacklogItem{{Ref: "ACME-1", Title: "Export", Owner: "operator"}}))
		result, err := fixture.eng.ClaimPlan(t.Context(), "operator", "claim", "runner", "", "I1")
		if err != nil || result.RunToken == "" {
			t.Fatal("could not mint run token", err)
		}
		before := fixture.eng.LastSeq()
		const path = "/v1/slices/I1.1/retry"
		const body = `{"reason":"go"}`
		fixture.request(boardRequest{method: http.MethodPost, path: path, body: body}).check(t, http.StatusUnauthorized)
		request := fixture.marked(path, session)
		request.body = body
		fixture.request(request).check(t, http.StatusForbidden)
		fixture.request(boardRequest{method: http.MethodPost, path: path, body: body, authorization: "Bearer " + result.RunToken}).check(t, http.StatusForbidden)
		if fixture.eng.LastSeq() != before {
			t.Fatal("refusal wrote events")
		}
	}
}

func TestSliceCreateRetryAuthRefusals(t *testing.T) {
	fixture := newBoardFixture(t, false)
	session := fixture.signIn("operator", "operator-sub", time.Hour)
	ok := boardRequireResult(t)
	ok(fixture.eng.SyncBacklog(t.Context(), "operator", "", "", []flow.BacklogItem{{Ref: "ACME-1", Title: "Export", Owner: "operator"}}))
	result, err := fixture.eng.ClaimPlan(t.Context(), "operator", "claim", "runner", "", "I1")
	if err != nil || result.RunToken == "" {
		t.Fatal("could not mint run token", err)
	}
	before := fixture.eng.LastSeq()
	for _, path := range []string{"/v1/slices/I1.1/retry-create", "/v1/workstreams/default/sources/ado/retry-creates"} {
		const body = `{"reason":"go","code":"create_failed"}`
		fixture.request(boardRequest{method: http.MethodPost, path: path, body: body}).check(t, http.StatusUnauthorized)
		request := fixture.marked(path, session)
		request.body = body
		fixture.request(request).check(t, http.StatusForbidden)
		fixture.request(boardRequest{method: http.MethodPost, path: path, body: body, authorization: "Bearer " + result.RunToken}).check(t, http.StatusForbidden)
	}
	if fixture.eng.LastSeq() != before {
		t.Fatal("refusal wrote events")
	}
}

func TestSliceCreateRetryHTTPSuccessAndReplay(t *testing.T) {
	storage := store.NewMemory()
	eng, err := flow.NewEngine(t.Context(), operatedConfig(), storage, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	ok, ctx := boardRequireResult(t), t.Context()
	ok(eng.SyncBacklog(ctx, "pat", "", "default", []flow.BacklogItem{{Ref: "EX-1", Title: "Example work", Owner: "pat",
		Slices: []flow.SliceSpec{{Title: "Example slice", Repo: "acme/app"}, {Title: "Docs", Repo: "acme/docs"}}}}))
	ok(eng.StartPlan(ctx, "pat", "", "default", "I1"))
	ok(eng.ApprovePlan(ctx, "pat", "", "I1", nil))
	eng.View(func(s *flow.State) { s.Items["I1"].Source = "ado" })

	service := api.NewService()
	service.Ready(eng, storage)
	server := httptest.NewServer(service)
	defer server.Close()
	client := api.Client{BaseURL: server.URL, HTTP: server.Client(), Actor: "pat"}

	const path = "/v1/slices/I1.1/retry-create"
	var original, replay flow.Result
	if err := client.Post(ctx, path, "retry-create", api.SliceCreateRetryRequest{Reason: "ADO accepts it now", Code: "create_failed"}, &original); err != nil {
		t.Fatal(err)
	}
	if len(original.Events) != 1 || original.Events[0].Type != flow.EvSliceCreateRetried || original.Events[0].Actor != "pat" {
		t.Fatalf("events = %+v", original.Events)
	}
	var payload struct {
		SliceIDs     []string `json:"slice_ids"`
		PreviousCode string   `json:"previous_code"`
		Reason       string   `json:"reason"`
	}
	if err := json.Unmarshal(original.Events[0].Data, &payload); err != nil || !reflect.DeepEqual(payload.SliceIDs, []string{"I1.1"}) || payload.PreviousCode != "create_failed" || payload.Reason != "ADO accepts it now" {
		t.Fatal(payload, err)
	}
	seq := eng.LastSeq()
	if err := client.Post(ctx, path, "retry-create", api.SliceCreateRetryRequest{Reason: "ADO accepts it now", Code: "create_failed"}, &replay); err != nil || !replay.Duplicate || eng.LastSeq() != seq {
		t.Fatal("repeated request id was not a duplicate", err, replay)
	}
	var conflict flow.Result
	if err := client.Post(ctx, path, "retry-create", api.SliceCreateRetryRequest{Reason: "ADO accepts it now", Code: "create_config"}, &conflict); err == nil || !strings.Contains(err.Error(), "different command") || conflict.Duplicate || eng.LastSeq() != seq {
		t.Fatal("repeated request id with a different code was not a conflict", err, conflict)
	}

	client.Actor = "operator"
	const bulk = "/v1/workstreams/default/sources/ado/retry-creates"
	var fan flow.Result
	if err := client.Post(ctx, bulk, "bulk", api.SliceCreatesRetryRequest{Reason: "ADO is back", Code: "create_failed"}, &fan); err != nil {
		t.Fatal(err)
	}
	if len(fan.Events) != 1 || !strings.Contains(string(fan.Events[0].Data), `"slice_ids":["I1.1","I1.2"]`) {
		t.Fatalf("bulk events = %+v", fan.Events)
	}
}
