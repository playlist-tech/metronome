package flow_test

import (
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

func findingsPushEngine(t *testing.T) *flow.Engine {
	t.Helper()
	cfg := flow.DefaultConfig()
	cfg.SignIn = true
	cfg.Operators = []string{"operator"}
	cfg.Loops = loopTestPolicy{}
	cfg.Machines = map[string]flow.MachineScope{
		machine:   {Workstreams: []string{"team"}, Grants: map[string][]string{flow.GrantPushFindings: {"alerts"}}},
		"scanner": {Workstreams: []string{"team"}, Grants: map[string][]string{flow.GrantNudgeRuns: nil}},
	}
	eng, err := flow.NewEngine(t.Context(), cfg, store.NewMemory(), nil)
	if err != nil {
		t.Fatal(err)
	}
	watch := flow.WatchSpec{Component: "checkout", DedupeKey: "fingerprint", Window: "1h", Owner: "owner"}
	for _, step := range []func() (flow.Result, error){
		func() (flow.Result, error) {
			return eng.CreateWorkstream(t.Context(), "owner", "", "team", flow.PartialLimits{})
		},
		func() (flow.Result, error) {
			return eng.CreateWorkstream(t.Context(), "owner", "", "other", flow.PartialLimits{})
		},
		func() (flow.Result, error) {
			return eng.AddSource(t.Context(), "owner", "", "team", flow.SourceSpec{Name: "alerts", Command: "watch", Watch: &watch})
		},
		func() (flow.Result, error) {
			return eng.AddSource(t.Context(), "owner", "", "team", flow.SourceSpec{Name: "scan", Command: "watch", Watch: &watch})
		},
		func() (flow.Result, error) {
			return eng.AddSource(t.Context(), "owner", "", "other", flow.SourceSpec{Name: "alerts", Command: "watch", Watch: &watch})
		},
	} {
		if _, err := step(); err != nil {
			t.Fatal(err)
		}
	}
	return eng
}

func TestPushedFindingsNeedThePushGrantForTheirSource(t *testing.T) {
	eng := findingsPushEngine(t)
	findings := []flow.Finding{finding("E1", "Checkout fails"), finding("E1", "Checkout fails again")}
	refused := func(name string, err error) {
		t.Helper()
		if flow.CodeOf(err) != flow.CodeForbidden {
			t.Fatalf("%s: want 403, got %v", name, err)
		}
	}
	seq := eng.LastSeq()
	_, err := eng.RecordFindings(machineContext(t, machine), machine, "", "team", "alerts", findings)
	refused("machine through RecordFindings without the push path", err)
	_, err = eng.RecordPushedFindings(machineContext(t, "scanner"), "scanner", "", "team", "alerts", findings)
	refused("machine without the grant", err)
	_, err = eng.RecordPushedFindings(machineContext(t, machine), machine, "", "team", "scan", findings)
	refused("machine pushing into another source", err)
	_, err = eng.RecordPushedFindings(machineContext(t, machine), machine, "", "other", "alerts", findings)
	refused("machine pushing into another workstream", err)
	_, err = eng.RecordPushedFindings(machineContext(t, "unknown"), "unknown", "", "team", "alerts", findings)
	refused("unconfigured machine", err)
	_, err = eng.AddSource(machineContext(t, machine), machine, "", "team", flow.SourceSpec{Name: "extra", Command: "watch"})
	refused("machine managing a workstream", err)
	if eng.LastSeq() != seq {
		t.Fatal("a refused push recorded events")
	}

	res, err := eng.RecordPushedFindings(machineContext(t, machine), machine, "", "team", "alerts", findings)
	if err != nil {
		t.Fatalf("machine holding the grant was refused: %v", err)
	}
	wantEventTypes(t, res, flow.EvItemAdded, flow.EvFindingRecorded, flow.EvFindingRecorded)
	for _, ev := range res.Events {
		if ev.Auth == nil || ev.Auth.Machine != machine {
			t.Fatalf("pushed finding not attributed to the machine: %+v", ev.Auth)
		}
	}

	if _, err := eng.RevokeMachine(t.Context(), "operator", "", machine); err != nil {
		t.Fatal(err)
	}
	_, err = eng.RecordPushedFindings(machineContext(t, machine), machine, "", "team", "alerts", findings)
	refused("revoked machine", err)
}

func TestPushedFindingsRefusePeopleAndRunTokens(t *testing.T) {
	eng := findingsPushEngine(t)
	if _, err := eng.SyncBacklog(t.Context(), "owner", "", "team", []flow.BacklogItem{{Ref: "ACME-1", Title: "Example", Owner: "owner"}}); err != nil {
		t.Fatal(err)
	}
	claim, err := eng.ClaimPlan(t.Context(), "owner", "", "laptop", "team", "")
	if err != nil {
		t.Fatal(err)
	}
	grant, err := eng.RunGrant(claim.RunToken)
	if err != nil {
		t.Fatal(err)
	}
	findings := []flow.Finding{finding("E1", "Checkout fails")}
	if err := eng.CheckMachineGrant(flow.WithAuth(t.Context(), "https://issuer.example.com", "owner-id"), flow.GrantPushFindings, "team", "alerts"); flow.CodeOf(err) != flow.CodeForbidden {
		t.Fatalf("person passed the push grant check: %v", err)
	}
	if _, err := eng.RecordPushedFindings(flow.WithRunGrant(t.Context(), grant), "owner", "", "team", "alerts", findings); flow.CodeOf(err) != flow.CodeForbidden {
		t.Fatalf("run token pushed findings: %v", err)
	}
}

func TestPushedFindingsKeepWatcherValidation(t *testing.T) {
	eng := findingsPushEngine(t)
	runToken := flow.RunTokenPrefix + "R1_" + strings.Repeat("a", 43)
	seq := eng.LastSeq()
	for _, f := range []flow.Finding{
		finding("E1", "token "+runToken),
		{Summary: "x", Details: runToken, Attributes: map[string]string{"fingerprint": "E1"}},
		{Summary: "x", Attributes: map[string]string{"fingerprint": "E1", "token": runToken}},
		finding("E1", "x", "https://user:secret@ci.example.com/run/1"),
		finding("E1", "x", "https://ci.example.com/?t="+runToken),
	} {
		if _, err := eng.RecordPushedFindings(machineContext(t, machine), machine, "", "team", "alerts", []flow.Finding{f}); flow.CodeOf(err) != flow.CodeInvalid {
			t.Fatalf("finding %+v: want invalid, got %v", f, err)
		}
	}
	if eng.LastSeq() != seq {
		t.Fatal("a rejected finding reached the event log")
	}
}
