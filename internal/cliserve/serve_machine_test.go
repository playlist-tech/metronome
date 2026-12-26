package cliserve_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/oidc/oidctest"
)

func TestServeTrustsConfiguredMachineIssuer(t *testing.T) {
	dir := t.TempDir()
	config := filepath.Join(dir, "config.json")
	people, platform := oidctest.New(t), oidctest.New(t)
	clienv.WriteServeConfig(t, config, fmt.Sprintf(`{"version":1,"actor":"metronome","operators":["operator"],
		"auth":{"issuer":%q,"audience":"metronome","actor_claim":"preferred_username","machines":[
			{"issuer":%q,"audience":"metronome-machines","subject":"repo:acme/app:*","runner":"build-farm","workstreams":["team"],"stages":["plan"]}]},
		"workstreams":[{"name":"team","owners":["owner"]},{"name":"other","owners":["owner"]}]}`, people.URL, platform.URL))
	client, log, stop := clienv.StartConfiguredService(t, filepath.Join(dir, "tracker.db"), config)
	defer stop()
	if !strings.Contains(log.String(), "auth: machine issuer "+platform.URL+", audience metronome-machines, runner build-farm") {
		t.Fatalf("serve did not report the machine issuer: %s", log.String())
	}
	bearer := func(token string) api.Client {
		return api.Client{BaseURL: client.BaseURL, Token: func(context.Context) (string, error) { return token, nil }}
	}
	machine := bearer(oidctest.Sign(t, "RS256", "first", map[string]any{"iss": platform.URL, "aud": "metronome-machines", "exp": time.Now().Add(time.Hour).Unix(), "sub": "repo:acme/app:ref:refs/heads/main"}))
	operator := bearer(oidctest.Sign(t, "RS256", "first", map[string]any{"iss": people.URL, "aud": "metronome", "exp": time.Now().Add(time.Hour).Unix(), "sub": "operator-id", "preferred_username": "operator"}))
	status := func(err error) int {
		var statusErr *api.StatusError
		if errors.As(err, &statusErr) {
			return statusErr.Code
		}
		if err != nil {
			t.Fatal(err)
		}
		return http.StatusOK
	}
	var who api.Identity
	if err := machine.Get(t.Context(), "/v1/whoami", &who); err != nil || who.Actor != "build-farm" || who.Machine != "build-farm" {
		t.Fatalf("machine bearer was not mapped to its runner: %+v, %v", who, err)
	}
	var res flow.Result
	if code := status(machine.Post(t.Context(), "/v1/plan/claims", "", api.PlanClaimRequest{RunnerID: "remote", Workstream: "team"}, &res)); code != http.StatusConflict {
		t.Fatalf("in-scope claim of an empty workstream: %d", code)
	}
	if code := status(machine.Post(t.Context(), "/v1/plan/claims", "", api.PlanClaimRequest{RunnerID: "remote", Workstream: "other"}, &res)); code != http.StatusForbidden {
		t.Fatalf("out-of-scope claim: %d", code)
	}
	if err := operator.Post(t.Context(), "/v1/machines/build-farm/revoke", "", struct{}{}, nil); err != nil {
		t.Fatal(err)
	}
	if code := status(machine.Get(t.Context(), "/v1/whoami", &who)); code != http.StatusUnauthorized {
		t.Fatalf("revoked machine bearer: %d", code)
	}
}
