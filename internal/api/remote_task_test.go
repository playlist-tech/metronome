package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

func TestRemoteTaskLocalRoutesAndRedaction(t *testing.T) {
	ctx := t.Context()
	now := time.Now()
	storage := store.NewMemory()
	config := operatedConfig()
	eng, err := flow.NewEngine(ctx, config, storage, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	svc := api.NewService(api.AuthOptions{})
	svc.Ready(eng, storage)
	client := api.Client{BaseURL: "http://example.com", Actor: "pat", HTTP: api.LocalHTTP(svc)}
	for _, step := range []struct {
		path string
		body any
	}{
		{"/v1/backlog/sync", api.BacklogRequest{Items: []flow.BacklogItem{{Ref: "ACME-1", Title: "Example", Owner: "pat", Slices: []flow.SliceSpec{{Title: "Example", Repo: "acme/app"}}}}}},
		{"/v1/plan/start", api.PlanStartRequest{ItemID: "I1"}},
		{"/v1/items/I1/plan/approve", api.ApproveRequest{}},
	} {
		if err := client.Post(ctx, step.path, "", step.body, nil); err != nil {
			t.Fatal(err)
		}
	}
	external := func(method, path, auth, body string, want int) string {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set(api.HeaderActor, "pat")
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		out := httptest.NewRecorder()
		svc.ServeHTTP(out, req)
		if out.Code != want {
			t.Fatalf("%s %s = %d, want %d: %s", method, path, out.Code, want, out.Body.String())
		}
		return out.Body.String()
	}
	const recordPath = "/v1/runs/R1/remote-task"
	const recoverPath = "/v1/workstreams/default/dispatchers/build/recoverable-runs"
	const private = "private-status-argv"
	const recordBody = `{"task":"T1","status":["` + private + `"]}`
	external(http.MethodPost, "/v1/claims", "", `{"runner_id":"builder","dispatcher":{"origin":"stored"}}`, http.StatusBadRequest)
	hosted := flow.WithDispatcher(ctx, flow.DispatcherRef{Workstream: "default", Name: "build", Origin: "config"})
	var claim flow.Result
	if err := client.Post(hosted, "/v1/claims", "", api.ClaimRequest{RunnerID: "builder"}, &claim); err != nil {
		t.Fatal(err)
	}
	const fingerprintPath = "/v1/runs/R1/dispatch-tokens"
	fingerprint := flow.DispatchTokenFingerprint{SHA256: strings.Repeat("ab", 32), Length: 40}
	fingerprintBody, _ := json.Marshal(struct {
		Fingerprints []flow.DispatchTokenFingerprint `json:"fingerprints"`
	}{[]flow.DispatchTokenFingerprint{fingerprint}})
	for _, auth := range []string{"", "Bearer example", "Bearer " + claim.RunToken} {
		external(http.MethodPost, recordPath, auth, recordBody, http.StatusForbidden)
		external(http.MethodPost, fingerprintPath, auth, string(fingerprintBody), http.StatusForbidden)
		external(http.MethodGet, recoverPath, auth, "", http.StatusForbidden)
	}
	if err := client.Post(ctx, fingerprintPath, "", json.RawMessage(fingerprintBody), nil); flow.CodeOf(err) != flow.CodeConflict {
		t.Fatal("unscoped local request recorded fingerprints", err)
	}
	var fingerprintResponse json.RawMessage
	if err := client.Post(hosted, fingerprintPath, "", json.RawMessage(fingerprintBody), &fingerprintResponse); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(fingerprintResponse), fingerprint.SHA256) || strings.Contains(string(fingerprintResponse), `"fingerprints":`) {
		t.Fatal("fingerprints exposed in command response")
	}
	checkRedacted := func(body string) {
		t.Helper()
		if strings.Contains(body, private) || strings.Contains(body, `"status":`) || !strings.Contains(body, `"redacted":true`) || !strings.Contains(body, `"task":"T1"`) {
			t.Fatalf("not redacted: %s", body)
		}
	}
	for _, path := range []string{recordPath, recordPath, "/v1/runs/R1/heartbeat"} {
		var response json.RawMessage
		body := json.RawMessage(recordBody)
		if path != recordPath {
			body = json.RawMessage(`{}`)
		}
		if err := client.Post(hosted, path, "record-1", body, &response); err != nil {
			t.Fatal(err)
		}
		checkRedacted(string(response))
	}
	publicEvents := external(http.MethodGet, "/v1/events", "", "", http.StatusOK)
	checkRedacted(publicEvents)
	if strings.Contains(publicEvents, fingerprint.SHA256) || strings.Contains(publicEvents, `"fingerprints":`) {
		t.Fatal("private fingerprints exposed in public events")
	}
	if body := external(http.MethodGet, "/v1/runs/R1", "", "", http.StatusOK); strings.Contains(body, private) || strings.Contains(body, `"dispatcher"`) {
		t.Fatalf("private run data: %s", body)
	}
	for _, query := range []string{"", "?stage=execute", "?stage=plan", "?stage=release"} {
		var recovered []flow.RecoverableRun
		if err := client.Get(hosted, recoverPath+query, &recovered); err != nil {
			t.Fatal(err)
		}
		if query == "?stage=plan" || query == "?stage=release" {
			if len(recovered) != 0 {
				t.Fatalf("execute run exposed to %s recovery: %+v", query, recovered)
			}
		} else if len(recovered) != 1 || !recovered[0].DispatchTokensTracked || len(recovered[0].DispatchTokenFingerprints) != 1 || recovered[0].DispatchTokenFingerprints[0] != fingerprint || len(recovered[0].Status) != 1 || recovered[0].Status[0] != private {
			t.Fatalf("local recovery %q = %+v", query, recovered)
		}
	}
	if _, err := eng.NudgeRemoteTask(ctx, "T1"); err != nil {
		t.Fatal(err)
	}
	for _, want := range []bool{true, false} {
		var recovered []flow.RecoverableRun
		if err := client.Get(hosted, recoverPath, &recovered); err != nil {
			t.Fatal(err)
		}
		if len(recovered) != 1 || recovered[0].Nudged != want {
			t.Fatalf("recovery after nudge = %+v, want nudged=%v", recovered, want)
		}
	}
	if res, err := eng.NudgeRemoteTask(ctx, "T1"); err != nil || len(res.Events) != 1 {
		t.Fatalf("nudge after delivery = %+v, %v", res.Events, err)
	}
	for _, query := range []string{"?stage=", "?stage=unknown", "?stage=execute&stage=release", "?stage=%ZZ"} {
		if err := client.Get(hosted, recoverPath+query, nil); flow.CodeOf(err) != flow.CodeInvalid {
			t.Fatalf("invalid stage query %s: %v", query, err)
		}
	}
	now = now.Add(config.Lease)
	if _, err := eng.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	next := external(http.MethodPost, "/v1/claims", "", `{"runner_id":"builder"}`, http.StatusOK)
	if strings.Contains(next, `"dispatcher"`) || !strings.Contains(next, `"run_id":"R2"`) {
		t.Fatalf("external claim = %s", next)
	}
	var brief api.Brief
	if err := client.Get(ctx, "/v1/runs/R2/brief", &brief); err != nil || brief.History.PreviousRun != "R1" || brief.History.PreviousRemoteTask != "T1" {
		t.Fatalf("next brief = %+v, %v", brief.History, err)
	}
	var previous flow.Run
	if err := client.Get(ctx, "/v1/runs/"+brief.History.PreviousRun, &previous); err != nil || previous.ClosedReason != flow.CloseLeaseExpired || !strings.Contains(previous.LastNote, "remote task T1") {
		t.Fatalf("previous run = %+v, %v", previous, err)
	}
	for _, step := range []struct {
		path string
		body any
	}{
		{"/v1/backlog/sync", api.BacklogRequest{Items: []flow.BacklogItem{{Ref: "ACME-2", Title: "Plan", Owner: "pat"}}}},
		{"/v1/plan/claims", api.PlanClaimRequest{RunnerID: "builder", ItemID: "I2"}},
		{"/v1/runs/R3/remote-task", json.RawMessage(recordBody)},
	} {
		if err := client.Post(hosted, step.path, "", step.body, nil); err != nil {
			t.Fatalf("%s: %v", step.path, err)
		}
	}
	var plans []flow.RecoverableRun
	if err := client.Get(hosted, recoverPath+"?stage=plan", &plans); err != nil || len(plans) != 1 || plans[0].RunID != "R3" || plans[0].Stage != "plan" {
		t.Fatalf("local plan recovery = %+v, %v", plans, err)
	}
}

