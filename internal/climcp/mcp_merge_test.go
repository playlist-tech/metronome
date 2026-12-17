package climcp_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMCPMergePinsLiveDetails(t *testing.T) {
	for _, version := range []string{"2025-11-25", ""} {
		for _, test := range []struct{ name, fixture, from, to string }{
			{"base", "pr_view", `"trunk"`, `"release/v1"`},
			{"method", "graphql_merge_flags", `"mergeCommitAllowed":true`, `"mergeCommitAllowed":false`},
			{"title", "pr_view", `"Export records"`, `"Other change"`},
			{"head", "pr_view", clienv.MCPMergeHead, strings.Repeat("c", 40)},
			{"review", "review_activity", `"APPROVED"`, `"CHANGES_REQUESTED"`},
			{"checks", "graphql_required_checks", `"SUCCESS"`, `"FAILURE"`},
			{"new required context", "rules_branches", `[[]]`, `[[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"Security"}]}}]]`},
		} {
			t.Run(version+"/"+test.name, func(t *testing.T) {
				scenario := clienv.WriteFixture(t, "merge_pr")
				before := scenario.Engine.LastSeq()
				var confirmed atomic.Bool
				peer := clienv.StartMCPWith(t, scenario.Env.Deps(), clienv.MCPClientOptions{Version: version,
					Elicit: func(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
						if err := scenario.Fake.Replace(test.fixture, test.from, test.to); err != nil {
							return nil, err
						}
						confirmed.Store(true)
						return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"confirm": true}}, nil
					}}, clienv.MCPArgs("pat", "--write")...)
				out, err := peer.Session.CallTool(t.Context(), &mcp.CallToolParams{Name: "merge_pr", Arguments: scenario.Args})
				clienv.AssertToolError(t, out, err, "conflict", 409)
				if !confirmed.Load() {
					t.Fatal("preview did not reach confirmation")
				}
				assertNoWrite(t, scenario, before)
				if test.name == "base" && !strings.Contains(scenario.Fake.Log(t), "<repos/acme/app/rules/branches/release%2Fv1>") {
					t.Fatal("base branch was not escaped")
				}
			})
		}
	}
}

func TestMCPMergeEnvironment(t *testing.T) {
	for _, host := range []string{"", "github.example.com"} {
		t.Run("host="+host, func(t *testing.T) {
			scenario := clienv.WriteFixture(t, "merge_pr")
			t.Setenv("GH_HOST", host)
			if host == "" {
				host = "github.com"
			}
			keys := []string{"GH_TOKEN", "GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN", "METRONOME_GITHUB_APP_ID", "METRONOME_SERVER_EXAMPLE", "METRONOME_TOKEN"}
			for _, key := range keys {
				t.Setenv(key, "secret-for-"+key)
			}
			args := clienv.MCPArgs("pat", "--write")
			args[1] = "http://127.0.0.1"
			before := scenario.Engine.LastSeq()
			peer := clienv.StartMCPWith(t, scenario.Env.Deps(), clienv.MCPClientOptions{Elicit: clienv.AcceptMCP}, args...)
			var output map[string]any
			peer.OK("merge_pr", scenario.Args, &output)
			assertConfirmedWrite(t, scenario, "merge_pr", before, output)
			for _, line := range strings.Split(strings.TrimSpace(scenario.Fake.Log(t)), "\n") {
				if strings.Contains(line, "hostile.example.com") || (!strings.Contains(line, "<--hostname>|<"+host+">") && !strings.Contains(line, "<--repo>|<"+host+"/acme/app>")) {
					t.Fatalf("gh invocation has an unpinned host: %s", line)
				}
			}
			data, err := os.ReadFile(filepath.Join(scenario.Fake.Dir, "child-env"))
			if err != nil {
				t.Fatal(err)
			}
			environment := string(data)
			for _, key := range keys {
				if strings.Contains(environment, key+"=") || strings.Contains(environment, "secret-for-"+key) {
					t.Errorf("gh received %s", key)
				}
			}
			if strings.Contains(environment, "\nMETRONOME_") || strings.HasPrefix(environment, "METRONOME_") || !strings.Contains(environment, "GH_HOST="+host+"\n") || !strings.Contains(environment, "PATH=") || !strings.Contains(environment, "HOME=") {
				t.Fatal("gh environment does not preserve cached-login setup or contains Metronome variables")
			}
		})
	}
}

