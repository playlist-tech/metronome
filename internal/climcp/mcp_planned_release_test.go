package climcp_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func plannedReleaseRollout() map[string]any {
	return map[string]any{"flag": "csv-export", "old_path": "export/legacy.go", "rollback": "turn csv-export off",
		"steps": []map[string]any{{"audience": "everyone", "health_check": "export errors", "observe": "1h"}}}
}

func TestMCPPlannedReleaseReadTools(t *testing.T) {
	env, engine := clienv.NewWriteEnv(t)
	clienv.SeedRelease(env)
	clienv.MustDispatch(t)(engine.CreatePlannedRelease(t.Context(), "pat", "", flow.CreateReleaseRequest{Workstream: "default", Items: []string{"I1"},
		ReleaseSpec: flow.ReleaseSpec{Name: "Usage export", Owner: "pat", Hypothesis: "CSV downloads replace export requests."}}))
	peer := clienv.StartMCP(t, env.Deps(), clienv.MCPArgs("pat")...)
	tools, err := peer.Session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools.Tools {
		if (tool.Name == "list_planned_releases" || tool.Name == "get_planned_release") && (tool.Annotations == nil || !tool.Annotations.ReadOnlyHint) {
			t.Errorf("%s is not annotated read-only", tool.Name)
		}
	}
	var listed struct {
		Releases []flow.PlannedRelease `json:"releases"`
	}
	peer.OK("list_planned_releases", map[string]any{"workstream": "default"}, &listed)
	if len(listed.Releases) != 1 || listed.Releases[0].ID != "REL1" || listed.Releases[0].Members[0].ItemID != "I1" {
		t.Fatalf("listed = %+v", listed)
	}
	if text := peer.OK("list_planned_releases", map[string]any{"workstream": "other"}, nil); text != `{"releases":[]}` {
		t.Fatal(text)
	}
	peer.Fails("list_planned_releases", map[string]any{"workstream": "bad/name"}, "invalid workstream name")
	var release flow.PlannedRelease
	peer.OK("get_planned_release", map[string]any{"release_id": "REL1"}, &release)
	if release.Name != "Usage export" || release.Status != flow.PlannedReleasePlanned {
		t.Fatalf("release = %+v", release)
	}
	peer.Fails("get_planned_release", map[string]any{"release_id": "REL9"}, `unknown release "REL9"`)
	peer.Fails("get_planned_release", map[string]any{"release_id": ".."}, "release_id must be a valid ID")
}

