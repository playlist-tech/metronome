package api_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/oidc"
)

func TestRemoteNudgeRoute(t *testing.T) {
	secret := []byte("example-shared-secret")
	sign := func(body string) string {
		mac := hmac.New(sha256.New, secret)
		mac.Write([]byte(body))
		return "sha256=" + hex.EncodeToString(mac.Sum(nil))
	}
	var setupTask func(t *testing.T, withSecret bool, auth api.AuthOptions, task string) (*api.Service, *flow.Engine, string)
	setup := func(t *testing.T, withSecret bool, auth api.AuthOptions) (*api.Service, *flow.Engine, string) {
		t.Helper()
		return setupTask(t, withSecret, auth, "T-private-1")
	}
	setupTask = func(t *testing.T, withSecret bool, auth api.AuthOptions, task string) (*api.Service, *flow.Engine, string) {
		t.Helper()
		eng, storage := boardEngine(t)
		svc := api.NewService(auth)
		svc.Ready(eng, storage)
		if withSecret {
			svc.RemoteNudge(api.NudgeOptions{Secret: secret, TaskField: "job"})
		}
		tier := 2
		for _, step := range []func() (flow.Result, error){
			func() (flow.Result, error) {
				return eng.SyncBacklog(t.Context(), "pat", "", "default", []flow.BacklogItem{{Ref: "EX-1", Title: "Example", Owner: "pat", PredictedTier: &tier,
					Slices: []flow.SliceSpec{{Title: "Example slice", Repo: "acme/app", Approvers: []string{"rev"}}}}})
			},
			func() (flow.Result, error) { return eng.StartPlan(t.Context(), "pat", "", "default", "I1") },
			func() (flow.Result, error) { return eng.ApprovePlan(t.Context(), "pat", "", "I1", nil) },
		} {
			if _, err := step(); err != nil {
				t.Fatal(err)
			}
		}
		ref := flow.DispatcherRef{Workstream: "default", Name: "build", Origin: "config"}
		hosted := flow.WithDispatcher(t.Context(), ref)
		result, err := eng.Claim(hosted, "pat", "", "runner", "default", "I1.1")
		claim, _ := flow.ClaimFrom(result)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := eng.RecordRemoteTask(hosted, "pat", "", claim.RunID, task, []string{"status"}); err != nil {
			t.Fatal(err)
		}
		return svc, eng, claim.RunID
	}
	post := func(svc *api.Service, body string, headers map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/v1/remote-tasks/nudge", strings.NewReader(body))
		for name, value := range headers {
			req.Header.Set(name, value)
		}
		rec := httptest.NewRecorder()
		svc.ServeHTTP(rec, req)
		return rec
	}
	nudged := func(eng *flow.Engine) bool {
		runs := eng.RecoverableRuns(flow.DispatcherRef{Workstream: "default", Name: "build", Origin: "config"}, "pat", "execute", eng.Now())
		return len(runs) == 1 && runs[0].Nudged
	}
	body := `{"job":"T-private-1","outcome":"merged","branch":"x"}`
	good := map[string]string{"X-Signature-256": sign(body)}

	t.Run("signed nudge records one request and coalesces replays", func(t *testing.T) {
		svc, eng, _ := setup(t, true, api.AuthOptions{Authenticator: oidc.Issuers{}})
		before := eng.LastSeq()
		first := post(svc, body, good)
		start := eng.LastSeq()
		replay := post(svc, body, good)
		if !nudged(eng) || eng.LastSeq() != start || first.Code != http.StatusAccepted || first.Body.String() != replay.Body.String() {
			t.Fatalf("nudged=%v seq %d->%d codes %d %d", nudged(eng), start, eng.LastSeq(), first.Code, replay.Code)
		}
		if eng.LastSeq() != before+1 {
			t.Fatalf("a nudge recorded %d events, want 1", eng.LastSeq()-before)
		}
	})

	t.Run("every other case answers identically and records nothing", func(t *testing.T) {
		svc, _, _ := setup(t, true, api.AuthOptions{Authenticator: oidc.Issuers{}})
		reference := post(svc, `{"job":"T-private-1"}`, map[string]string{"X-Signature-256": sign(`{"job":"T-private-1"}`)})
		other := `{"job":"unknown"}`
		cases := map[string]struct {
			body    string
			headers map[string]string
		}{
			"unknown task":     {other, map[string]string{"X-Signature-256": sign(other)}},
			"no signature":     {body, nil},
			"wrong signature":  {body, map[string]string{"X-Signature-256": sign(other)}},
			"malformed":        {body, map[string]string{"X-Signature-256": "sha256=zz"}},
			"wrong prefix":     {body, map[string]string{"X-Signature-256": strings.TrimPrefix(sign(body), "sha256=")}},
			"person token":     {body, map[string]string{"X-Signature-256": sign(body), "Authorization": "Bearer person"}},
			"run token":        {body, map[string]string{"X-Signature-256": sign(body), "Authorization": "Bearer mrt_R1_secret"}},
			"board marker":     {body, map[string]string{"X-Signature-256": sign(body), "X-Metronome-Board": "1"}},
			"wrong task field": {`{"task":"T-private-1"}`, map[string]string{"X-Signature-256": sign(`{"task":"T-private-1"}`)}},
		}
		fresh, freshEng, _ := setup(t, true, api.AuthOptions{Authenticator: oidc.Issuers{}})
		start := freshEng.LastSeq()
		for name, c := range cases {
			rec := post(fresh, c.body, c.headers)
			if rec.Code != reference.Code || rec.Body.String() != reference.Body.String() || nudged(freshEng) || freshEng.LastSeq() != start {
				t.Errorf("%s: %d %q nudged=%v", name, rec.Code, rec.Body, nudged(freshEng))
			}
			if strings.Contains(rec.Body.String(), "T-private-1") || strings.Contains(rec.Body.String(), "example-shared-secret") {
				t.Errorf("%s leaked", name)
			}
		}
	})

	t.Run("no secret configured refuses everything", func(t *testing.T) {
		svc, eng, _ := setup(t, false, api.AuthOptions{})
		if rec := post(svc, body, good); rec.Code != http.StatusAccepted || nudged(eng) {
			t.Fatalf("code %d nudged=%v", rec.Code, nudged(eng))
		}
	})

	t.Run("closed run is not nudged", func(t *testing.T) {
		svc, eng, runID := setup(t, true, api.AuthOptions{})
		ref := flow.DispatcherRef{Workstream: "default", Name: "build", Origin: "config"}
		if _, err := eng.ReleaseRun(flow.WithDispatcher(t.Context(), ref), "pat", "", runID); err != nil {
			t.Fatal(err)
		}
		start := eng.LastSeq()
		if rec := post(svc, body, good); rec.Code != http.StatusAccepted || eng.LastSeq() != start {
			t.Fatalf("code %d seq %d->%d", rec.Code, start, eng.LastSeq())
		}
	})

	t.Run("numeric task id matches the run recorded with its string form", func(t *testing.T) {
		svc, eng, _ := setupTask(t, true, api.AuthOptions{}, "12345")
		start := eng.LastSeq()
		for _, other := range []string{`{"job":true}`, `{"job":null}`, `{"job":{"id":12345}}`, `{"job":[12345]}`, `{"job":"1234"}`, `{"job":12345.0}`} {
			rec := post(svc, other, map[string]string{"X-Signature-256": sign(other)})
			if rec.Code != http.StatusAccepted || rec.Body.String() != "{\"status\":\"accepted\"}\n" || nudged(eng) || eng.LastSeq() != start {
				t.Fatalf("%s: code %d body %q nudged=%v", other, rec.Code, rec.Body, nudged(eng))
			}
		}
		numeric := `{"job":12345}`
		rec := post(svc, numeric, map[string]string{"X-Signature-256": sign(numeric)})
		if rec.Code != http.StatusAccepted || rec.Body.String() != "{\"status\":\"accepted\"}\n" || strings.Contains(rec.Body.String(), "12345") {
			t.Fatalf("code %d body %q", rec.Code, rec.Body)
		}
		if !nudged(eng) || eng.LastSeq() != start+1 {
			t.Fatalf("numeric task id did not nudge: nudged=%v seq %d->%d", nudged(eng), start, eng.LastSeq())
		}
	})
}
