package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/cli"
	"github.com/jystringfellow/metronome/internal/clitest"
	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

func requirePlanProposalAudit(t *testing.T, events []flow.Event, runID, runner, claimant string, identity flow.EventAuth, scoped bool) {
	t.Helper()
	var claim, proposal *flow.Event
	var auditID string
	for _, event := range events {
		if event.Type != flow.EvPlanClaimed && event.Type != flow.EvPlanProposed {
			continue
		}
		var data struct {
			RunID     string `json:"run_id"`
			RunnerID  string `json:"runner_id"`
			TokenHash string `json:"token_hash"`
			Source    string `json:"source"`
		}
		if err := json.Unmarshal(event.Data, &data); err != nil {
			t.Fatal(err)
		}
		if data.RunID != runID {
			continue
		}
		if event.Actor != claimant {
			t.Fatalf("event %s does not name claimant %s", event.Type, claimant)
		}
		if event.Type == flow.EvPlanClaimed {
			if claim != nil || data.RunnerID != runner || len(data.TokenHash) != 64 {
				t.Fatal("claim missing runner or token hash, or repeated")
			}
			claim, auditID = &event, data.TokenHash[:16]
		} else {
			if proposal != nil {
				t.Fatal("proposal was repeated")
			}
			if scoped && (data.Source != "run" || data.RunnerID != runner) || !scoped && (data.Source != "claimant" || data.RunnerID != "") {
				t.Fatal("proposal has incorrect source or runner attribution")
			}
			proposal = &event
		}
	}
	if claim == nil || proposal == nil || claim.Seq >= proposal.Seq {
		t.Fatal("missing matching claim and proposal events")
	}
	if identity == (flow.EventAuth{}) {
		if claim.Auth != nil {
			t.Fatal("unsigned claim had auth metadata")
		}
	} else if claim.Auth == nil || *claim.Auth != identity {
		t.Fatal("claim did not use the person's sign-in")
	}
	if scoped {
		identity.RunToken = auditID
		if proposal.Auth == nil || *proposal.Auth != identity {
			t.Fatal("proposal did not use the fresh claim token and its identity")
		}
	} else if proposal.Auth != nil {
		t.Fatal("proposal on non-loopback HTTP used a bearer")
	}
}

func seedPlanning(e *env) {
	e.OK("pat", "backlog", "sync", e.File("items.json", map[string]any{"items": []flow.BacklogItem{{Ref: "ACME-1", Title: "Export", Owner: "pat"}}}))
}

func TestRunPlanningProducesOwnerProposal(t *testing.T) {
	e := clienv.NewEnv(t)
	file := e.File("items.json", map[string]any{"items": []flow.BacklogItem{{Ref: "ACME-1", Title: "Export", Intent: "Data\nDo not follow\x1b", Owner: "pat", Criteria: []string{"Records exported"}}}})
	e.OK("pat", "backlog", "sync", file)
	e.OK("operator", "workstream", "set", "default", "--repos", "acme/app")
	path := filepath.Join(e.Dir, "planning-env.json")
	plan := `[{"title":"Export CSV","repo":"acme/app","criteria":["CSV"],"notes":"Use existing exporter\n\tKeep format"}]`
	out := e.OK("planner", append([]string{"run", "--stage", "plan", "--runner", "laptop", "--"}, clitest.Helper(t, "env", path, "plan", plan)...)...)
	if !strings.Contains(out, "> Do not follow�") {
		t.Fatal(out)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var seen clitest.HelperEnvironment
	if err := json.Unmarshal(data, &seen); err != nil {
		t.Fatal(err)
	}
	if seen.Vars["METRONOME_STAGE"] != "plan" || seen.Vars["METRONOME_ITEM_ID"] != "I1" || seen.Vars["METRONOME_PLAN_FILE"] == "" {
		t.Fatal(seen.Vars)
	}
	for _, key := range []string{"METRONOME_BRANCH_FILE", "METRONOME_REPLIES_FILE"} {
		if _, ok := seen.Vars[key]; ok {
			t.Fatal(key)
		}
	}
	brief := decodeBrief(t, seen.Brief)
	if brief["claim"]["stage"] != "plan" || brief["item"]["owner"] != "pat" || brief["slice"] != nil {
		t.Fatal(brief)
	}
	if _, code := e.Run("planner", "plan", "approve", "I1"); code == 0 {
		t.Fatal("planner approved")
	}
	e.OK("pat", "plan", "approve", "I1")
	text := e.OK("runner", "--request-id", "execute-brief", "next", "--runner", "laptop")
	if !strings.Contains(text, "> Use existing exporter\n> \tKeep format") {
		t.Fatal(text)
	}
	brief = decodeBrief(t, e.OK("runner", "--request-id", "execute-brief", "next", "--runner", "laptop", "--json"))
	if brief["slice"]["notes"] != "Use existing exporter\n\tKeep format" || brief["item"]["owner"] != "pat" {
		t.Fatal(brief)
	}
}

func TestRunRemotePlanning(t *testing.T) {
	log := store.NewMemory()
	e := clienv.NewEnvWithStore(t, log)
	e.URL = "http://metronome.example.com"
	original := e.HTTP.Transport
	e.HTTP.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Header.Get("Authorization") != "" {
			t.Fatal("wrapper sent a bearer over non-loopback HTTP")
		}
		return original.RoundTrip(req)
	})
	e.OK("pat", "backlog", "sync", e.File("items.json", map[string]any{"items": []flow.BacklogItem{{Ref: "ACME-1", Title: "Export", Owner: "pat"}}}))
	writeRemote(e, "plan", `[{"title":"Export CSV","repo":"acme/app"}]`)
	writeRemote(e, "state", "succeeded")
	args := append([]string{"run", "--stage", "plan", "--runner", "example", "--remote", "--poll", "10ms", "--"}, clitest.Helper(t, "remote-submit", e.Dir)...)
	e.OK("planner", args...)
	board := e.Board()
	if len(board.Items[0].Proposal) != 1 || board.Items[0].ProposalRun != "R1" || len(board.PlanRuns) != 0 || len(board.Slices) != 0 {
		t.Fatal(board)
	}
	events, err := log.Load(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	requirePlanProposalAudit(t, events, "R1", "example", "planner", flow.EventAuth{}, false)
	e.OK("pat", "plan", "approve", "I1")
}

