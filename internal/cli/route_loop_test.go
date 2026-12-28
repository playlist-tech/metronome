package cli

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
)

func TestRouterEnvHoldsNoMetronomeCredential(t *testing.T) {
	base := []string{"PATH=/usr/bin", "METRONOME_TOKEN=secret", "METRONOME_URL=http://127.0.0.1:1", "METRONOME_BOARD_URL=http://board", "GITHUB_TOKEN=gh-secret", "GH_TOKEN=gh-secret"}
	env := routeEnv(base, []string{"METRONOME_PARAM_TEAM=data"}, "default", "owners")
	joined := strings.Join(env, "\n")
	for _, leaked := range []string{"secret", "METRONOME_URL", "METRONOME_BOARD_URL", "METRONOME_TOKEN", "GITHUB_TOKEN"} {
		if strings.Contains(joined, leaked) {
			t.Fatalf("router environment carries %q: %v", leaked, env)
		}
	}
	for _, kept := range []string{"PATH=/usr/bin", "METRONOME_PARAM_TEAM=data", "METRONOME_ROUTER=owners", "METRONOME_WORKSTREAM=default"} {
		if !strings.Contains(joined, kept) {
			t.Fatalf("router environment lost %q: %v", kept, env)
		}
	}
}

func TestRunRouterReadsTheBriefOnStdinOnly(t *testing.T) {
	batch := flow.RouteBatch{SchemaVersion: 1, Workstream: "default", Router: "owners", Asks: []flow.RouteBrief{{FlagID: "F1", HandoffID: "rh-1", Question: "Which database?"}}}
	script := `input=$(cat); case "$input" in *'"flag_id":"F1"'*) ;; *) exit 3;; esac; case "$*" in *Which*) exit 4;; esac; printf '{"answers":[{"flag_id":"F1","handoff_id":"rh-1","answer":"Postgres","answered_by":"lee","kind":"person","verification":"signed in"}]}'`
	reply, err := runRouter(t.Context(), []string{"/bin/sh", "-c", script, "router"}, []string{"PATH=/usr/bin:/bin"}, batch, 10*time.Second)
	if err != nil || len(reply.Answers) != 1 || reply.Answers[0].AnsweredBy != "lee" {
		t.Fatalf("reply = %+v, %v", reply, err)
	}
}

func TestRunRouterRejectsAnAnswerForAHandoffItNeverIssued(t *testing.T) {
	batch := flow.RouteBatch{SchemaVersion: 1, Asks: []flow.RouteBrief{{FlagID: "F1", HandoffID: "rh-1", Question: "q"}}}
	script := `cat >/dev/null; printf '{"answers":[{"flag_id":"F1","handoff_id":"rh-other","answer":"x","answered_by":"lee","kind":"person","verification":"v"}]}'`
	if _, err := runRouter(t.Context(), []string{"/bin/sh", "-c", script}, []string{"PATH=/usr/bin:/bin"}, batch, 10*time.Second); err == nil {
		t.Fatal("an answer with a handoff id the host never issued was accepted")
	}
}

func TestRunRouterTimesOut(t *testing.T) {
	batch := flow.RouteBatch{SchemaVersion: 1, Asks: []flow.RouteBrief{{FlagID: "F1", HandoffID: "rh-1"}}}
	if _, err := runRouter(t.Context(), []string{"/bin/sh", "-c", "sleep 30"}, []string{"PATH=/usr/bin:/bin"}, batch, 200*time.Millisecond); err != errRouteTimeout {
		t.Fatalf("err = %v, want the timeout", err)
	}
}

func TestRunRouterCancelledRoundIsNotUnusable(t *testing.T) {
	batch := flow.RouteBatch{SchemaVersion: 1, Asks: []flow.RouteBrief{{FlagID: "F1", HandoffID: "rh-1"}}}
	ctx, cancel := context.WithCancel(t.Context())
	time.AfterFunc(100*time.Millisecond, cancel)
	_, err := runRouter(ctx, []string{"/bin/sh", "-c", "sleep 30"}, []string{"PATH=/usr/bin:/bin"}, batch, 10*time.Second)
	if !errors.Is(err, context.Canceled) || errors.Is(err, errRouteCommand) || errors.Is(err, errRouteTimeout) {
		t.Fatalf("err = %v, want the cancellation", err)
	}
}

