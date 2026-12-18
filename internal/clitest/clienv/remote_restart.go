package clienv

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
)

func RemoteRestartConfig(dir, origin, poll, resumable string, concurrency int, status []string) map[string]any {
	if status == nil {
		status = []string{"sh", "-ec", RestartStatus, "sh", dir}
	}
	payload, _ := json.Marshal(map[string]any{"task": "T1", "status": status, "resumable": json.RawMessage(resumable)})
	if resumable == "" {
		payload, _ = json.Marshal(map[string]any{"task": "T1", "status": status})
	}
	command := []string{"sh", "-ec", `printf '%s\n' "$METRONOME_RUN_ID" >> "$1/submits"; printf '%s\n' "$2"`, "sh", dir, string(payload)}
	workstream := map[string]any{"name": "default", "owners": []string{"owner"}}
	config := map[string]any{"version": 1, "actor": "owner", "workstreams": []any{workstream}}
	if origin == "stored" {
		config["commands"] = []any{map[string]any{"name": "worker", "kind": "dispatch", "actor": "builder", "command": command}}
	} else {
		workstream["dispatch"] = []any{map[string]any{"name": "build", "runner": "builder", "actor": "builder", "remote": true,
			"poll": poll, "idle": "5ms", "max_idle": "10ms", "concurrency": concurrency, "command": command}}
	}
	return config
}

func SeedRemoteRestart(t *testing.T, client api.Client, count int) {
	t.Helper()
	var items []flow.BacklogItem
	for number := 1; number <= count; number++ {
		items = append(items, flow.BacklogItem{Ref: fmt.Sprintf("ACME-%d", number), Title: "Example", Owner: "owner",
			Slices: []flow.SliceSpec{{Title: "Example", Repo: "acme/app"}}})
	}
	post := func(path string, body any) {
		t.Helper()
		if err := client.Post(t.Context(), path, "", body, nil); err != nil {
			t.Fatal(err)
		}
	}
	post("/v1/backlog/sync", api.BacklogRequest{Items: items})
	for number := 1; number <= count; number++ {
		id := fmt.Sprintf("I%d", number)
		post("/v1/plan/start", api.PlanStartRequest{ItemID: id})
		post("/v1/items/"+id+"/plan/approve", api.ApproveRequest{})
	}
}

func RemoteRestartEvents(t *testing.T, client api.Client) []flow.Event {
	t.Helper()
	var events []flow.Event
	if err := client.Get(t.Context(), "/v1/events", &events); err != nil {
		t.Fatal(err)
	}
	return events
}

func RemoteRestartRun(t *testing.T, client api.Client, id string) flow.Run {
	t.Helper()
	var run flow.Run
	if err := client.Get(t.Context(), "/v1/runs/"+id, &run); err != nil {
		t.Fatal(err)
	}
	return run
}

const RestartStatus = `
	if [ -n "${METRONOME_RUN_TOKEN-}" ]; then token=present; else token=absent; fi
	printf '%s' "$token" > "$1/$METRONOME_RUN_ID.token"
	test "$METRONOME_TASK" = T1
 if [ -n "${METRONOME_SKILL_REF-}" ]; then
  printf '%s' "$METRONOME_SKILL_REF" > "$1/$METRONOME_RUN_ID.skill-ref"
  if [ "$token" = absent ]; then
   test -z "${METRONOME_SKILL_DIR+x}${METRONOME_SKILL_ARCHIVE+x}"
  else
   test -f "$METRONOME_SKILL_DIR/SKILL.md"
   test -f "$METRONOME_SKILL_ARCHIVE"
  fi
 fi
	if [ -f "$1/block" ]; then
		: > "$1/status-blocked"
		exec sleep 60
	fi
	if [ -f "$1/$METRONOME_RUN_ID.done" ]; then
		printf '%s\n' example/finished > "$METRONOME_BRANCH_FILE"
		printf '%s\n' succeeded
	else
		printf '%s\n' running
	fi`

func RemotePlanPost(t *testing.T, client api.Client, path string, body any) {
	t.Helper()
	if err := client.Post(t.Context(), path, "", body, nil); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}

func SeedRemotePlanRestart(t *testing.T, client api.Client) {
	t.Helper()
	RemotePlanPost(t, client, "/v1/backlog/sync", api.BacklogRequest{Items: []flow.BacklogItem{{
		Ref: "ACME-1", Title: "Example plan", Owner: "owner", PredictedTier: new(1),
	}}})
}