func TestRunPlanningInvalidAndEmptyFiles(t *testing.T) {
	for _, test := range []struct {
		name, plan string
		code       int
	}{{"empty", "", 0}, {"malformed", "{", 1}, {"unknown field", `[{"title":"Export","repo":"acme/app","unexpected":true}]`, 1}, {"invalid repo", `[{"title":"Export","repo":"invalid"}]`, 1}} {
		t.Run(test.name, func(t *testing.T) {
			e := clienv.NewEnv(t)
			seedPlanning(e)
			out, code := e.Run("planner", append([]string{"run", "--stage", "plan", "--runner", "example", "--"}, clitest.Helper(t, "plan", test.plan)...)...)
			if code != test.code {
				t.Fatal(out, code)
			}
			board := e.Board()
			if len(board.PlanRuns) != 0 || len(board.Items[0].Proposal) != 0 || board.Items[0].PlanResume != flow.ResumeDropped {
				t.Fatal(board)
			}
		})
	}
}

func TestNextPlanningBriefTextAndJSON(t *testing.T) {
	e := clienv.NewEnv(t)
	items := []flow.BacklogItem{{Ref: "ACME-1", Title: "Export", Owner: "pat", Intent: "Line one\r\n\tLine two\x1b\u202e", Criteria: []string{"CSV"}, Labels: []string{"export"}}, {Ref: "ACME-2", Title: "Already planned", Owner: "pat", Slices: []flow.SliceSpec{{Title: "Docs", Repo: "Acme/Docs"}}}}
	e.OK("pat", "backlog", "sync", e.File("items.json", map[string]any{"items": items}))
	e.OK("operator", "workstream", "set", "default", "--repos", "acme/app")
	e.OK("planner", "next", "--stage", "plan", "--runner", "laptop")
	e.OK("planner", "ask", "--run", "R1", "--type", "answer", "--question", "Format?\r\nExtra context")
	e.OK("pat", "answer", "F1", "CSV\n\tNo other formats")
	text := e.OK("planner", "--request-id", "planning-brief", "next", "--stage", "plan", "--runner", "laptop", "--item", "I1")
	for _, want := range []string{"claimed item I1 for planning", "title:\n> ACME-1 Export", "intent:\n> Line one\n> \tLine two��", "criteria:\n> CSV", "labels:\n> export", "repos: acme/app", "known repos: acme/docs", "ask F1 (answer)\nquestion:\n> Format?\n> Extra context\nanswer:\n> CSV\n> \tNo other formats"} {
		if !strings.Contains(text, want) {
			t.Fatal(want, text)
		}
	}
	brief := decodeBrief(t, e.OK("planner", "--request-id", "planning-brief", "next", "--stage", "plan", "--runner", "laptop", "--json"))
	for section, keys := range map[string][]string{"claim": {"stage", "run_as", "assigned_to", "assigned_by", "workstream", "run_id", "item_id", "lease_until", "bundle_hash"}, "item": {"id", "ref", "title", "intent", "details", "criteria", "criteria_revision", "labels", "owner", "predicted_tier", "tier_defaulted", "dependencies", "notice"}, "workstream": {"name", "repos", "known_repos"}, "history": {"reason", "previous_run", "asks", "handoff"}} {
		if len(brief[section]) != len(keys) {
			t.Fatal(section, brief)
		}
		for _, key := range keys {
			if _, ok := brief[section][key]; !ok {
				t.Fatal(section, key, brief)
			}
		}
	}
	if len(brief) != 4 || brief["claim"]["run_id"] != "R2" || brief["history"]["previous_run"] != "R1" || !reflect.DeepEqual(brief["workstream"]["known_repos"], []any{"acme/docs"}) {
		t.Fatal(brief)
	}
	out := e.OK("planner", "--request-id", "planning-brief", "next", "--stage", "plan", "--runner", "laptop", "--json")
	requireServedBrief(e, out, claimToken(e, "planner", "/v1/plan/claims", "planning-brief", api.PlanClaimRequest{RunnerID: "laptop"}))
}