// scriptedRounds runs routeRoundWith over a fixed sequence of round results: "fail", "ok" (ran the router and
// succeeded) or "empty" (nothing to route).
func scriptedRounds(maxFailures int, script []string) (round func(context.Context) error) {
	i := 0
	inner := routeRoundWith(maxFailures, func(ctx context.Context, _ *app, ran *bool) error {
		step := script[i]
		i++
		switch step {
		case "fail":
			return errRouteBatch
		case "ok":
			*ran = true
		}
		return nil
	}, func(context.Context, *app) error { return nil })
	return func(ctx context.Context) error { return inner(ctx, nil) }
}

func TestRouteRoundStopsAfterMaxFailuresInARow(t *testing.T) {
	round := scriptedRounds(3, []string{"fail", "fail", "fail"})
	for n := 1; n <= 2; n++ {
		if err := round(t.Context()); !errors.Is(err, errRouteBatch) || strings.Contains(err.Error(), "stopped") {
			t.Fatalf("round %d = %v, want a plain failure", n, err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- round(ctx) }()
	select {
	case err := <-done:
		t.Fatalf("the loop did not stop and hold after 3 failures: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	cancel()
	err := <-done
	if err == nil || !strings.Contains(err.Error(), "stopped after 3 failed rounds in a row") || !errors.Is(err, errRouteBatch) {
		t.Fatalf("stopped error = %v", err)
	}
}

func TestRouteRoundEmptyRoundsNeitherResetNorCountFailures(t *testing.T) {
	// Two failures, an empty round, then a third failure: still three in a row, so it stops there.
	round := scriptedRounds(3, []string{"fail", "empty", "fail", "empty", "fail"})
	for n, want := range []bool{true, false, true, false} {
		err := round(t.Context())
		if (err != nil) != want || (err != nil && strings.Contains(err.Error(), "stopped")) {
			t.Fatalf("round %d = %v, want error %v and no stop", n+1, err, want)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- round(ctx) }()
	select {
	case err := <-done:
		t.Fatalf("empty rounds reset the failure count: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	cancel()
	<-done
}

func TestRouteRoundARoundThatRanResetsTheFailureCount(t *testing.T) {
	round := scriptedRounds(2, []string{"fail", "ok", "fail", "ok"})
	for n, want := range []bool{true, false, true, false} {
		if err := round(t.Context()); (err != nil) != want || (err != nil && strings.Contains(err.Error(), "stopped")) {
			t.Fatalf("round %d = %v", n+1, err)
		}
	}
}

// A failed /return for one ask must not make the round treat asks the router already answered as unanswered.
func TestRouteOnceFailedReturnLeavesAnsweredBriefsAlone(t *testing.T) {
	var mu sync.Mutex
	var returned, answered []string
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var body []byte
		if r.Body != nil {
			body, _ = io.ReadAll(r.Body)
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/batch"):
			_ = json.NewEncoder(w).Encode(api.RouteBatchResponse{
				Batch: flow.RouteBatch{SchemaVersion: 1, Workstream: "default", Router: "owners", Asks: []flow.RouteBrief{
					{FlagID: "F1", HandoffID: "rh-1"}, {FlagID: "F2", HandoffID: "rh-2"}, {FlagID: "F3", HandoffID: "rh-3"}}},
				Handoffs: []flow.RouteHandoffRef{{FlagID: "F1", HandoffID: "rh-1"}, {FlagID: "F2", HandoffID: "rh-2"}, {FlagID: "F3", HandoffID: "rh-3"}},
			})
		case strings.HasSuffix(r.URL.Path, "/handoff"):
			_, _ = w.Write([]byte(`{"routed":["F1","F2","F3"]}`))
		case strings.HasSuffix(r.URL.Path, "/answer"):
			var ans flow.RouteAnswer
			_ = json.Unmarshal(body, &ans)
			mu.Lock()
			answered = append(answered, ans.FlagID)
			mu.Unlock()
			_, _ = w.Write([]byte(`{"settled":true}`))
		case strings.HasSuffix(r.URL.Path, "/return"):
			var req api.RouteReturnRequest
			_ = json.Unmarshal(body, &req)
			mu.Lock()
			returned = append(returned, req.Ref.FlagID)
			mu.Unlock()
			if req.Ref.FlagID == "F1" {
				http.Error(w, `{"error":"down"}`, http.StatusInternalServerError)
				return
			}
			_, _ = w.Write([]byte(`{}`))
		default:
			http.NotFound(w, r)
		}
	})
	a := &app{client: &api.Client{BaseURL: "http://metronome.local", Actor: "operator", HTTP: api.LocalHTTP(handler)}, out: io.Discard, errOut: io.Discard}
	// F1 is not named by the router and its return fails; F2 and F3 are answered and must stay answered.
	script := `cat >/dev/null; printf '{"answers":[{"flag_id":"F2","handoff_id":"rh-2","answer":"a","answered_by":"lee","kind":"person","verification":"v"},{"flag_id":"F3","handoff_id":"rh-3","answer":"b","answered_by":"lee","kind":"person","verification":"v"}]}'`
	stored := flow.StoredRoute{RouteSpec: flow.RouteSpec{SourceSpec: flow.SourceSpec{Name: "owners"}, Batch: 3, Concurrency: 1, Timeout: "10s", MaxFailures: 3}}
	ran := false
	err := a.routeOnce(t.Context(), "/v1/workstreams/default/routes/owners", "default", stored, []string{"/bin/sh", "-c", script}, []string{"PATH=/usr/bin:/bin"}, &ran)
	if !errors.Is(err, errRouteRecord) {
		t.Fatalf("err = %v, want the failed record of F1's return", err)
	}
	if !ran {
		t.Fatal("the round ran the router but did not say so")
	}
	slices.Sort(answered)
	if !slices.Equal(answered, []string{"F2", "F3"}) {
		t.Fatalf("answered = %v", answered)
	}
	if !slices.Equal(returned, []string{"F1"}) {
		t.Fatalf("returned = %v, want only F1; answered briefs were reclassified as returned", returned)
	}
}

func TestInboxAskCarriesTheRoutedMarker(t *testing.T) {
	since := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	raw, err := json.Marshal(inboxAsk{ID: "F1", Routed: &flow.RoutedAsk{HandoffID: "rh-1", Router: "owners", Since: since}})
	if err != nil || !strings.Contains(string(raw), `"routed":{"handoff_id":"rh-1","router":"owners","since":"2026-01-02T03:04:05Z"}`) {
		t.Fatalf("inbox ask = %s, %v", raw, err)
	}
	if raw, _ := json.Marshal(inboxAsk{ID: "F2"}); strings.Contains(string(raw), "routed") {
		t.Fatalf("an unrouted ask carries a routed marker: %s", raw)
	}
}

func TestRunRouterRejectsADeclineForAHandoffItNeverIssued(t *testing.T) {
	batch := flow.RouteBatch{SchemaVersion: 1, Asks: []flow.RouteBrief{{FlagID: "F1", HandoffID: "rh-1", Question: "q"}}}
	for name, declined := range map[string]string{
		"unknown handoff": `{"flag_id":"F1","handoff_id":"rh-other"}`,
		"unknown ask":     `{"flag_id":"F9","handoff_id":""}`,
	} {
		t.Run(name, func(t *testing.T) {
			script := `cat >/dev/null; printf '{"declined":[` + declined + `]}'`
			if _, err := runRouter(t.Context(), []string{"/bin/sh", "-c", script}, []string{"PATH=/usr/bin:/bin"}, batch, 10*time.Second); !errors.Is(err, errRouteReport) {
				t.Fatalf("err = %v, want the reply to be unusable", err)
			}
		})
	}
}

func TestRunRouterRejectsTrailingDataAfterTheReply(t *testing.T) {
	batch := flow.RouteBatch{SchemaVersion: 1, Asks: []flow.RouteBrief{{FlagID: "F1", HandoffID: "rh-1", Question: "q"}}}
	answer := `{"answers":[{"flag_id":"F1","handoff_id":"rh-1","answer":"a","answered_by":"lee","kind":"person","verification":"v"}]}`
	for name, trailer := range map[string]string{
		"second object": ` {"answers":[]}`,
		"garbage":       ` garbage`,
	} {
		t.Run(name, func(t *testing.T) {
			script := `cat >/dev/null; printf '%s' '` + answer + trailer + `'`
			if _, err := runRouter(t.Context(), []string{"/bin/sh", "-c", script}, []string{"PATH=/usr/bin:/bin"}, batch, 10*time.Second); !errors.Is(err, errRouteReport) {
				t.Fatalf("err = %v, want a reply with trailing data to be unusable", err)
			}
		})
	}
	script := `cat >/dev/null; printf '%s\n' '` + answer + `'`
	if _, err := runRouter(t.Context(), []string{"/bin/sh", "-c", script}, []string{"PATH=/usr/bin:/bin"}, batch, 10*time.Second); err != nil {
		t.Fatalf("err = %v, want a reply followed only by whitespace accepted", err)
	}
}

func TestRouteOnceReplyWithTrailingDataSettlesNothing(t *testing.T) {
	var reasons []string
	a := routeOnceServer(true, false, &reasons)
	script := `cat >/dev/null; printf '%s' '{"answers":[{"flag_id":"F1","handoff_id":"rh-1","answer":"a","answered_by":"lee","kind":"person","verification":"v"}]} {}'`
	ran := false
	err := a.routeOnce(t.Context(), "/v1/workstreams/default/routes/owners", "default", oneAskRoute, []string{"/bin/sh", "-c", script}, []string{"PATH=/usr/bin:/bin"}, &ran)
	if !errors.Is(err, errRouteReport) {
		t.Fatalf("err = %v, want the reply with trailing data unusable", err)
	}
	if !slices.Equal(reasons, []string{flow.RouteReturnUnusable}) {
		t.Fatalf("returns = %v, want the ask returned as unusable rather than settled", reasons)
	}
}

// routeOnceServer serves one routed ask, F1 at rh-1, settling answers as settled, failing every /answer post when
// answerFails is set and every /return when returnFails is set. It records each return's reason, and each release's
// as "release:<reason>".
func routeOnceServer(settled, returnFails bool, reasons *[]string) *app {
	return routeOnceServerWith(settled, false, returnFails, reasons)
}

func routeOnceServerWith(settled, answerFails, returnFails bool, reasons *[]string) *app {
	var mu sync.Mutex
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var body []byte
		if r.Body != nil {
			body, _ = io.ReadAll(r.Body)
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/batch"):
			_ = json.NewEncoder(w).Encode(api.RouteBatchResponse{
				Batch:    flow.RouteBatch{SchemaVersion: 1, Workstream: "default", Router: "owners", Asks: []flow.RouteBrief{{FlagID: "F1", HandoffID: "rh-1"}}},
				Handoffs: []flow.RouteHandoffRef{{FlagID: "F1", HandoffID: "rh-1"}},
			})
		case strings.HasSuffix(r.URL.Path, "/handoff"):
			_, _ = w.Write([]byte(`{"routed":["F1"]}`))
		case strings.HasSuffix(r.URL.Path, "/answer") && answerFails:
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(flow.Error{Code: "internal", Message: "store unavailable"})
		case strings.HasSuffix(r.URL.Path, "/answer"):
			_ = json.NewEncoder(w).Encode(flow.RouteOutcome{Settled: settled, Refusal: map[bool]string{false: flow.RouteRefusedStale}[settled]})
		case strings.HasSuffix(r.URL.Path, "/release"):
			var req api.RouteReleaseRequest
			_ = json.Unmarshal(body, &req)
			mu.Lock()
			*reasons = append(*reasons, "release:"+req.Reason)
			mu.Unlock()
			_, _ = w.Write([]byte(`{}`))
		case strings.HasSuffix(r.URL.Path, "/return"):
			var req api.RouteReturnRequest
			_ = json.Unmarshal(body, &req)
			mu.Lock()
			*reasons = append(*reasons, req.Reason)
			mu.Unlock()
			if returnFails {
				http.Error(w, `{"error":"down"}`, http.StatusInternalServerError)
				return
			}
			_, _ = w.Write([]byte(`{}`))
		default:
			http.NotFound(w, r)
		}
	})
	return &app{client: &api.Client{BaseURL: "http://metronome.local", Actor: "operator", HTTP: api.LocalHTTP(handler)}, out: io.Discard, errOut: io.Discard}
}

var oneAskRoute = flow.StoredRoute{RouteSpec: flow.RouteSpec{SourceSpec: flow.SourceSpec{Name: "owners"}, Batch: 1, Concurrency: 1, Timeout: "10s", MaxFailures: 3}}

func TestRouteOnceCountsAFailedReturnAfterARefusedAnswer(t *testing.T) {
	var reasons []string
	a := routeOnceServer(false, true, &reasons)
	script := `cat >/dev/null; printf '{"answers":[{"flag_id":"F1","handoff_id":"rh-1","answer":"a","answered_by":"lee","kind":"person","verification":"v"}]}'`
	ran := false
	err := a.routeOnce(t.Context(), "/v1/workstreams/default/routes/owners", "default", oneAskRoute, []string{"/bin/sh", "-c", script}, []string{"PATH=/usr/bin:/bin"}, &ran)
	if !errors.Is(err, errRouteRecord) {
		t.Fatalf("err = %v, want the failed return of the refused answer counted", err)
	}
	if !slices.Equal(reasons, []string{flow.RouteReturnRefused}) {
		t.Fatalf("returns = %v, want one refused return", reasons)
	}
}

func TestRouteOnceDeclineForAnUnissuedHandoffIsAFailedRound(t *testing.T) {
	var reasons []string
	a := routeOnceServer(true, false, &reasons)
	script := `cat >/dev/null; printf '{"declined":[{"flag_id":"F1","handoff_id":"rh-other"}]}'`
	round := routeRoundWith(1, func(ctx context.Context, local *app, ran *bool) error {
		return local.routeOnce(ctx, "/v1/workstreams/default/routes/owners", "default", oneAskRoute, []string{"/bin/sh", "-c", script}, []string{"PATH=/usr/bin:/bin"}, ran)
	}, func(ctx context.Context, local *app) error {
		return local.releaseRoute(ctx, "/v1/workstreams/default/routes/owners", flow.RouteReturnStopped)
	})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- round(ctx, a) }()
	select {
	case err := <-done:
		t.Fatalf("a malformed decline did not count as a failed round: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	cancel()
	if err := <-done; !errors.Is(err, errRouteReport) || !strings.Contains(err.Error(), "stopped after 1 failed rounds") {
		t.Fatalf("err = %v, want the loop stopped on an unusable reply", err)
	}
	if !slices.Equal(reasons, []string{flow.RouteReturnUnusable, "release:" + flow.RouteReturnStopped}) {
		t.Fatalf("returns = %v, want the ask returned as unusable and the stopped router's asks released", reasons)
	}
}

func TestRouteOnceReturnsAnAnswerTheHostCouldNotPostWithoutRetiringIt(t *testing.T) {
	var reasons []string
	a := routeOnceServerWith(false, true, false, &reasons)
	script := `cat >/dev/null; printf '{"answers":[{"flag_id":"F1","handoff_id":"rh-1","answer":"a","answered_by":"lee","kind":"person","verification":"v"}]}'`
	ran := false
	err := a.routeOnce(t.Context(), "/v1/workstreams/default/routes/owners", "default", oneAskRoute, []string{"/bin/sh", "-c", script}, []string{"PATH=/usr/bin:/bin"}, &ran)
	if !errors.Is(err, errRouteRecord) {
		t.Fatalf("err = %v, want the failed answer post counted as a record failure", err)
	}
	if !slices.Equal(reasons, []string{flow.RouteReturnInterrupted}) {
		t.Fatalf("returns = %v, want the ask returned as interrupted, not refused", reasons)
	}
}

func TestRouteOnceStillReturnsARefusedAnswerAsRefused(t *testing.T) {
	var reasons []string
	a := routeOnceServer(false, false, &reasons)
	script := `cat >/dev/null; printf '{"answers":[{"flag_id":"F1","handoff_id":"rh-1","answer":"a","answered_by":"lee","kind":"person","verification":"v"}]}'`
	ran := false
	if err := a.routeOnce(t.Context(), "/v1/workstreams/default/routes/owners", "default", oneAskRoute, []string{"/bin/sh", "-c", script}, []string{"PATH=/usr/bin:/bin"}, &ran); err != nil {
		t.Fatalf("err = %v", err)
	}
	if !slices.Equal(reasons, []string{flow.RouteReturnRefused}) {
		t.Fatalf("returns = %v, want the refused answer returned as refused", reasons)
	}
}

// A release that fails when the router stops is tried again on the next scheduled round, without running the
// router, and the stop is recorded only once the release succeeds.
func TestRouteRoundRetriesAFailedReleaseBeforeStopping(t *testing.T) {
	runs, releases := 0, 0
	round := routeRoundWith(1, func(context.Context, *app, *bool) error {
		runs++
		return errRouteBatch
	}, func(context.Context, *app) error {
		releases++
		if releases == 1 {
			return errors.New("down")
		}
		return nil
	})
	err := round(t.Context(), nil)
	if !errors.Is(err, errRouteRelease) || !errors.Is(err, errRouteBatch) || strings.Contains(err.Error(), "resume the router") {
		t.Fatalf("round with a failed release = %v, want the failed release named and no stop recorded", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- round(ctx, nil) }()
	select {
	case err := <-done:
		t.Fatalf("the loop did not stop once the release succeeded: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	cancel()
	if err := <-done; !strings.Contains(err.Error(), "stopped after 1 failed rounds in a row") || runs != 1 || releases != 2 {
		t.Fatalf("err = %v, runs = %d, releases = %d; want one router run and the release retried once", err, runs, releases)
	}
}

// A reply that answers the same ask twice posts the first answer only, so the repeat is no failed record and returns
// nothing.
func TestRouteOnceUsesTheFirstAnswerForARepeatedAsk(t *testing.T) {
	var reasons []string
	a := routeOnceServer(true, false, &reasons)
	script := `cat >/dev/null; printf '{"answers":[{"flag_id":"F1","handoff_id":"rh-1","answer":"a","answered_by":"lee","kind":"person","verification":"v"},{"flag_id":"F1","handoff_id":"rh-1","answer":"b","answered_by":"lee","kind":"person","verification":"v"}],"declined":[{"flag_id":"F1","handoff_id":"rh-1"}]}'`
	ran := false
	err := a.routeOnce(t.Context(), "/v1/workstreams/default/routes/owners", "default", oneAskRoute, []string{"/bin/sh", "-c", script}, []string{"PATH=/usr/bin:/bin"}, &ran)
	if err != nil || len(reasons) != 0 {
		t.Fatalf("err = %v, returns = %v; want the first answer settled and nothing returned", err, reasons)
	}
}

func TestRunRouterKeepsOneEntryPerAsk(t *testing.T) {
	batch := flow.RouteBatch{SchemaVersion: 1, Asks: []flow.RouteBrief{{FlagID: "F1", HandoffID: "rh-1"}, {FlagID: "F2", HandoffID: "rh-2"}}}
	script := `cat >/dev/null; printf '{"answers":[{"flag_id":"F1","handoff_id":"rh-1","answer":"first","answered_by":"lee","kind":"person","verification":"v"},{"flag_id":"F1","handoff_id":"rh-1","answer":"second","answered_by":"lee","kind":"person","verification":"v"}],"declined":[{"flag_id":"F1","handoff_id":"rh-1"},{"flag_id":"F2","handoff_id":"rh-2"},{"flag_id":"F2","handoff_id":"rh-2"}]}'`
	reply, err := runRouter(t.Context(), []string{"/bin/sh", "-c", script}, []string{"PATH=/usr/bin:/bin"}, batch, 10*time.Second)
	if err != nil || len(reply.Answers) != 1 || reply.Answers[0].Answer != "first" || len(reply.Declined) != 1 || reply.Declined[0].FlagID != "F2" {
		t.Fatalf("reply = %+v, %v; want F1's first answer and one decline for F2", reply, err)
	}
}

// A conflict on /answer means the ask moved on mid-round (decided by its owner, or the router paused or redefined):
// the round does not fail, and the ask is handed back as interrupted, which the server ignores for a decided ask.
func TestRouteOnceConflictOnAnswerIsNotAFailedRound(t *testing.T) {
	var reasons []string
	a := routeOnceServerWith(false, false, false, &reasons)
	inner := a.client.HTTP.Transport
	a.client.HTTP = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/answer") {
			rec := httptest.NewRecorder()
			rec.Header().Set("Content-Type", "application/json")
			rec.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(rec).Encode(flow.Error{Code: flow.CodeConflict, Message: "ask F1 was decided (answered) before the routed answer arrived"})
			return rec.Result(), nil
		}
		return inner.RoundTrip(r)
	})}
	script := `cat >/dev/null; printf '{"answers":[{"flag_id":"F1","handoff_id":"rh-1","answer":"a","answered_by":"lee","kind":"person","verification":"v"}]}'`
	ran := false
	if err := a.routeOnce(t.Context(), "/v1/workstreams/default/routes/owners", "default", oneAskRoute, []string{"/bin/sh", "-c", script}, []string{"PATH=/usr/bin:/bin"}, &ran); err != nil {
		t.Fatalf("err = %v, want a conflict on /answer not to fail the round", err)
	}
	if !slices.Equal(reasons, []string{flow.RouteReturnInterrupted}) {
		t.Fatalf("returns = %v, want one interrupted hand-back and no refused or unusable return", reasons)
	}
}

// An ask still routed after the router's timeout was left by a round serve cancelled (a restart or a router edit):
// the host stops an overrunning router within its own round. It goes back as interrupted, so its revision is not
// retired and the router can be handed it again.
func TestRouteOnceReturnsAnExpiredAskWithoutRetiringIt(t *testing.T) {
	var reasons []string
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/batch"):
			_ = json.NewEncoder(w).Encode(api.RouteBatchResponse{
				Batch:   flow.RouteBatch{SchemaVersion: 1, Workstream: "default", Router: "owners", Asks: []flow.RouteBrief{}},
				Expired: []flow.RouteHandoffRef{{FlagID: "F1", HandoffID: "rh-1"}},
			})
		case strings.HasSuffix(r.URL.Path, "/return"):
			var req api.RouteReturnRequest
			_ = json.NewDecoder(r.Body).Decode(&req)
			reasons = append(reasons, req.Reason)
			_, _ = w.Write([]byte(`{}`))
		default:
			http.NotFound(w, r)
		}
	})
	a := &app{client: &api.Client{BaseURL: "http://metronome.local", Actor: "operator", HTTP: api.LocalHTTP(handler)}, out: io.Discard, errOut: io.Discard}
	ran := false
	if err := a.routeOnce(t.Context(), "/v1/workstreams/default/routes/owners", "default", oneAskRoute, []string{"/bin/false"}, nil, &ran); err != nil || ran {
		t.Fatalf("err = %v, ran = %v, want a clean round that ran nothing", err, ran)
	}
	if !slices.Equal(reasons, []string{flow.RouteReturnInterrupted}) {
		t.Fatalf("returns = %v, want the expired ask returned as interrupted, not timeout", reasons)
	}
}
