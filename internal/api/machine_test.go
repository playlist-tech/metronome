package api_test

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/oidc"
	"github.com/jystringfellow/metronome/internal/oidc/oidctest"
	"github.com/jystringfellow/metronome/internal/store"
)

type machineFixture struct {
	t        *testing.T
	people   *oidctest.Issuer
	platform *oidctest.Issuer
	eng      *flow.Engine
	storage  *store.Memory
	svc      *api.Service
}

const machineRunner = "build-farm"

func newMachineFixture(t *testing.T) *machineFixture {
	t.Helper()
	return newMachineFixtureWith(t, nil)
}

func newMachineFixtureWith(t *testing.T, configure func(*flow.Config)) *machineFixture {
	t.Helper()
	f := &machineFixture{t: t, people: oidctest.New(t), platform: oidctest.New(t), storage: store.NewMemory()}
	cfg := flow.DefaultConfig()
	cfg.SignIn = true
	cfg.Operators = []string{"operator"}
	cfg.Machines = map[string]flow.MachineScope{machineRunner: {
		Workstreams: []string{"team"},
		Stages:      []string{flow.StagePlan},
		Grants:      map[string][]string{flow.GrantPushFindings: {"alerts"}, flow.GrantNudgeRuns: nil},
	}}
	if configure != nil {
		configure(&cfg)
	}
	eng, err := flow.NewEngine(t.Context(), cfg, f.storage, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.eng = eng
	must := boardRequireResult(t)
	must(eng.CreateWorkstream(t.Context(), "owner", "", "team", flow.PartialLimits{}))
	must(eng.CreateWorkstream(t.Context(), "owner", "", "other", flow.PartialLimits{}))
	must(eng.SyncBacklog(t.Context(), "owner", "", "other", []flow.BacklogItem{{Ref: "ACME-1", Title: "Other work", Owner: "owner"}}))
	must(eng.SyncBacklog(t.Context(), "owner", "", "team", []flow.BacklogItem{{Ref: "ACME-2", Title: "Team work", Owner: "owner"}, {Ref: "ACME-3", Title: "More team work", Owner: "owner"}}))
	subject, err := oidc.ParseSubjectPattern("repo:acme/app:*")
	if err != nil {
		t.Fatal(err)
	}
	trust := oidc.Trust{
		People: oidc.Issuers{f.people.URL: {Keys: &oidc.KeySet{Issuer: f.people.URL}, Audience: "metronome", Mapping: oidc.Mapping{Claim: "preferred_username"}}},
		Machines: []oidc.Machine{{
			Verifier: oidc.Verifier{Keys: &oidc.KeySet{Issuer: f.platform.URL}, Audience: "metronome-machines"},
			Subject:  subject,
			Runner:   machineRunner,
		}},
	}
	for name := range cfg.Machines {
		if name == machineRunner {
			continue
		}
		other, err := oidc.ParseSubjectPattern("repo:acme/" + name + ":*")
		if err != nil {
			t.Fatal(err)
		}
		trust.Machines = append(trust.Machines, oidc.Machine{Verifier: oidc.Verifier{Keys: &oidc.KeySet{Issuer: f.platform.URL}, Audience: "metronome-machines"}, Subject: other, Runner: name})
	}
	f.svc = api.NewService(api.AuthOptions{Authenticator: trust})
	f.svc.Ready(eng, f.storage)
	return f
}

func (f *machineFixture) machineToken(claims map[string]any) string {
	f.t.Helper()
	base := map[string]any{"iss": f.platform.URL, "aud": "metronome-machines", "exp": time.Now().Add(time.Hour).Unix(), "sub": "repo:acme/app:ref:refs/heads/main"}
	for k, v := range claims {
		if v == nil {
			delete(base, k)
		} else {
			base[k] = v
		}
	}
	return oidctest.Sign(f.t, "RS256", "first", base)
}

func (f *machineFixture) personToken(actor string) string {
	f.t.Helper()
	return oidctest.Sign(f.t, "RS256", "first", map[string]any{"iss": f.people.URL, "aud": "metronome", "exp": time.Now().Add(time.Hour).Unix(), "sub": actor + "-id", "preferred_username": actor})
}

func (f *machineFixture) do(method, path, body, token string, want int) *httptest.ResponseRecorder {
	f.t.Helper()
	before := f.eng.LastSeq()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	f.svc.ServeHTTP(rec, req)
	if rec.Code != want {
		f.t.Fatalf("%s %s: got %d, want %d: %s", method, path, rec.Code, want, rec.Body)
	}
	if want >= 400 {
		if f.eng.LastSeq() != before {
			f.t.Fatalf("%s %s: refusal appended events", method, path)
		}
		parts := strings.Split(token, ".")
		if token != "" && (strings.Contains(rec.Body.String(), token) || len(parts) == 3 && strings.Contains(rec.Body.String(), parts[2])) {
			f.t.Fatalf("%s %s: refusal echoed the credential", method, path)
		}
	}
	return rec
}

func (f *machineFixture) claimPlan(token, workstream string, want int) flow.Result {
	f.t.Helper()
	body, _ := json.Marshal(api.PlanClaimRequest{RunnerID: "remote", Workstream: workstream})
	rec := f.do("POST", "/v1/plan/claims", string(body), token, want)
	var res flow.Result
	_ = json.Unmarshal(rec.Body.Bytes(), &res)
	return res
}

func (f *machineFixture) claimPlanAs(token, workstream, requestID string, want int) flow.Result {
	f.t.Helper()
	body, _ := json.Marshal(api.PlanClaimRequest{RunnerID: "remote", Workstream: workstream})
	req := httptest.NewRequest("POST", "/v1/plan/claims", strings.NewReader(string(body)))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set(api.HeaderRequestID, requestID)
	rec := httptest.NewRecorder()
	f.svc.ServeHTTP(rec, req)
	if rec.Code != want {
		f.t.Fatalf("claim %s: got %d, want %d: %s", requestID, rec.Code, want, rec.Body)
	}
	var res flow.Result
	_ = json.Unmarshal(rec.Body.Bytes(), &res)
	return res
}

func TestMachineTokenVerification(t *testing.T) {
	f := newMachineFixture(t)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	forged := func() string {
		parts := strings.Split(f.machineToken(nil), ".")
		hash := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
		sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, hash[:])
		if err != nil {
			t.Fatal(err)
		}
		return parts[0] + "." + parts[1] + "." + base64.RawURLEncoding.EncodeToString(sig)
	}()
	for _, tc := range []struct {
		name, token, message string
	}{
		{"other key", forged, "bad signature"},
		{"wrong audience", f.machineToken(map[string]any{"aud": "metronome"}), "wrong audience"},
		{"expired", f.machineToken(map[string]any{"exp": time.Now().Add(-2 * time.Minute).Unix()}), "expired"},
		{"untrusted subject", f.machineToken(map[string]any{"sub": "repo:acme/other:ref:refs/heads/main"}), "untrusted subject"},
		{"missing subject", f.machineToken(map[string]any{"sub": nil}), "untrusted subject"},
		{"untrusted issuer", f.machineToken(map[string]any{"iss": "https://issuer.example.com"}), "wrong issuer"},
		{"people issuer", oidctest.Sign(t, "RS256", "first", map[string]any{"iss": f.people.URL, "aud": "metronome-machines", "exp": time.Now().Add(time.Hour).Unix(), "sub": "repo:acme/app:ref:refs/heads/main"}), "wrong audience"},
		{"malformed", "not-a-token", "malformed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := f.do("POST", "/v1/plan/claims", `{"runner_id":"remote","workstream":"team"}`, tc.token, http.StatusUnauthorized)
			if !strings.Contains(rec.Body.String(), tc.message) {
				t.Fatalf("got %s, want %q", rec.Body, tc.message)
			}
			f.do("GET", "/v1/whoami", "", tc.token, http.StatusUnauthorized)
		})
	}
	t.Run("missing", func(t *testing.T) {
		f.do("POST", "/v1/plan/claims", `{"runner_id":"remote","workstream":"team"}`, "", http.StatusUnauthorized)
	})
	t.Run("people are unchanged", func(t *testing.T) {
		var who api.Identity
		_ = json.Unmarshal(f.do("GET", "/v1/whoami", "", f.personToken("owner"), http.StatusOK).Body.Bytes(), &who)
		if who.Actor != "owner" || who.Issuer != f.people.URL || who.Subject != "owner-id" || who.Machine != "" {
			t.Fatalf("person identity changed: %+v", who)
		}
	})
}