func TestMCPMergePinsTrackerApproval(t *testing.T) {
	for _, test := range []struct {
		name   string
		drift  bool
		mutate func(*api.Board)
	}{
		{"recorded approval mismatch", false, func(board *api.Board) { board.Slices[0].PR.ApprovedSHA = strings.Repeat("a", 40) }},
		{"held despite an open ask", false, func(board *api.Board) { board.Slices[0].MergeHold = &flow.MergeHold{WaitsOnPR: 6} }},
		{"recorded target changed", true, func(board *api.Board) { board.Slices[0].PR.Number++ }},
		{"required AI policy changed", true, func(board *api.Board) { board.Workstreams[0].Review.RequiredAIReviewers = []string{"review-bot"} }},
		{"required AI alias policy changed", true, func(board *api.Board) { board.Workstreams[0].Review.AIReviewerAliases = nil }},
		{"delegate removed", true, func(board *api.Board) { board.Workstreams[0].Merge.Approvers = nil }},
		{"auto tier removed", true, func(board *api.Board) { board.Workstreams[0].Merge.AutoTiers = nil }},
		{"confirmation withdrawn", true, func(board *api.Board) { board.Items[0].PlanConfirmedTier = false }},
	} {
		t.Run(test.name, func(t *testing.T) {
			scenario := clienv.WriteFixture(t, "merge_pr")
			board := scenario.Env.Board()
			board.Items[0].PlanConfirmedTier = true
			board.Workstreams[0].Merge.AutoTiers = []int{board.Items[0].ConfirmedTier}
			board.Workstreams[0].Merge.Approvers = []string{"team"}
			aliased := test.name == "required AI alias policy changed"
			if aliased {
				board.Workstreams[0].Review.RequiredAIReviewers = []string{"acme-reviewer"}
				board.Workstreams[0].Review.AIReviewerAliases = map[string][]string{"acme-reviewer": {"reviewer-bot"}}
				if err := scenario.Fake.Replace("review_activity", `"submittedAt": "2026-12-01T16:43:39Z"`, `"submittedAt": "2026-12-01T16:43:39Z"}, {"id": "PRR_ai", "author": {"login": "reviewer-bot", "__typename": "Bot"}, "commit": {"oid": "`+clienv.MCPMergeHead+`"}, "state": "COMMENTED", "submittedAt": "2026-12-01T16:44:00Z"`); err != nil {
					t.Fatal(err)
				}
			}
			original, err := json.Marshal(board)
			if err != nil {
				t.Fatal(err)
			}
			test.mutate(&board)
			altered, err := json.Marshal(board)
			if err != nil {
				t.Fatal(err)
			}
			var changed atomic.Bool
			changed.Store(!test.drift)
			underlying := api.Handler(scenario.Engine)
			deps := scenario.Env.Deps()
			deps.HTTP = &http.Client{Transport: clienv.HandlerTransport{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/v1/board" {
					underlying.ServeHTTP(w, r)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				if changed.Load() {
					_, _ = w.Write(altered)
				} else {
					_, _ = w.Write(original)
				}
			})}}
			before := scenario.Engine.LastSeq()
			peer := clienv.StartMCPWith(t, deps, clienv.MCPClientOptions{Elicit: func(ctx context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
				changed.Store(true)
				return clienv.AcceptMCP(ctx, req)
			}}, clienv.MCPArgs("pat", "--write")...)
			out, err := peer.Session.CallTool(t.Context(), &mcp.CallToolParams{Name: "merge_pr", Arguments: scenario.Args})
			if aliased && !changed.Load() {
				t.Fatal("preview did not reach confirmation")
			}
			if test.drift {
				clienv.AssertToolError(t, out, err, "conflict", 409)
			} else if err == nil && !out.IsError {
				t.Fatal("unexpected merge")
			}
			if strings.Contains(scenario.Fake.Log(t), "<-X>|<PUT>") {
				t.Fatal("policy drift called MergePR")
			}
			assertNoWrite(t, scenario, before)
			if !test.drift && scenario.Fake.Log(t) != "" {
				t.Fatal("unapproved recorded head accessed GitHub")
			}
		})
	}
}

