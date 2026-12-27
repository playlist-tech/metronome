package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

const alertsFindings = "/v1/workstreams/team/sources/alerts/findings"

type pushNotifyPolicy struct{ managementTestPolicy }

func (pushNotifyPolicy) ValidateNotifier(_, _ string) error { return nil }

func newFindingsPushFixture(t *testing.T, watch flow.WatchSpec) *machineFixture {
	t.Helper()
	f := newMachineFixtureWith(t, func(cfg *flow.Config) {
		cfg.Loops = pushNotifyPolicy{}
		cfg.Machines[machineRunner] = flow.MachineScope{
			Workstreams: []string{"team"},
			Grants:      map[string][]string{flow.GrantPushFindings: {"alerts", "snapshot", "missing"}},
		}
		cfg.Machines["scanner"] = flow.MachineScope{Workstreams: []string{"team"}, Grants: map[string][]string{flow.GrantPushFindings: {"scan"}}}
		cfg.Machines["elsewhere"] = flow.MachineScope{Workstreams: []string{"other"}, Grants: map[string][]string{flow.GrantPushFindings: {"alerts"}}}
	})
	must := boardRequireResult(t)
	must(f.eng.AddSource(t.Context(), "owner", "", "team", flow.SourceSpec{Name: "alerts", Command: "watch", Watch: &watch}))
	must(f.eng.AddSource(t.Context(), "owner", "", "team", flow.SourceSpec{Name: "scan", Command: "watch", Watch: &watch}))
	must(f.eng.AddSource(t.Context(), "owner", "", "team", flow.SourceSpec{Name: "snapshot", Command: "watch"}))
	must(f.eng.AddSource(t.Context(), "owner", "", "other", flow.SourceSpec{Name: "alerts", Command: "watch", Watch: &watch}))
	return f
}

func (f *machineFixture) machineTokenFor(runner string) string {
	f.t.Helper()
	if runner == machineRunner {
		return f.machineToken(nil)
	}
	return f.machineToken(map[string]any{"sub": "repo:acme/" + runner + ":ref:refs/heads/main"})
}

func pushBody(findings ...string) string {
	return `{"findings":[` + strings.Join(findings, ",") + `]}`
}

func pushFinding(fingerprint, summary string) string {
	return fmt.Sprintf(`{"summary":%q,"attributes":{"fingerprint":%q}}`, summary, fingerprint)
}

func (f *machineFixture) push(path, body, token string, want int) flow.Result {
	f.t.Helper()
	var res flow.Result
	_ = json.Unmarshal(f.do("POST", path, body, token, want).Body.Bytes(), &res)
	return res
}

func eventTypes(res flow.Result) []string {
	var got []string
	for _, ev := range res.Events {
		got = append(got, ev.Type)
	}
	return got
}

func TestFindingsPushAuthScoping(t *testing.T) {
	f := newFindingsPushFixture(t, flow.WatchSpec{Component: "checkout", DedupeKey: "fingerprint", Owner: "owner"})
	body := pushBody(pushFinding("E1", "Checkout fails"))

	f.push(alertsFindings, body, "", http.StatusUnauthorized)
	f.push(alertsFindings, body, "not-a-token", http.StatusUnauthorized)
	f.push(alertsFindings, body, f.personToken("owner"), http.StatusForbidden)
	f.push(alertsFindings, body, f.personToken("operator"), http.StatusForbidden)

	res := f.claimPlan(f.personToken("owner"), "team", http.StatusOK)
	if res.RunToken == "" {
		t.Fatal("owner claim returned no run token")
	}
	f.push(alertsFindings, body, res.RunToken, http.StatusForbidden)

	f.push("/v1/workstreams/other/sources/alerts/findings", body, f.machineToken(nil), http.StatusForbidden)
	f.push("/v1/workstreams/team/sources/scan/findings", body, f.machineToken(nil), http.StatusForbidden)
	f.push(alertsFindings, body, f.machineTokenFor("scanner"), http.StatusForbidden)
	f.push(alertsFindings, body, f.machineTokenFor("elsewhere"), http.StatusForbidden)

	accepted := f.push(alertsFindings, body, f.machineToken(nil), http.StatusOK)
	if got := eventTypes(accepted); strings.Join(got, ",") != flow.EvItemAdded+","+flow.EvFindingRecorded {
		t.Fatalf("events = %v", got)
	}
	for _, ev := range accepted.Events {
		if ev.Actor != machineRunner || ev.Auth == nil || ev.Auth.Machine != machineRunner {
			t.Fatalf("pushed finding was not attributed to the machine identity: %+v %+v", ev, ev.Auth)
		}
	}
	if _, err := f.eng.RevokeMachine(t.Context(), "operator", "", machineRunner); err != nil {
		t.Fatal(err)
	}
	f.push(alertsFindings, body, f.machineToken(nil), http.StatusUnauthorized)
}

