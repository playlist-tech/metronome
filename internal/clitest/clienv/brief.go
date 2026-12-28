package clienv

import (
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
)

func DecodeBrief(t *testing.T, out string) map[string]map[string]any {
	t.Helper()
	decoder := json.NewDecoder(strings.NewReader(out))
	var sections map[string]json.RawMessage
	if err := decoder.Decode(&sections); err != nil {
		t.Fatal(err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		t.Fatalf("expected one JSON object, got %v", err)
	}
	brief := make(map[string]map[string]any)
	for key, raw := range sections {
		if key == "decisions" {
			var decisions []api.BriefDecision
			if err := json.Unmarshal(raw, &decisions); err != nil || decisions == nil {
				t.Fatalf("expected a decisions array, got %s (%v)", raw, err)
			}
			continue
		}
		if key == "decision_outcomes" {
			var outcomes []flow.DecisionOutcome
			if err := json.Unmarshal(raw, &outcomes); err != nil || outcomes == nil {
				t.Fatalf("expected a decision_outcomes array, got %s (%v)", raw, err)
			}
			continue
		}
		var section map[string]any
		if err := json.Unmarshal(raw, &section); err != nil {
			t.Fatal(err)
		}
		brief[key] = section
	}
	return brief
}

// RequireServedBrief checks that GET /v1/runs/{id}/brief returns the brief `next --json` printed, read with the
// wrapper's credentials and with each run token given.
func RequireServedBrief(e *Env, out string, tokens ...string) {
	e.T.Helper()
	var want map[string]any
	if err := json.Unmarshal([]byte(out), &want); err != nil {
		e.T.Fatal(err)
	}
	claim, _ := want["claim"].(map[string]any)
	runID, _ := claim["run_id"].(string)
	if runID == "" {
		e.T.Fatalf("brief has no run ID: %s", out)
	}
	client := e.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	for _, token := range append([]string{""}, tokens...) {
		req, err := http.NewRequestWithContext(e.T.Context(), http.MethodGet, e.ServerURL()+"/v1/runs/"+runID+"/brief", nil)
		if err != nil {
			e.T.Fatal(err)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		res, err := client.Do(req)
		if err != nil {
			e.T.Fatal(err)
		}
		data, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil || res.StatusCode != http.StatusOK {
			e.T.Fatalf("GET brief for %s: %d %s %v", runID, res.StatusCode, data, err)
		}
		var got map[string]any
		if err := json.Unmarshal(data, &got); err != nil || !reflect.DeepEqual(got, want) {
			e.T.Fatalf("served brief differs from next --json:\n%s\n%s", data, out)
		}
		if flow.HoldsRunToken(string(data)) {
			e.T.Fatal("served brief contains a run token")
		}
	}
}

// ClaimToken replays a claim with its request ID and returns the run token it issues.
func ClaimToken(e *Env, actor, path, requestID string, body any) string {
	e.T.Helper()
	client := &api.Client{BaseURL: e.ServerURL(), Actor: actor, HTTP: e.HTTP}
	var res flow.Result
	if err := client.Post(e.T.Context(), path, requestID, body, &res); err != nil || !res.Duplicate || res.RunToken == "" {
		e.T.Fatalf("claim replay: %+v %v", res, err)
	}
	return res.RunToken
}

func EmptyHistory() map[string]any {
	return map[string]any{"reason": "", "rework": false, "rework_reason": "", "failed_head": "", "changes_requested_by": "", "previous_run": "", "previous_remote_task": "", "give_up_reason": "", "act_next": "", "branch": "", "pr": nil, "asks": []any{}, "review_trigger": "", "rework_by": "", "review_comments": []any{}, "runner_notes": []any{}, "review_commands": []any{}, "review_commands_omitted": float64(0), "review_comments_omitted": float64(0), "review_comments_notice": "", "handoff": nil}
}

func SubmittedBrief(e *Env) map[string]any {
	e.T.Helper()
	e.OK("laptop", "next", "--runner", "laptop")
	e.OK("laptop", "submit", "R1", "--branch", "metronome/I1.1")
	e.OK("github", "github", "pr-opened", "--slice", "I1.1", "--repo", "acme/app", "--number", "7", "--head", "abc123")
	want := EmptyHistory()
	want["previous_run"], want["branch"], want["rework"] = "R1", "metronome/I1.1", true
	want["pr"] = map[string]any{"repo": "acme/app", "number": float64(7), "head_sha": "abc123"}
	return want
}

const PlanIssueDetails = "Exports have two problems:\n\n- Rows lack headers.\n- Dates are ambiguous.\n\n## Proposal\nUse ISO dates and include headers.\n\n```json\n{\"date\":\"2026-01-01\"}\n```"

const PlanIssueBody = PlanIssueDetails + "\n\n## Acceptance criteria\n- CSV has headers\n- Dates use ISO format"

const NoLinkedIssues = `{"data":{"repository":{"issues":{"pageInfo":{"hasNextPage":false},"nodes":[]}}}}`

func RefineEnv(t *testing.T, items ...flow.BacklogItem) *Env {
	t.Helper()
	e := NewEnv(t)
	e.OK("operator", "workstream", "set", "default", "--stages", "refine,plan,execute,review,release")
	e.OK("pat", "backlog", "sync", e.File("refine-items.json", api.BacklogRequest{Items: items}))
	return e
}

func ReviewReworkEnv(t *testing.T) *Env {
	t.Helper()
	return ReviewReworkEnvWithOverflow(t, flow.ReviewOverflow{})
}

func ReviewReworkEnvWithOverflow(t *testing.T, overflow flow.ReviewOverflow) *Env {
	t.Helper()
	e := NewBriefEnv(t)
	SubmittedBrief(e)
	e.OK("github", "github", "checks", "--slice", "I1.1", "--head", "abc123", "--success")
	e.OK("github", "github", "ready-for-review", "--slice", "I1.1")
	client := api.Client{BaseURL: "http://metronome.test", Actor: "github", HTTP: e.HTTP}
	req := api.ReviewReworkRequest{SliceID: "I1.1", HeadSHA: "abc123", Trigger: "comments", Comments: []flow.ReviewComment{{Kind: "thread", ID: "T1", Author: "pat", Path: "app.go", Line: 7, URL: "https://example.com/review", Text: "line one\r\n\x1b[31mline two"}, {Kind: "conversation", ID: "C1", Author: "pat", Text: "line\roverwrite"}}}
	req.Overflow, req.OverflowOmitted = overflow.Entries, overflow.Omitted
	if err := client.Post(t.Context(), "/v1/github/review-rework", "", req, nil); err != nil {
		t.Fatal(err)
	}
	return e
}