func TestMCPMergeAskRefusals(t *testing.T) {
	for _, test := range []string{"other owner", "closed", "passed head"} {
		t.Run(test, func(t *testing.T) {
			scenario := clienv.WriteFixture(t, "merge_pr")
			actor := "pat"
			switch test {
			case "other owner":
				actor = "sam"
			case "closed":
				client := api.Client{BaseURL: scenario.Env.ServerURL(), HTTP: scenario.Env.HTTP, Actor: "github"}
				if err := client.Post(t.Context(), "/v1/github/merge-ready", "", api.GitHubRequest{SliceID: "I1.1", Repo: "acme/app", Number: 7, HeadSHA: clienv.MCPMergeHead}, nil); err != nil {
					t.Fatal(err)
				}
			case "passed head":
				scenario.Args["head_sha"] = strings.Repeat("c", 40)
			}
			before := scenario.Engine.LastSeq()
			peer := clienv.StartMCPWith(t, scenario.Env.Deps(), clienv.MCPClientOptions{Elicit: clienv.AcceptMCP}, clienv.MCPArgs(actor, "--write")...)
			peer.Fails("merge_pr", scenario.Args)
			assertNoWrite(t, scenario, before)
			if scenario.Fake.Log(t) != "" {
				t.Fatal("ineligible merge accessed GitHub")
			}
		})
	}
	for _, event := range []string{"merge-hold", "merge-ready"} {
		for _, phase := range []string{"prepare", "confirm"} {
			t.Run(event+"/"+phase, func(t *testing.T) {
				scenario, request := mergeHoldWriteFixture(t)
				client := api.Client{BaseURL: scenario.Env.ServerURL(), HTTP: scenario.Env.HTTP, Actor: "github"}
				withdraw := func(ctx context.Context) error {
					return client.Post(ctx, "/v1/github/"+event, "withdraw-ask", request, nil)
				}
				var before int64
				var logs string
				if phase == "prepare" {
					if err := withdraw(t.Context()); err != nil {
						t.Fatal(err)
					}
					before = scenario.Engine.LastSeq()
				}
				peer := clienv.StartMCPWith(t, scenario.Env.Deps(), clienv.MCPClientOptions{Elicit: func(ctx context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
					if phase != "confirm" {
						t.Error("withdrawn ask should not reach confirmation")
						return nil, fmt.Errorf("unexpected confirmation")
					}
					if err := withdraw(ctx); err != nil {
						t.Errorf("withdraw during confirmation: %v", err)
						return nil, err
					}
					before, logs = scenario.Engine.LastSeq(), scenario.Fake.Log(t)
					return clienv.AcceptMCP(ctx, req)
				}}, clienv.MCPArgs("pat", "--write")...)
				peer.Fails("merge_pr", scenario.Args)
				if before == 0 || (phase == "confirm" && logs == "") {
					t.Fatal("did not exercise withdrawal at the requested phase")
				}
				assertNoWrite(t, scenario, before)
				if scenario.Fake.Log(t) != logs {
					t.Fatal("withdrawn merge ask accessed GitHub")
				}
			})
		}
	}
}

func mergeHoldWriteFixture(t *testing.T) (clienv.WriteScenario, api.GitHubRequest) {
	t.Helper()
	env, eng := clienv.NewWriteEnv(t)
	ctx := t.Context()
	check := func(result flow.Result, err error) { t.Helper(); clienv.MustWrite(t, result, err) }
	for index, number := range []int{6, 7} {
		item := fmt.Sprintf("I%d", index+1)
		id := item + ".1"
		check(eng.SyncBacklog(ctx, "pat", "", "", []flow.BacklogItem{{Ref: "ACME-" + item, Title: item, Owner: "pat",
			Slices: []flow.SliceSpec{{Title: item, Repo: "acme/app", Approvers: []string{"rev"}}}}}))
		check(eng.StartPlan(ctx, "pat", "", "", item))
		check(eng.ApprovePlan(ctx, "pat", "", item, nil))
		check(eng.Claim(ctx, "runner", "", "runner", "", id))
		check(eng.Submit(ctx, "runner", "", fmt.Sprintf("R%d", index+1), "feature-"+item))
		check(eng.PROpened(ctx, "github", "", id, "acme/app", number, clienv.MCPMergeHead))
		check(eng.ChecksCompleted(ctx, "github", "", id, clienv.MCPMergeHead, true))
		check(eng.ReadyForReview(ctx, "github", "", id))
	}
	on := true
	check(eng.SetMergeSettings(ctx, "operator", "", "default", flow.PartialMergeSettings{LandOlderFirst: &on}))
	check(eng.PRApproved(ctx, "github", "", "I2.1", clienv.MCPMergeHead, "rev"))
	check(eng.MergeReadiness(ctx, "github", "seed-merge-ask", "I2.1", "acme/app", 7, clienv.MCPMergeHead, "", true, ""))
	flags := env.Board().Flags
	if len(flags) != 1 || flags[0].Ask != flow.AskMerge {
		t.Fatalf("no open merge ask: %+v", flags)
	}
	ask := flags[0].ID
	return clienv.WriteScenario{Env: env, Engine: eng, Fake: clienv.SetupFakeMergeGH(t), Target: ask, Args: map[string]any{"ask_id": ask}},
		api.GitHubRequest{SliceID: "I2.1", Repo: "acme/app", Number: 7, HeadSHA: clienv.MCPMergeHead, WaitsOnSlice: "I1.1", WaitsOnPR: 6, AfterAskID: ask}
}