func TestFindingsPushIsTheOnlyMachineWriteAdded(t *testing.T) {
	f := newFindingsPushFixture(t, flow.WatchSpec{Component: "checkout", DedupeKey: "fingerprint", Owner: "owner"})
	token := f.machineToken(nil)
	body := pushBody(pushFinding("E1", "Checkout fails"))
	for _, path := range []string{
		"/v1/workstreams/team/sources/alerts",
		"/v1/workstreams/team/sources/alerts/findings/extra",
		"/v1/workstreams/team/sources/alerts/run",
		"/v1/workstreams/team/sources//findings",
		"/v1/workstreams/team/sources/al%65rts/findings",
		"/v1/workstreams/team/dispatchers/alerts/findings",
		"/v1/backlog/intake",
	} {
		t.Run(path, func(t *testing.T) {
			rec := f.do("POST", path, body, token, http.StatusForbidden)
			if !strings.Contains(rec.Body.String(), "a machine identity can only") {
				t.Fatalf("refused outside the machine route gate: %s", rec.Body)
			}
		})
	}
}

func TestFindingsPushRejections(t *testing.T) {
	f := newFindingsPushFixture(t, flow.WatchSpec{Component: "checkout", DedupeKey: "fingerprint", Owner: "owner"})
	token := f.machineToken(nil)
	runToken := flow.RunTokenPrefix + "R1_" + strings.Repeat("a", 43)
	finding := pushFinding("E1", "Checkout fails")
	for _, tc := range []struct {
		name, path, body string
		want             int
	}{
		{"unknown source", "/v1/workstreams/team/sources/missing/findings", pushBody(finding), http.StatusNotFound},
		{"non-watcher source", "/v1/workstreams/team/sources/snapshot/findings", pushBody(finding), http.StatusNotFound},
		{"items", alertsFindings, `{"findings":[` + finding + `],"items":[]}`, http.StatusBadRequest},
		{"null items", alertsFindings, `{"findings":[` + finding + `],"items":null}`, http.StatusBadRequest},
		{"ignored", alertsFindings, `{"findings":[` + finding + `],"ignored":["ACME-2"]}`, http.StatusBadRequest},
		{"no findings", alertsFindings, `{}`, http.StatusBadRequest},
		{"workstream in body", alertsFindings, `{"workstream":"other","findings":[` + finding + `]}`, http.StatusBadRequest},
		{"source in body", alertsFindings, `{"source":"scan","findings":[` + finding + `]}`, http.StatusBadRequest},
		{"missing dedupe key", alertsFindings, pushBody(`{"summary":"Checkout fails"}`), http.StatusBadRequest},
		{"run token in summary", alertsFindings, pushBody(pushFinding("E1", "token "+runToken)), http.StatusBadRequest},
		{"run token in component", alertsFindings, pushBody(`{"summary":"x","component":"` + runToken + `","attributes":{"fingerprint":"E1"}}`), http.StatusBadRequest},
		{"run token in details", alertsFindings, pushBody(`{"summary":"x","details":"see ` + runToken + `","attributes":{"fingerprint":"E1"}}`), http.StatusBadRequest},
		{"run token in attributes", alertsFindings, pushBody(`{"summary":"x","attributes":{"fingerprint":"E1","token":"` + runToken + `"}}`), http.StatusBadRequest},
		{"run token in evidence", alertsFindings, pushBody(`{"summary":"x","evidence":["https://ci.example.com/?t=` + runToken + `"],"attributes":{"fingerprint":"E1"}}`), http.StatusBadRequest},
		{"credentials in evidence", alertsFindings, pushBody(`{"summary":"x","evidence":["https://user:secret@ci.example.com/run/1"],"attributes":{"fingerprint":"E1"}}`), http.StatusBadRequest},
		{"one bad finding refuses the batch", alertsFindings, pushBody(finding, pushFinding("E2", "token "+runToken)), http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := f.do("POST", tc.path, tc.body, token, tc.want)
			if !strings.Contains(tc.name, "evidence") && strings.Contains(rec.Body.String(), runToken) {
				t.Fatalf("refusal echoed secret material: %s", rec.Body)
			}
		})
	}
	events, err := f.storage.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(events)
	if strings.Contains(string(data), runToken) || strings.Contains(string(data), "secret@") {
		t.Fatal("secret material reached the event log")
	}
	f.eng.View(func(s *flow.State) {
		for _, it := range s.Items {
			if it.Watch != nil {
				t.Fatalf("a rejected push opened item %s", it.ID)
			}
		}
	})
}