func TestRemoteNudgeRunReadIsLocalAndClearsOnlyOnGet(t *testing.T) {
	ctx := t.Context()
	now := time.Now()
	storage := store.NewMemory()
	eng, err := flow.NewEngine(ctx, operatedConfig(), storage, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	svc := api.NewService(api.AuthOptions{})
	svc.Ready(eng, storage)
	client := api.Client{BaseURL: "http://example.com", Actor: "pat", HTTP: api.LocalHTTP(svc)}
	for _, step := range []struct {
		path string
		body any
	}{
		{"/v1/backlog/sync", api.BacklogRequest{Items: []flow.BacklogItem{{Ref: "ACME-1", Title: "Example", Owner: "pat", Slices: []flow.SliceSpec{{Title: "Example", Repo: "acme/app"}}}}}},
		{"/v1/plan/start", api.PlanStartRequest{ItemID: "I1"}},
		{"/v1/items/I1/plan/approve", api.ApproveRequest{}},
	} {
		if err := client.Post(ctx, step.path, "", step.body, nil); err != nil {
			t.Fatal(err)
		}
	}
	hosted := flow.WithDispatcher(ctx, flow.DispatcherRef{Workstream: "default", Name: "build", Origin: "config"})
	var claim flow.Result
	if err := client.Post(hosted, "/v1/claims", "", api.ClaimRequest{RunnerID: "builder"}, &claim); err != nil {
		t.Fatal(err)
	}
	if err := client.Post(hosted, "/v1/runs/R1/remote-task", "", map[string]any{"task": "T1", "status": []string{"status"}}, nil); err != nil {
		t.Fatal(err)
	}
	const path = "/v1/runs/R1/remote-nudge"
	read := func(ctx context.Context, client api.Client, method string) flow.RemoteNudge {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, client.BaseURL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set(api.HeaderActor, client.Actor)
		resp, err := client.HTTP.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var nudge flow.RemoteNudge
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s %s = %d", method, path, resp.StatusCode)
		}
		if method == http.MethodGet {
			if err := json.NewDecoder(resp.Body).Decode(&nudge); err != nil {
				t.Fatal(err)
			}
		}
		return nudge
	}
	for _, auth := range []string{"", "Bearer example", "Bearer " + claim.RunToken} {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			req := httptest.NewRequest(method, path, nil)
			req.Header.Set(api.HeaderActor, "pat")
			if auth != "" {
				req.Header.Set("Authorization", auth)
			}
			out := httptest.NewRecorder()
			svc.ServeHTTP(out, req)
			if out.Code != http.StatusForbidden {
				t.Fatalf("external %s with %q = %d", method, auth, out.Code)
			}
		}
	}
	var unhosted flow.RemoteNudge
	if err := client.Get(ctx, path, &unhosted); flow.CodeOf(err) != flow.CodeForbidden {
		t.Fatalf("unhosted read = %+v %v", unhosted, err)
	}
	if nudge := read(hosted, client, http.MethodGet); nudge.Nudged {
		t.Fatal("reported a nudge before one was recorded")
	}
	if _, err := eng.NudgeRemoteTask(ctx, "T1"); err != nil {
		t.Fatal(err)
	}
	other := client
	other.Actor = "someone-else"
	if nudge := read(hosted, other, http.MethodGet); nudge.Nudged {
		t.Fatal("another actor read the run's nudge")
	}
	elsewhere := flow.WithDispatcher(ctx, flow.DispatcherRef{Workstream: "default", Name: "other", Origin: "config"})
	if nudge := read(elsewhere, client, http.MethodGet); nudge.Nudged {
		t.Fatal("another dispatcher read the run's nudge")
	}
	read(hosted, client, http.MethodHead)
	if nudge := read(hosted, client, http.MethodGet); !nudge.Nudged {
		t.Fatal("HEAD or another caller cleared the nudge")
	}
	if nudge := read(hosted, client, http.MethodGet); nudge.Nudged {
		t.Fatal("GET did not clear the nudge")
	}
	var nudged, delivered int
	for _, event := range eng.EventsAfter(0, 0) {
		switch event.Type {
		case flow.EvRemoteTaskNudged:
			nudged++
		case flow.EvRemoteTaskNudgeDelivered:
			delivered++
		}
	}
	if nudged != 1 || delivered != 1 {
		t.Fatalf("nudged %d, delivered %d", nudged, delivered)
	}
}
