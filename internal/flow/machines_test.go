package flow_test

import (
	"context"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

const machine = "build-farm"

func machineEngine(t *testing.T) *flow.Engine {
	t.Helper()
	cfg := flow.DefaultConfig()
	cfg.SignIn = true
	cfg.Operators = []string{"operator"}
	cfg.Machines = map[string]flow.MachineScope{
		machine: {
			Workstreams: []string{"team"},
			Stages:      []string{flow.StagePlan},
			Grants:      map[string][]string{flow.GrantPushFindings: {"alerts"}, flow.GrantNudgeRuns: nil},
		},
		"scanner": {Workstreams: []string{"team"}},
	}
	eng, err := flow.NewEngine(t.Context(), cfg, store.NewMemory(), nil)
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
		func() (flow.Result, error) { return eng.AddOwner(t.Context(), "owner", "", "team", machine) },
		func() (flow.Result, error) {
			return eng.SyncBacklog(t.Context(), "owner", "", "team", []flow.BacklogItem{{Ref: "ACME-1", Title: "Example", Owner: machine}})
		},
	} {
		if _, err := step(); err != nil {
			t.Fatal(err)
		}
	}
	return eng
}

func machineContext(t *testing.T, name string) context.Context {
	return flow.WithMachineAuth(t.Context(), "https://platform.example.com", "repo:acme/app:ref:refs/heads/main", name)
}

func TestCheckMachineGrant(t *testing.T) {
	eng := machineEngine(t)
	claim, err := eng.ClaimPlan(t.Context(), "owner", "", "laptop", "team", "I1")
	if err != nil {
		t.Fatal(err)
	}
	grant, err := eng.RunGrant(claim.RunToken)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name                       string
		ctx                        context.Context
		action, workstream, source string
		allowed                    bool
	}{
		{"push findings into a granted source", machineContext(t, machine), flow.GrantPushFindings, "team", "alerts", true},
		{"nudge runs in its workstream", machineContext(t, machine), flow.GrantNudgeRuns, "team", "", true},
		{"push findings into another source", machineContext(t, machine), flow.GrantPushFindings, "team", "other-alerts", false},
		{"push findings without a source", machineContext(t, machine), flow.GrantPushFindings, "team", "", false},
		{"push findings in another workstream", machineContext(t, machine), flow.GrantPushFindings, "other", "alerts", false},
		{"nudge runs in another workstream", machineContext(t, machine), flow.GrantNudgeRuns, "other", "", false},
		{"push findings without the grant", machineContext(t, "scanner"), flow.GrantPushFindings, "team", "alerts", false},
		{"nudge runs without the grant", machineContext(t, "scanner"), flow.GrantNudgeRuns, "team", "", false},
		{"unknown action", machineContext(t, machine), "merge", "team", "", false},
		{"unconfigured machine", machineContext(t, "unknown"), flow.GrantNudgeRuns, "team", "", false},
		{"person", flow.WithAuth(t.Context(), "https://issuer.example.com", "owner-id"), flow.GrantNudgeRuns, "team", "", false},
		{"run token", flow.WithRunGrant(t.Context(), grant), flow.GrantNudgeRuns, "team", "", false},
		{"no credential", t.Context(), flow.GrantPushFindings, "team", "alerts", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := eng.CheckMachineGrant(tc.ctx, tc.action, tc.workstream, tc.source)
			if tc.allowed && err != nil {
				t.Fatalf("refused: %v", err)
			}
			if !tc.allowed && flow.CodeOf(err) != flow.CodeForbidden {
				t.Fatalf("want 403, got %v", err)
			}
		})
	}
	if _, err := eng.RevokeMachine(t.Context(), "operator", "", machine); err != nil {
		t.Fatal(err)
	}
	for _, action := range []string{flow.GrantPushFindings, flow.GrantNudgeRuns} {
		if err := eng.CheckMachineGrant(machineContext(t, machine), action, "team", "alerts"); flow.CodeOf(err) != flow.CodeForbidden {
			t.Fatalf("revoked machine kept %s: %v", action, err)
		}
	}
	if _, err := eng.RestoreMachine(t.Context(), "operator", "", machine); err != nil {
		t.Fatal(err)
	}
	if err := eng.CheckMachineGrant(machineContext(t, machine), flow.GrantNudgeRuns, "team", ""); err != nil {
		t.Fatalf("restored machine refused: %v", err)
	}
}