func TestFindingsPushClustersAndDedupes(t *testing.T) {
	f := newFindingsPushFixture(t, flow.WatchSpec{Component: "checkout", DedupeKey: "fingerprint", Window: "1h", Owner: "owner"})
	token := f.machineToken(nil)
	first := f.push(alertsFindings, pushBody(pushFinding("E1", "Checkout fails"), pushFinding("E1", "Checkout fails again"), pushFinding("E2", "Cart fails")), token, http.StatusOK)
	want := []string{flow.EvItemAdded, flow.EvFindingRecorded, flow.EvFindingRecorded, flow.EvItemAdded, flow.EvFindingRecorded}
	if got := eventTypes(first); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("events = %v, want %v", got, want)
	}
	second := f.push(alertsFindings, pushBody(`{"summary":"Checkout down","tier":3,"attributes":{"fingerprint":"E1"}}`), token, http.StatusOK)
	if got := eventTypes(second); strings.Join(got, ",") != flow.EvFindingRecorded {
		t.Fatalf("a finding inside the window opened a new item: %v", got)
	}
	f.eng.View(func(s *flow.State) {
		clusters := map[string]*flow.Item{}
		for _, it := range s.Items {
			if it.Watch != nil {
				clusters[it.Watch.Key] = it
			}
		}
		if len(clusters) != 2 || len(clusters["E1"].Watch.Findings) != 3 || len(clusters["E2"].Watch.Findings) != 1 {
			t.Fatalf("findings were not clustered by dedupe key: %+v", clusters)
		}
		if clusters["E1"].Watch.Source != "alerts" || clusters["E1"].Workstream != "team" || clusters["E1"].Owner != "owner" {
			t.Fatalf("cluster not opened in the path's workstream and source: %+v", clusters["E1"])
		}
		if clusters["E1"].PredictedTier != 3 {
			t.Fatalf("a later tier 3 finding did not escalate the cluster: tier %d", clusters["E1"].PredictedTier)
		}
	})
}

func TestFindingsPushCapsTheBatch(t *testing.T) {
	f := newFindingsPushFixture(t, flow.WatchSpec{Component: "checkout", DedupeKey: "fingerprint", Owner: "owner"})
	token := f.machineToken(nil)
	findings := make([]string, 101)
	for i := range findings {
		findings[i] = pushFinding("E1", fmt.Sprintf("Failure %d", i))
	}
	rec := f.do("POST", alertsFindings, pushBody(findings...), token, http.StatusBadRequest)
	if !strings.Contains(rec.Body.String(), "at most 100 findings") {
		t.Fatalf("got %s", rec.Body)
	}
	if got := eventTypes(f.push(alertsFindings, pushBody(findings[:100]...), token, http.StatusOK)); len(got) != 101 {
		t.Fatalf("100 findings recorded %d events", len(got))
	}
}

func TestFindingsPushRespectsTheReadyLimit(t *testing.T) {
	f := newFindingsPushFixture(t, flow.WatchSpec{Component: "checkout", DedupeKey: "fingerprint", Owner: "owner"})
	ready := 3
	if _, err := f.eng.SetWorkstreamLimits(t.Context(), "owner", "", "team", flow.PartialLimits{Ready: &ready}); err != nil {
		t.Fatal(err)
	}
	res := f.push(alertsFindings, pushBody(pushFinding("E1", "one"), pushFinding("E2", "two"), pushFinding("E1", "one again")), f.machineToken(nil), http.StatusOK)
	want := []string{flow.EvItemAdded, flow.EvFindingRecorded, flow.EvFindingsDropped, flow.EvFindingRecorded}
	if got := eventTypes(res); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("events = %v, want %v", got, want)
	}
	if !strings.Contains(strings.Join(res.Notes, "\n"), "while Ready is full") {
		t.Fatalf("notes = %v", res.Notes)
	}
	f.eng.View(func(s *flow.State) {
		if s.StageUsage("team").Ready != 3 || s.Workstreams["team"].Sources["alerts"].Dropped != 1 {
			t.Fatalf("ready = %d, drops = %d", s.StageUsage("team").Ready, s.Workstreams["team"].Sources["alerts"].Dropped)
		}
	})
}