func TestMergeHoldBoardAndReleaseCLI(t *testing.T) {
	scenario, request := mergeHoldWriteFixture(t)
	client := api.Client{BaseURL: scenario.Env.ServerURL(), HTTP: scenario.Env.HTTP, Actor: "github"}
	if err := client.Post(t.Context(), "/v1/github/merge-hold", "publish-hold", request, nil); err != nil {
		t.Fatal(err)
	}
	output := scenario.Env.OK("pat", "board")
	if !strings.Contains(output, "merge held: waits on #6") || strings.Contains(output, "ready to merge") {
		t.Fatal(output)
	}
	if output, code := scenario.Env.Run("pat", "merge-hold", "release", "I2.1"); code == 0 {
		t.Fatalf("non-manager released hold: %s", output)
	}
	t.Setenv("METRONOME_TOKEN", "operator-token")
	t.Setenv("METRONOME_RUN_TOKEN", "mrt_inherited")
	scenario.Env.URL = "https://metronome.test"
	transport := scenario.Env.HTTP.Transport
	scenario.Env.HTTP.Transport = clienv.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/v1/slices/I2.1/merge-hold/release" && req.Header.Get("Authorization") != "Bearer operator-token" {
			t.Fatal("release did not use operator credentials")
		}
		return transport.RoundTrip(req)
	})
	scenario.Env.OK("operator", "merge-hold", "release", "I2.1")
	board := scenario.Env.OK("operator", "board", "--json")
	if strings.Contains(board, `"merge_hold"`) || strings.Contains(board, "MergeHoldBypassHead") {
		t.Fatal(board)
	}
}

func TestMCPMergeClassicProtection(t *testing.T) {
	for _, test := range []struct {
		name, setting, switchTo, refusal string
		reads, merges, unprotected       bool
	}{
		{name: "evaluate merges", setting: "evaluate", reads: true, merges: true},
		{name: "refuse never reads protection", setting: "refuse", refusal: "classic branch protection is enabled; use GitHub"},
		{name: "built-in refuse never reads protection", refusal: "classic branch protection is enabled; use GitHub"},
		{name: "switch to refuse before confirm", setting: "evaluate", switchTo: "refuse", reads: true, refusal: "cannot apply the confirmed action: merge refused: classic branch protection is enabled"},
		{name: "switch to evaluate before confirm", setting: "refuse", switchTo: "evaluate", unprotected: true, refusal: "the confirmed details changed"},
	} {
		t.Run(test.name, func(t *testing.T) {
			scenario := clienv.WriteFixture(t, "merge_pr")
			if test.setting != "" {
				scenario.Env.OK("operator", "workstream", "set", "default", "--classic-protection", test.setting)
			}
			if !test.unprotected {
				if err := scenario.Fake.Replace("branches", "false", "true"); err != nil {
					t.Fatal(err)
				}
			}
			confirmed := false
			peer := clienv.StartMCPWith(t, scenario.Env.Deps(), clienv.MCPClientOptions{Elicit: func(ctx context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
				confirmed = true
				if test.switchTo != "" {
					scenario.Env.OK("operator", "workstream", "set", "default", "--classic-protection", test.switchTo)
				}
				return clienv.AcceptMCP(ctx, req)
			}}, clienv.MCPArgs("pat", "--write")...)
			out, err := peer.Session.CallTool(t.Context(), &mcp.CallToolParams{Name: "merge_pr", Arguments: scenario.Args})
			text, _ := json.Marshal(out)
			switch {
			case test.switchTo != "":
				clienv.AssertToolError(t, out, err, "conflict", 409)
				if !confirmed || !strings.Contains(string(text), test.refusal) {
					t.Fatal(string(text))
				}
			case test.refusal != "":
				if err != nil || !out.IsError || !strings.Contains(string(text), test.refusal) {
					t.Fatal(string(text), err)
				}
			case err != nil || out.IsError:
				t.Fatal(string(text), err)
			}
			log := scenario.Fake.Log(t)
			if strings.Contains(log, "/protection>") != test.reads || strings.Contains(log, "<-X>|<PUT>") != test.merges {
				t.Fatal(log)
			}
		})
	}
}