func TestMCPPlannedReleaseWriteLifecycle(t *testing.T) {
	clock := clienv.NewRunClockAt(time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC))
	env, engine := clienv.NewWriteEnvAt(t, clock.Now)
	clienv.SeedRelease(env)
	var message string
	note := "hypothesis held"
	peer := clienv.StartMCPWith(t, env.Deps(), clienv.ConfirmingClient(t, func(req *mcp.ElicitRequest) { message = req.Params.Message }, func() *mcp.ElicitResult {
		return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"confirm": true, "note": note}}
	}), clienv.MCPArgs("pat", "--write")...)
	release := func() flow.PlannedRelease {
		t.Helper()
		var r flow.PlannedRelease
		peer.OK("get_planned_release", map[string]any{"release_id": "REL1"}, &r)
		return r
	}

	var created struct {
		Status    string `json:"status"`
		ReleaseID string `json:"release_id"`
	}
	peer.OK("create_planned_release", map[string]any{"workstream": "default", "items": []string{"I1"}, "name": "Usage export", "owner": "pat",
		"hypothesis": "CSV downloads replace export requests.", "rollout": plannedReleaseRollout()}, &created)
	if created.Status != "release_created" || created.ReleaseID != "REL1" {
		t.Fatalf("created = %+v", created)
	}
	for _, want := range []string{"Create a planned release in workstream default?", `Name: "Usage export"`, `Rollout flag: "csv-export"`, `Step 1: audience "everyone"`, `Member: I1 "Export"`} {
		if !strings.Contains(message, want) {
			t.Fatalf("create confirmation lacks %q:\n%s", want, message)
		}
	}

	clienv.MustDispatch(t)(engine.Tick(t.Context()))
	clock.Advance(2 * time.Hour)
	clienv.MustDispatch(t)(engine.Tick(t.Context()))
	if r := release(); r.Phase != flow.RolloutChecking {
		t.Fatalf("release = %+v", r)
	}
	peer.OK("report_rollout_step", map[string]any{"release_id": "REL1", "step": 1, "outcome": "failed", "reason": "error rate doubled"}, nil)
	if !strings.Contains(message, "Report rollout step 1 as failed?") || !strings.Contains(message, `Reason: "error rate doubled"`) || !strings.Contains(message, "pauses the step") {
		t.Fatal(message)
	}
	if r := release(); r.Phase != flow.RolloutPaused {
		t.Fatalf("release = %+v", r)
	}
	before := engine.LastSeq()
	peer.Fails("advance_rollout", map[string]any{"release_id": "REL1", "step": 2}, "release REL1 is not waiting for a person to advance it")
	if engine.LastSeq() != before {
		t.Fatal("a refused advance changed state")
	}
	peer.OK("resume_rollout", map[string]any{"release_id": "REL1", "step": 1}, nil)
	if !strings.Contains(message, "Resume the paused rollout and observe step 1 again?") || !strings.Contains(message, "Status: rolling_out (paused)") {
		t.Fatal(message)
	}
	clock.Advance(2 * time.Hour)
	clienv.MustDispatch(t)(engine.Tick(t.Context()))
	peer.OK("report_rollout_step", map[string]any{"release_id": "REL1", "step": 1, "outcome": "passed", "summary": "errors flat", "evidence": "https://example.com/dash/1"}, nil)
	if r := release(); r.Status != flow.PlannedReleaseRolledOut {
		t.Fatalf("release = %+v", r)
	}

	stranger := clienv.StartMCPWith(t, env.Deps(), clienv.ConfirmingClient(t, nil, nil), clienv.MCPArgs("sam", "--write")...)
	before = engine.LastSeq()
	stranger.Fails("sign_off_planned_release", map[string]any{"release_id": "REL1"})
	if engine.LastSeq() != before || release().Status != flow.PlannedReleaseRolledOut {
		t.Fatal("a refused sign-off changed state")
	}

	var signed struct {
		Status    string `json:"status"`
		ReleaseID string `json:"release_id"`
	}
	peer.OK("sign_off_planned_release", map[string]any{"release_id": "REL1", "link": "https://example.com/report/1"}, &signed)
	if !strings.Contains(message, "Sign off planned release REL1?") || !strings.Contains(message, `Link: "https://example.com/report/1"`) || signed.Status != "signed_off" {
		t.Fatalf("%s\n%+v", message, signed)
	}
	if r := release(); r.Status != flow.PlannedReleaseDone || r.SignedOffBy != "pat" || r.SignoffNote != note || r.SignoffLink != "https://example.com/report/1" {
		t.Fatalf("release = %+v", r)
	}
	if item := env.Board().Items[0]; item.Status != flow.ItemDone {
		t.Fatalf("item = %+v", item)
	}
}

func TestMCPPlannedReleaseJoinAndPropose(t *testing.T) {
	env, engine := clienv.NewWriteEnv(t)
	env.OK("pat", "backlog", "sync", env.File("items.json", map[string]any{"items": []flow.BacklogItem{
		{Ref: "ACME-1", Title: "Export", Owner: "pat"}, {Ref: "ACME-2", Title: "Import", Owner: "pat"}, {Ref: "ACME-3", Title: "Report", Owner: "pat"},
	}}))
	clienv.MustDispatch(t)(engine.CreatePlannedRelease(t.Context(), "pat", "", flow.CreateReleaseRequest{Workstream: "default", Items: []string{"I1"},
		ReleaseSpec: flow.ReleaseSpec{Name: "Usage export", Owner: "pat", Hypothesis: "CSV downloads replace export requests."}}))
	env.OK("pat", "plan", "start", "I3")
	var message string
	peer := clienv.StartMCPWith(t, env.Deps(), clienv.ConfirmingClient(t, func(req *mcp.ElicitRequest) { message = req.Params.Message }, nil), clienv.MCPArgs("pat", "--write")...)

	var joined struct {
		Status string `json:"status"`
	}
	peer.OK("join_planned_release", map[string]any{"release_id": "REL1", "item_id": "I2"}, &joined)
	if joined.Status != "release_joined" || !strings.Contains(message, `Add item I2 "Import" (ready) to this planned release?`) || !strings.Contains(message, `Release REL1: "Usage export"`) {
		t.Fatalf("%s\n%+v", message, joined)
	}

	before := engine.LastSeq()
	peer.Fails("propose_release", map[string]any{"item_id": "I3"}, "give exactly one of release or new")
	peer.Fails("propose_release", map[string]any{"item_id": "I2", "release": "REL1"}, "a plan tags its release while it is planning")
	if engine.LastSeq() != before {
		t.Fatal("a refused proposal changed state")
	}
	var proposed struct {
		Status string `json:"status"`
	}
	peer.OK("propose_release", map[string]any{"item_id": "I3", "new": map[string]any{"name": "Reports", "owner": "pat", "hypothesis": "Reports replace exports.", "rollout": plannedReleaseRollout()}, "slices": []int{1}}, &proposed)
	if proposed.Status != "release_proposed" || !strings.Contains(message, "New release, created when the plan is approved:") || !strings.Contains(message, "Plan positions: [1]") {
		t.Fatalf("%s\n%+v", message, proposed)
	}
	for _, item := range env.Board().Items {
		if item.ID == "I3" && (item.ProposedRelease == nil || item.ProposedRelease.New == nil || item.ProposedRelease.New.Name != "Reports") {
			t.Fatalf("I3 = %+v", item.ProposedRelease)
		}
	}
}