func TestFindingsPushPausesAtTheRateLimit(t *testing.T) {
	f := newFindingsPushFixture(t, flow.WatchSpec{Component: "checkout", DedupeKey: "fingerprint", Window: "1h", RateLimit: 2, Owner: "owner"})
	token := f.machineToken(nil)
	res := f.push(alertsFindings, pushBody(pushFinding("E1", "one"), pushFinding("E1", "two"), pushFinding("E1", "three")), token, http.StatusOK)
	want := []string{flow.EvItemAdded, flow.EvFindingRecorded, flow.EvFindingRecorded, flow.EvFindingsDropped}
	if got := eventTypes(res); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("events = %v, want %v", got, want)
	}
	if got := eventTypes(f.push(alertsFindings, pushBody(pushFinding("E2", "four")), token, http.StatusOK)); strings.Join(got, ",") != flow.EvFindingsDropped {
		t.Fatalf("a push past the rate limit was recorded: %v", got)
	}
}

func TestFindingsPushRefusesUnsignedCallers(t *testing.T) {
	eng, err := flow.NewEngine(t.Context(), operatedConfig(), store.NewMemory(), nil)
	if err != nil {
		t.Fatal(err)
	}
	handler := api.Handler(eng)
	seq := eng.LastSeq()
	req := httptest.NewRequest(http.MethodPost, "/v1/workstreams/default/sources/alerts/findings", strings.NewReader(pushBody(pushFinding("E1", "x"))))
	req.Header.Set(api.HeaderActor, "pat")
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, req)
	if res.Code != http.StatusForbidden || eng.LastSeq() != seq {
		t.Fatalf("a caller without a machine identity pushed findings: %d %s", res.Code, res.Body)
	}
}

func TestFindingsPushReplaysARetriedRequest(t *testing.T) {
	f := newFindingsPushFixture(t, flow.WatchSpec{Component: "checkout", DedupeKey: "fingerprint", Owner: "owner"})
	token := f.machineToken(nil)
	send := func() flow.Result {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, alertsFindings, strings.NewReader(pushBody(pushFinding("E1", "Checkout fails"))))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set(api.HeaderRequestID, "push-1")
		rec := httptest.NewRecorder()
		f.svc.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("got %d: %s", rec.Code, rec.Body)
		}
		var res flow.Result
		_ = json.Unmarshal(rec.Body.Bytes(), &res)
		return res
	}
	first := send()
	seq := f.eng.LastSeq()
	retry := send()
	if !retry.Duplicate || f.eng.LastSeq() != seq || len(retry.Events) != len(first.Events) {
		t.Fatalf("retry was not replayed: duplicate=%v events=%d", retry.Duplicate, len(retry.Events))
	}
}

func TestFindingsPushHandsWatcherNoticesToTheNotifier(t *testing.T) {
	f := newFindingsPushFixture(t, flow.WatchSpec{Component: "checkout", DedupeKey: "fingerprint", Owner: "owner", Notify: []flow.NotifyTarget{{Notifier: "chat", Destination: "alerts-channel"}}})
	var notified []flow.Result
	f.svc.WatchNotifier(func(ctx context.Context, res flow.Result) {
		if ctx.Err() != nil {
			t.Error("notifier got a cancelled context")
		}
		notified = append(notified, res)
	})
	token := f.machineToken(nil)
	send := func(want int) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, alertsFindings, strings.NewReader(pushBody(pushFinding("E1", "Checkout fails"))))
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set(api.HeaderRequestID, "push-1")
		rec := httptest.NewRecorder()
		f.svc.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("got %d: %s", rec.Code, rec.Body)
		}
	}
	send(http.StatusOK)
	if len(notified) != 1 || !slices.ContainsFunc(notified[0].Events, func(ev flow.Event) bool { return ev.Type == flow.EvWatchNotified }) {
		t.Fatalf("the push's watcher notice did not reach the notifier: %+v", notified)
	}
	send(http.StatusOK)
	if len(notified) != 1 {
		t.Fatal("a replayed push notified again")
	}
	f.push("/v1/workstreams/team/sources/snapshot/findings", pushBody(pushFinding("E2", "x")), token, http.StatusNotFound)
	if len(notified) != 1 {
		t.Fatal("a refused push notified")
	}
}