func TestMachineIdentityClaimsInScope(t *testing.T) {
	f := newMachineFixture(t)
	token := f.machineToken(nil)
	var who api.Identity
	_ = json.Unmarshal(f.do("GET", "/v1/whoami", "", token, http.StatusOK).Body.Bytes(), &who)
	if who.Actor != machineRunner || who.Machine != machineRunner || who.Issuer != f.platform.URL || who.Subject != "repo:acme/app:ref:refs/heads/main" || who.Operator {
		t.Fatalf("machine identity was not mapped to its runner: %+v", who)
	}
	f.do("GET", "/v1/board", "", token, http.StatusOK)

	f.claimPlan(token, "other", http.StatusForbidden)
	f.do("POST", "/v1/claims", `{"runner_id":"remote","workstream":"team"}`, token, http.StatusForbidden)
	f.do("POST", "/v1/refine/claims", `{"runner_id":"remote","workstream":"team"}`, token, http.StatusForbidden)
	f.do("POST", "/v1/release/claims", `{"runner_id":"remote","workstream":"team"}`, token, http.StatusForbidden)
	f.do("POST", "/v1/runners/check-ins", `{"runner_id":"remote","workstream":"team","stage":"execute"}`, token, http.StatusForbidden)
	f.do("POST", "/v1/runners/check-ins", `{"runner_id":"remote","workstream":"other","stage":"plan"}`, token, http.StatusForbidden)
	f.do("POST", "/v1/plan/claims", `{"runner_id":"remote","item_id":"I1"}`, token, http.StatusForbidden)
	f.do("POST", "/v1/runners/check-ins", `{"runner_id":"remote","workstream":"team","stage":"plan"}`, token, http.StatusOK)
	f.do("POST", "/v1/runners/check-ins", `{"runner_id":"remote","stage":"plan"}`, token, http.StatusForbidden)

	res := f.claimPlanAs(token, "", "machine-claim", http.StatusOK)
	claim, ok := flow.PlanClaimFrom(res)
	if !ok || claim.ItemID != "I2" {
		t.Fatalf("wildcard machine claim took work outside its scope: %+v", res)
	}
	if !strings.HasPrefix(res.RunToken, flow.RunTokenPrefix+claim.RunID+"_") {
		t.Fatalf("machine claim did not return a run token: %q", res.RunToken)
	}
	events, err := f.storage.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	claimed := false
	for _, ev := range events {
		if ev.Type != flow.EvPlanClaimed {
			continue
		}
		claimed = true
		if ev.Actor != machineRunner || ev.Auth == nil || ev.Auth.Issuer != f.platform.URL || ev.Auth.Subject != "repo:acme/app:ref:refs/heads/main" || ev.Auth.Machine != machineRunner {
			t.Fatalf("claim was not attributed to the machine identity: %+v %+v", ev, ev.Auth)
		}
	}
	data, _ := json.Marshal(events)
	if !claimed || strings.Contains(string(data), res.RunToken) || strings.Contains(string(data), token) {
		t.Fatal("event log missing the claim or holding a credential")
	}

	retried := f.claimPlanAs(token, "team", "machine-claim", http.StatusOK)
	retry, _ := flow.PlanClaimFrom(retried)
	if retry.RunID != claim.RunID || !strings.HasPrefix(retried.RunToken, flow.RunTokenPrefix+claim.RunID+"_") || retried.RunToken == res.RunToken {
		t.Fatalf("retrying the claim did not replace its run token: %+v", retried)
	}
	f.do("POST", "/v1/runs/"+claim.RunID+"/heartbeat", `{}`, res.RunToken, http.StatusUnauthorized)
	res = retried
	f.do("POST", "/v1/runs/"+claim.RunID+"/heartbeat", `{}`, res.RunToken, http.StatusOK)
	f.do("POST", "/v1/runs/"+claim.RunID+"/heartbeat", `{}`, token, http.StatusOK)
	f.do("GET", "/v1/runs/"+claim.RunID+"/brief", "", res.RunToken, http.StatusOK)
	f.do("POST", "/v1/plan/claims", `{"runner_id":"remote","workstream":"team"}`, res.RunToken, http.StatusForbidden)
	f.do("POST", "/v1/items/I2/plan/approve", `{}`, res.RunToken, http.StatusForbidden)

	owned := f.claimPlan(f.personToken("owner"), "team", http.StatusOK)
	other, _ := flow.PlanClaimFrom(owned)
	f.do("POST", "/v1/runs/"+other.RunID+"/heartbeat", `{}`, token, http.StatusForbidden)
}