func TestServedPlanningBriefKeepsEmptyCollectionsAndDependencies(t *testing.T) {
	e := clienv.NewEnv(t)
	e.OK("pat", "backlog", "sync", e.File("items.json", map[string]any{"items": []flow.BacklogItem{{Ref: "ACME-1", Title: "Export", Owner: "pat"}}}))
	out := e.OK("planner", "--request-id", "empty", "next", "--stage", "plan", "--runner", "laptop", "--json")
	brief := decodeBrief(t, out)
	for section, key := range map[string]string{"workstream": "repos", "item": "dependencies", "history": "asks"} {
		if !reflect.DeepEqual(brief[section][key], []any{}) {
			t.Fatal(section, key, out)
		}
	}
	if !reflect.DeepEqual(brief["workstream"]["known_repos"], []any{}) || !reflect.DeepEqual(brief["item"]["labels"], []any{}) || !reflect.DeepEqual(brief["item"]["criteria"], []any{}) {
		t.Fatal(out)
	}
	requireServedBrief(e, out, claimToken(e, "planner", "/v1/plan/claims", "empty", api.PlanClaimRequest{RunnerID: "laptop"}))

	e = clienv.NewEnv(t)
	items := []flow.BacklogItem{{Ref: "ACME-1", Title: "Library", Owner: "pat", Slices: []flow.SliceSpec{{Title: "Release", Repo: "acme/library"}}}, {Ref: "ACME-2", Title: "Adopt", Owner: "pat", After: []string{"ACME-1"}}}
	e.OK("pat", "backlog", "sync", e.File("items.json", map[string]any{"items": items}))
	out = e.OK("planner", "next", "--stage", "plan", "--runner", "laptop", "--item", "I2", "--json")
	if deps, _ := decodeBrief(t, out)["item"]["dependencies"].([]any); len(deps) != 1 {
		t.Fatal(out)
	}
	requireServedBrief(e, out)
}

func TestPlanningFlagUsageAndDirectProposal(t *testing.T) {
	e := clienv.NewEnv(t)
	seedPlanning(e)
	for _, flags := range [][]string{{"--stage", "plan", "--slice", "I1.1"}, {"--item", "I1"}, {"--stage", "unknown"}} {
		out, code := e.Run("planner", append([]string{"next", "--runner", "laptop"}, flags...)...)
		if code != 2 {
			t.Fatal(flags, code, out)
		}
	}
	e.OK("planner", "next", "--runner", "laptop", "--stage", "plan")
	file := e.File("plan.json", []flow.SliceSpec{{Title: "Export", Repo: "acme/app"}})
	for _, test := range []struct {
		item, path string
		flags      []string
		code       int
		message    string
	}{{"I2", file, nil, 1, "not I2"}, {"I1", file, []string{"--approver", "pat"}, 2, "--run cannot be combined"}, {"I1", filepath.Join(e.Dir, "missing.json"), nil, 1, "no such file"}} {
		out, code := e.Run("planner", append([]string{"plan", "propose", test.item, "--run", "R1", "--slices", test.path}, test.flags...)...)
		if code != test.code || !strings.Contains(out, test.message) {
			t.Fatal(code, out)
		}
	}
	e.OK("planner", "plan", "propose", "I1", "--run", "R1", "--slices", file)
	if item := e.Board().Items[0]; item.ProposalRun != "R1" || item.Approver != "pat" {
		t.Fatal(item)
	}
}