func TestMCPMergeUnknownOutcome(t *testing.T) {
	scenario := clienv.WriteFixture(t, "merge_pr")
	if err := os.Remove(filepath.Join(scenario.Fake.Dir, "merge_put.json")); err != nil {
		t.Fatal(err)
	}
	peer := clienv.StartMCPWith(t, scenario.Env.Deps(), clienv.MCPClientOptions{Elicit: clienv.AcceptMCP}, clienv.MCPArgs("pat", "--write")...)
	peer.Fails("merge_pr", scenario.Args, "outcome unknown", "check the PR")
	if count := strings.Count(scenario.Fake.Log(t), "<-X>|<PUT>"); count != 1 {
		t.Fatalf("want a single PUT, got %d", count)
	}
}

func TestMCPMergeUsesLiveDelegatePolicy(t *testing.T) {
	for _, test := range []struct {
		name                                     string
		recordedKind                             string
		required                                 int
		listed, auto, confirmed, person, allowed bool
		aliasReview                              bool
	}{
		{name: "eligible delegate", listed: true, auto: true, confirmed: true, allowed: true},
		{name: "unlisted bot", auto: true, confirmed: true},
		{name: "recorded human cannot replace live person", auto: true, confirmed: true, recordedKind: "human"},
		{name: "recorded human delegate cannot meet required people count", listed: true, auto: true, confirmed: true, recordedKind: "human", required: 1},
		{name: "non auto delegate", listed: true, confirmed: true},
		{name: "unconfirmed delegate", listed: true, auto: true},
		{name: "live human with unverified recorded kind", person: true, allowed: true},
		{name: "alias review meets required AI reviewer", person: true, allowed: true, aliasReview: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			scenario := clienv.WriteFixture(t, "merge_pr")
			board := scenario.Env.Board()
			tiers, logins := []int{}, []string{}
			if test.auto {
				tiers = []int{board.Items[0].ConfirmedTier}
			}
			if test.listed {
				logins = []string{"rev"}
			}
			result, err := scenario.Engine.SetMergeSettings(t.Context(), "operator", "", "default", flow.PartialMergeSettings{AutoTiers: &tiers, Approvers: &logins})
			clienv.MustWrite(t, result, err)
			scenario.Engine.View(func(s *flow.State) {
				s.Items[board.Items[0].ID].PlanConfirmedTier = test.confirmed
				s.Slices[board.Slices[0].ID].PR.ApprovedKind = test.recordedKind
			})
			if test.required > 0 {
				rules := fmt.Sprintf(`[[{"type":"pull_request","parameters":{"required_approving_review_count":%d}}]]`, test.required)
				if err := scenario.Fake.Replace("rules_branches", "[[]]", rules); err != nil {
					t.Fatal(err)
				}
			}
			if test.aliasReview {
				review := flow.PartialReviewSettings{RequiredAIReviewers: &[]string{"acme-reviewer"}, AIReviewerAliases: &map[string][]string{"acme-reviewer": {"reviewer-bot"}}}
				result, err := scenario.Engine.SetReviewSettings(t.Context(), "operator", "", "default", review)
				clienv.MustWrite(t, result, err)
				if err := scenario.Fake.Replace("review_activity", `"submittedAt": "2026-12-01T16:43:39Z"`, `"submittedAt": "2026-12-01T16:43:39Z"}, {"id": "PRR_ai", "author": {"login": "reviewer-bot", "__typename": "Bot"}, "commit": {"oid": "`+clienv.MCPMergeHead+`"}, "state": "COMMENTED", "submittedAt": "2026-12-01T16:44:00Z"`); err != nil {
					t.Fatal(err)
				}
			}
			if !test.person {
				if err := scenario.Fake.Replace("review_activity", `"__typename": "User"`, `"__typename": "Bot"`); err != nil {
					t.Fatal(err)
				}
			}
			confirmed := false
			peer := clienv.StartMCPWith(t, scenario.Env.Deps(), clienv.MCPClientOptions{Elicit: func(ctx context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
				confirmed = true
				return clienv.AcceptMCP(ctx, req)
			}}, clienv.MCPArgs("pat", "--write")...)
			out, err := peer.Session.CallTool(t.Context(), &mcp.CallToolParams{Name: "merge_pr", Arguments: scenario.Args})
			if err != nil {
				t.Fatal(err)
			}
			if confirmed != test.allowed {
				t.Fatal("unexpected confirmation; refused review evidence must stop before commitMerge")
			}
			if out.IsError == test.allowed {
				t.Fatal(out)
			}
			wrote := strings.Contains(scenario.Fake.Log(t), "<-X>|<PUT>")
			if wrote != test.allowed {
				t.Fatal("unexpected merge write", scenario.Fake.Log(t))
			}
		})
	}
}