func TestMachineIdentityRefusedPeopleOnlyActions(t *testing.T) {
	f := newMachineFixture(t)
	must := boardRequireResult(t)
	must(f.eng.RaiseFlag(t.Context(), "owner", "", flow.Subject{Kind: flow.SubjectItem, ID: "I2"}, flow.AskAnswer, "Ship it?", machineRunner))
	token := f.machineToken(nil)
	for _, path := range []string{
		"/v1/flags/F1/resolve",
		"/v1/items/I2/plan/approve",
		"/v1/items/I2/plan/send-back",
		"/v1/items/I2/plan/decide",
		"/v1/github/auto-merge-start",
		"/v1/slices/S1/merge-hold/release",
		"/v1/items/I2/owner",
		"/v1/workstreams/team/owners/add",
		"/v1/workstreams/team/collaborators/add",
		"/v1/workstreams/team/limits",
		"/v1/workstreams/team/merge",
		"/v1/workstreams/team/review",
		"/v1/workstreams/team/sources",
		"/v1/workstreams/team/dispatchers",
		"/v1/workstreams/team/publishers",
		"/v1/workstreams/team/dispatchers/build/pause",
		"/v1/workstreams",
		"/v1/flags",
		"/v1/proposals",
		"/v1/plan/start",
		"/v1/items/I2/assign",
		"/v1/backlog/sync",
		"/v1/machines/" + machineRunner + "/revoke",
		"/v1/tick",
	} {
		t.Run(path, func(t *testing.T) {
			f.do("POST", path, `{"answer":"yes","owner":"owner","actor":"owner","reason":"no","name":"example"}`, token, http.StatusForbidden)
		})
	}
	if f.eng.MachineActive(machineRunner) != true {
		t.Fatal("refused revoke changed the machine identity")
	}
}

