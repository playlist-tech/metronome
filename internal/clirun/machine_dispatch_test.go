package clirun_test

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/cli"
	"github.com/jystringfellow/metronome/internal/clitest"
	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/oidc"
	"github.com/jystringfellow/metronome/internal/oidc/oidctest"
	"github.com/jystringfellow/metronome/internal/store"
)

func TestDispatchAsMachineIdentity(t *testing.T) {
	platform := oidctest.New(t)
	log := store.NewMemory()
	cfg := flow.DefaultConfig()
	cfg.SignIn = true
	cfg.Operators = []string{"operator"}
	cfg.Machines = map[string]flow.MachineScope{"build-farm": {Workstreams: []string{"team"}, Stages: []string{flow.StagePlan}}}
	eng, err := flow.NewEngine(t.Context(), cfg, log, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range []func() (flow.Result, error){
		func() (flow.Result, error) {
			return eng.CreateWorkstream(t.Context(), "owner", "", "team", flow.PartialLimits{})
		},
		func() (flow.Result, error) {
			return eng.CreateWorkstream(t.Context(), "owner", "", "other", flow.PartialLimits{})
		},
		func() (flow.Result, error) {
			return eng.SetWorkstreamRepos(t.Context(), "owner", "", "team", []string{"acme/app"})
		},
		func() (flow.Result, error) {
			return eng.SyncBacklog(t.Context(), "owner", "", "other", []flow.BacklogItem{{Ref: "ACME-1", Title: "Other", Owner: "owner"}})
		},
		func() (flow.Result, error) {
			return eng.SyncBacklog(t.Context(), "owner", "", "team", []flow.BacklogItem{{Ref: "ACME-2", Title: "Export", Owner: "owner"}})
		},
	} {
		if _, err := step(); err != nil {
			t.Fatal(err)
		}
	}
	subject, err := oidc.ParseSubjectPattern("repo:acme/app:*")
	if err != nil {
		t.Fatal(err)
	}
	svc := api.NewService(api.AuthOptions{Authenticator: oidc.Trust{Machines: []oidc.Machine{{
		Verifier: oidc.Verifier{Keys: &oidc.KeySet{Issuer: platform.URL}, Audience: "metronome-machines"}, Subject: subject, Runner: "build-farm",
	}}}})
	svc.Ready(eng, log)
	token := oidctest.Sign(t, "RS256", "first", map[string]any{"iss": platform.URL, "aud": "metronome-machines", "exp": time.Now().Add(time.Hour).Unix(), "sub": "repo:acme/app:ref:refs/heads/main"})
	t.Setenv("METRONOME_TOKEN", token)
	t.Setenv("METRONOME_ACTOR", "")
	dir := t.TempDir()
	path := filepath.Join(dir, "env.json")
	plan := `[{"title":"Export CSV","repo":"acme/app","criteria":["CSV"]}]`
	args := append([]string{"--server", "http://127.0.0.1", "dispatch", "--stage", "plan", "--runner", "remote", "--max-failures", "1", "--"}, clitest.Helper(t, "env", path, "plan", plan)...)
	deps := cli.Deps{HTTP: &http.Client{Transport: clienv.HandlerTransport{Handler: svc}}, Wait: func(context.Context, time.Duration) error { return context.Canceled }}
	var output clienv.RunOutputBuffer
	code := cli.RunWithDeps(t.Context(), args, &output, &output, deps)
	if strings.Contains(output.String(), token) || !strings.Contains(output.String(), "claimed item I2") {
		t.Fatalf("exit %d: %s", code, output.String())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var seen clitest.HelperEnvironment
	if err := json.Unmarshal(data, &seen); err != nil {
		t.Fatal(err)
	}
	if seen.Vars["METRONOME_ITEM_ID"] != "I2" || !strings.HasPrefix(seen.Vars["METRONOME_RUN_TOKEN"], flow.RunTokenPrefix+seen.Vars["METRONOME_RUN_ID"]+"_") || seen.Vars["METRONOME_TOKEN"] != "" {
		t.Fatalf("the dispatched run did not get its own run token: %v", seen.Vars)
	}
	var claimed, proposed bool
	for _, ev := range eng.EventsAfter(0, 0) {
		switch ev.Type {
		case flow.EvPlanClaimed:
			claimed = ev.Actor == "build-farm" && ev.Auth != nil && ev.Auth.Machine == "build-farm" && ev.Auth.Issuer == platform.URL && ev.Auth.Subject == "repo:acme/app:ref:refs/heads/main"
		case flow.EvPlanProposed:
			proposed = ev.Actor == "build-farm" && ev.Auth != nil && ev.Auth.RunToken != "" && ev.Auth.Machine == "build-farm"
		}
	}
	if !claimed || !proposed {
		t.Fatalf("claim or proposal was not attributed to the machine identity: %s", output.String())
	}
	before := eng.LastSeq()
	output = clienv.RunOutputBuffer{}
	args = append([]string{"--server", "http://127.0.0.1", "dispatch", "--stage", "execute", "--runner", "remote", "--max-failures", "1", "--"}, clitest.Helper(t, "exit", "0")...)
	if code := cli.RunWithDeps(t.Context(), args, &output, &output, deps); code == 0 || !strings.Contains(output.String(), "may not claim execute work") || strings.Contains(output.String(), token) {
		t.Fatalf("out-of-scope dispatch: exit %d: %s", code, output.String())
	}
	if eng.LastSeq() != before {
		t.Fatal("refused dispatch appended events")
	}
}