func TestMCPPlannedReleaseWritesNeedConfirmationAndScope(t *testing.T) {
	env, engine := clienv.NewWriteEnv(t)
	clienv.SeedRelease(env)
	clienv.MustDispatch(t)(engine.CreatePlannedRelease(t.Context(), "pat", "", flow.CreateReleaseRequest{Workstream: "default", Items: []string{"I1"},
		ReleaseSpec: flow.ReleaseSpec{Name: "Usage export", Owner: "pat", Hypothesis: "CSV downloads replace export requests."}}))
	writes := map[string]map[string]any{
		"create_planned_release":   {"workstream": "default", "items": []string{"I1"}, "name": "x", "owner": "pat", "hypothesis": "h"},
		"join_planned_release":     {"release_id": "REL1", "item_id": "I1"},
		"report_rollout_step":      {"release_id": "REL1", "step": 1, "outcome": "failed", "reason": "r"},
		"advance_rollout":          {"release_id": "REL1", "step": 2},
		"resume_rollout":           {"release_id": "REL1", "step": 1},
		"sign_off_planned_release": {"release_id": "REL1"},
		"propose_release":          {"item_id": "I1", "release": "REL1"},
	}
	before := engine.LastSeq()
	noForm := clienv.StartMCP(t, env.Deps(), clienv.MCPArgs("pat", "--write")...)
	for name, args := range writes {
		noForm.Fails(name, args, "cannot ask you to confirm")
	}
	declined := clienv.StartMCPWith(t, env.Deps(), clienv.ConfirmingClient(t, nil, func() *mcp.ElicitResult { return &mcp.ElicitResult{Action: "decline"} }), clienv.MCPArgs("pat", "--write")...)
	if text := declined.OK("sign_off_planned_release", writes["sign_off_planned_release"], nil); !strings.Contains(text, "declined") {
		t.Fatal(text)
	}
	if engine.LastSeq() != before {
		t.Fatal("an unconfirmed planned-release write changed state")
	}
	readOnly := clienv.StartMCP(t, env.Deps(), clienv.MCPArgs("pat")...)
	tools, err := readOnly.Session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools.Tools {
		if _, write := writes[tool.Name]; write {
			t.Errorf("%s is listed without --write", tool.Name)
		}
	}
	writeTools, err := noForm.Session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	descriptions := map[string]string{}
	for _, tool := range writeTools.Tools {
		descriptions[tool.Name] = tool.Description
		if _, write := writes[tool.Name]; write && (tool.Annotations == nil || tool.Annotations.DestructiveHint == nil || !*tool.Annotations.DestructiveHint) {
			t.Errorf("%s must advertise destructiveHint: true", tool.Name)
		}
	}
	if !strings.Contains(descriptions["sign_off_planned_release"], "by release ID") || !strings.Contains(descriptions["sign_off_planned_release"], "not sign_off_release") ||
		!strings.Contains(descriptions["sign_off_release"], "open ask") {
		t.Fatalf("sign-off descriptions are not distinct: %s", mustJSON(t, descriptions))
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