func TestMachineIdentityRevocation(t *testing.T) {
	f := newMachineFixture(t)
	token := f.machineToken(nil)
	res := f.claimPlan(token, "team", http.StatusOK)
	claim, _ := flow.PlanClaimFrom(res)
	before := f.do("GET", "/v1/runs/"+claim.RunID, "", f.personToken("operator"), http.StatusOK).Body.String()

	f.do("POST", "/v1/machines/"+machineRunner+"/revoke", "", f.personToken("owner"), http.StatusForbidden)
	f.do("POST", "/v1/machines/"+machineRunner+"/revoke", "", res.RunToken, http.StatusForbidden)
	f.do("POST", "/v1/machines/unknown/revoke", "", f.personToken("operator"), http.StatusNotFound)
	f.do("POST", "/v1/machines/"+machineRunner+"/revoke", "", f.personToken("operator"), http.StatusOK)
	if f.eng.MachineActive(machineRunner) {
		t.Fatal("revocation did not take effect")
	}
	ctx := flow.WithMachineAuth(t.Context(), f.platform.URL, "repo:acme/app:ref:refs/heads/main", machineRunner)
	if err := f.eng.CheckMachineGrant(ctx, flow.GrantNudgeRuns, "team", ""); flow.CodeOf(err) != flow.CodeForbidden {
		t.Fatalf("revoked machine kept its grant: %v", err)
	}

	f.do("GET", "/v1/whoami", "", token, http.StatusUnauthorized)
	f.claimPlan(token, "team", http.StatusUnauthorized)
	f.do("POST", "/v1/runs/"+claim.RunID+"/heartbeat", `{}`, token, http.StatusUnauthorized)
	for _, callback := range []string{"heartbeat", "flag", "submit", "propose", "release"} {
		f.do("POST", "/v1/runs/"+claim.RunID+"/"+callback, `{}`, res.RunToken, http.StatusUnauthorized)
	}
	f.do("GET", "/v1/runs/"+claim.RunID+"/brief", "", res.RunToken, http.StatusUnauthorized)
	if _, err := f.eng.Heartbeat(flow.WithRunGrant(t.Context(), mustGrant(t, f.eng, res.RunToken)), machineRunner, "", claim.RunID, ""); flow.CodeOf(err) != flow.CodeForbidden {
		t.Fatalf("engine accepted a revoked machine's run token: %v", err)
	}
	if after := f.do("GET", "/v1/runs/"+claim.RunID, "", f.personToken("operator"), http.StatusOK).Body.String(); after != before {
		t.Fatalf("refused requests changed the run:\n%s\n%s", before, after)
	}

	f.do("POST", "/v1/machines/"+machineRunner+"/revoke", "", f.personToken("operator"), http.StatusOK)
	f.do("POST", "/v1/machines/"+machineRunner+"/restore", "", f.personToken("operator"), http.StatusOK)
	f.do("POST", "/v1/runs/"+claim.RunID+"/heartbeat", `{}`, res.RunToken, http.StatusOK)
	f.claimPlan(token, "team", http.StatusOK)

	events, err := f.storage.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var changes []string
	for _, ev := range events {
		if ev.Type == flow.EvMachineRevoked || ev.Type == flow.EvMachineRestored {
			changes = append(changes, ev.Type+":"+ev.Actor)
		}
	}
	if strings.Join(changes, ",") != "machine_revoked:operator,machine_restored:operator" {
		t.Fatalf("unexpected revocation events: %v", changes)
	}
	replayed, err := flow.NewEngine(t.Context(), f.eng.Config(), f.storage, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !replayed.MachineActive(machineRunner) {
		t.Fatal("replay lost the restore")
	}
}

func mustGrant(t *testing.T, eng *flow.Engine, token string) flow.RunGrant {
	t.Helper()
	grant, err := eng.RunGrant(token)
	if err != nil {
		t.Fatal(err)
	}
	return grant
}