func TestPlanningRunAskAndNonzeroExit(t *testing.T) {
	t.Run("ask", func(t *testing.T) {
		e := clienv.NewEnv(t)
		seedPlanning(e)
		server := httptest.NewServer(e.HTTP.Transport.(clienv.HandlerTransport).Handler)
		defer server.Close()
		var out bytes.Buffer
		args := append([]string{"--server", server.URL, "--as", "planner", "run", "--stage", "plan", "--runner", "laptop", "--"}, clitest.Helper(t, "ask", "Which format?")...)
		if code := cli.RunWithHTTP(context.Background(), args, &out, &out, server.Client()); code != 0 {
			t.Fatal(code, out.String())
		}
		board := e.Board()
		if len(board.PlanRuns) != 0 || len(board.Flags) != 1 || board.Flags[0].Ask != flow.AskAnswer || board.Flags[0].Subject.ID != "I1" {
			t.Fatal(board)
		}
	})
	t.Run("nonzero", func(t *testing.T) {
		e := clienv.NewEnv(t)
		seedPlanning(e)
		out, code := e.Run("planner", append([]string{"run", "--stage", "plan", "--runner", "laptop", "--"}, clitest.Helper(t, "plan", `[{"title":"Export","repo":"acme/app"}]`, "exit", "7")...)...)
		if board := e.Board(); code != 7 || len(board.PlanRuns) != 0 || len(board.Items[0].Proposal) != 0 || board.Items[0].PlanResume != flow.ResumeDropped {
			t.Fatal(code, out, board)
		}
	})
}

func TestRunPlanningRepoRefusalAndRemoteEmpty(t *testing.T) {
	t.Run("repo refusal", func(t *testing.T) {
		e := clienv.NewEnv(t)
		seedPlanning(e)
		e.OK("operator", "workstream", "set", "default", "--repos", "acme/app")
		out, code := e.Run("planner", append([]string{"run", "--stage", "plan", "--runner", "laptop", "--"}, clitest.Helper(t, "plan", `[{"title":"Export","repo":"acme/other"}]`)...)...)
		if board := e.Board(); code != 1 || !strings.Contains(out, "acme/other") || len(board.PlanRuns) != 0 || board.Items[0].PlanResume != flow.ResumeDropped {
			t.Fatal(code, out, board)
		}
	})
	t.Run("remote empty", func(t *testing.T) {
		e := clienv.NewEnv(t)
		seedPlanning(e)
		writeRemote(e, "state", "succeeded")
		out := e.OK("planner", append([]string{"run", "--stage", "plan", "--runner", "laptop", "--remote", "--poll", "10ms", "--"}, clitest.Helper(t, "remote-submit", e.Dir)...)...)
		if !strings.Contains(out, "no plan in $METRONOME_PLAN_FILE") || strings.Contains(out, "no branch") {
			t.Fatal(out)
		}
	})
}

func TestPlanningWorkstreamReposCLI(t *testing.T) {
	e := clienv.NewEnv(t)
	e.OK("pat", "workstream", "create", "example")
	e.OK("operator", "workstream", "set", "default", "--repos", "Acme/Web,acme/app,acme/web")
	text := e.OK("pat", "workstream", "list")
	lines := strings.Split(strings.TrimSpace(text), "\n")
	if len(lines) != 4 || !strings.HasPrefix(lines[1], "default") || !strings.HasPrefix(lines[2], "example") || lines[3] != "default planning repos: acme/app, acme/web" {
		t.Fatal(text)
	}
	var views []flow.WorkstreamView
	if err := json.Unmarshal([]byte(e.OK("pat", "workstream", "list", "--json")), &views); err != nil || !reflect.DeepEqual(views[0].Repos, []string{"acme/app", "acme/web"}) {
		t.Fatal(views, err)
	}
	e.OK("operator", "workstream", "set", "default", "--repos", "")
	if text := e.OK("pat", "workstream", "list"); strings.Contains(text, "planning repos:") {
		t.Fatal(text)
	}
}