func TestMachineIdentityCannotActAsPerson(t *testing.T) {
	eng := machineEngine(t)
	if _, err := eng.RaiseFlag(t.Context(), "owner", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskAnswer, "Ship it?", machine); err != nil {
		t.Fatal(err)
	}
	ctx := machineContext(t, machine)
	before := eng.LastSeq()
	for name, act := range map[string]func() (flow.Result, error){
		"answer an ask":    func() (flow.Result, error) { return eng.ResolveFlag(ctx, machine, "", "F1", "yes") },
		"approve a plan":   func() (flow.Result, error) { return eng.ApprovePlan(ctx, machine, "", "I1", nil) },
		"send back a plan": func() (flow.Result, error) { return eng.SendBackPlan(ctx, machine, "", "I1", "no") },
		"start a plan":     func() (flow.Result, error) { return eng.StartPlan(ctx, machine, "", "team", "I1") },
		"change the owner": func() (flow.Result, error) { return eng.SetOwner(ctx, machine, "", "I1", "owner") },
		"add an owner":     func() (flow.Result, error) { return eng.AddOwner(ctx, machine, "", "team", "sam") },
		"change settings": func() (flow.Result, error) {
			return eng.SetMergeSettings(ctx, machine, "", "team", flow.PartialMergeSettings{})
		},
		"add a source": func() (flow.Result, error) {
			return eng.AddSource(ctx, machine, "", "team", flow.SourceSpec{Name: "alerts"})
		},
		"add a dispatcher": func() (flow.Result, error) {
			return eng.AddDispatcher(ctx, machine, "", "team", flow.DispatcherSpec{})
		},
		"revoke a machine":     func() (flow.Result, error) { return eng.RevokeMachine(ctx, machine, "", "scanner") },
		"claim out of a stage": func() (flow.Result, error) { return eng.Claim(ctx, machine, "", "remote", "team", "") },
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := act(); flow.CodeOf(err) != flow.CodeForbidden {
				t.Fatalf("want 403, got %v", err)
			}
			if eng.LastSeq() != before {
				t.Fatal("refusal appended events")
			}
		})
	}
	if _, err := eng.ResolveFlag(t.Context(), "owner", "", "F1", "yes"); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.ClaimPlan(ctx, machine, "", "remote", "team", "I1"); err != nil {
		t.Fatalf("in-scope claim refused: %v", err)
	}
}

func TestMachineRevocationRequiresOperator(t *testing.T) {
	eng := machineEngine(t)
	if _, err := eng.RevokeMachine(t.Context(), "owner", "", machine); flow.CodeOf(err) != flow.CodeForbidden {
		t.Fatalf("owner revoked a machine identity: %v", err)
	}
	if _, err := eng.RevokeMachine(t.Context(), "operator", "", "unknown"); flow.CodeOf(err) != flow.CodeNotFound {
		t.Fatalf("revoked an unconfigured machine identity: %v", err)
	}
	res, err := eng.RestoreMachine(t.Context(), "operator", "", machine)
	if err != nil || len(res.Events) != 0 {
		t.Fatalf("restoring an active machine identity wrote events: %v %v", res, err)
	}
	if _, err := eng.RevokeMachine(t.Context(), "operator", "", machine); err != nil || eng.MachineActive(machine) {
		t.Fatalf("revocation failed: %v", err)
	}
	if _, err := eng.ClaimPlan(machineContext(t, machine), machine, "", "remote", "team", "I1"); flow.CodeOf(err) != flow.CodeForbidden {
		t.Fatalf("revoked machine claimed: %v", err)
	}
}

func TestMachineClaimNeverTransfersOwnership(t *testing.T) {
	eng := machineEngine(t)
	if _, err := eng.SetOwnerOnClaim(t.Context(), "owner", "", "team", "driver"); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.SyncBacklog(t.Context(), "owner", "", "team", []flow.BacklogItem{{Ref: "ACME-2", Title: "Source owned", Owner: "pat"}}); err != nil {
		t.Fatal(err)
	}
	res, err := eng.ClaimPlan(machineContext(t, machine), machine, "", "remote", "team", "I2")
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range res.Events {
		if ev.Type == flow.EvItemOwnerChanged {
			t.Fatalf("a machine claim transferred ownership: %s", ev.Data)
		}
	}
}
