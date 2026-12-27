package clirun_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/cli"
	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
)

const nudgeWakeStatus = `
	printf x >> "$1/count"
	while [ -f "$1/hold" ]; do sleep 0.01; done
	if [ -f "$1/done" ]; then
		printf '%s\n' example/finished > "$METRONOME_BRANCH_FILE"
		printf '%s\n' succeeded
	else
		printf '%s\n' running
	fi`

func TestRemoteRunWakesOnNudgeBeforePollTick(t *testing.T) {
	const secret = "example-nudge-secret-0123456789"
	t.Setenv("METRONOME_REMOTE_NUDGE_SECRET", secret)
	dir := t.TempDir()
	db, config := filepath.Join(dir, "tracker.db"), filepath.Join(dir, "config.json")
	data := clienv.RemoteRestartConfig(dir, "config", "1h", "true", 1, []string{"sh", "-ec", nudgeWakeStatus, "sh", dir})
	data["remote_nudge"] = map[string]any{"check_every": "20ms"}
	client, log, _ := clienv.StartStoredLoopService(t, db, config, data, cli.Deps{CacheDir: filepath.Join(dir, "cache")})
	clienv.SeedRemoteRestart(t, client, 1)
	clienv.WaitFor(t, func() bool {
		return slices.ContainsFunc(clienv.RemoteRestartEvents(t, client), func(event flow.Event) bool { return event.Type == flow.EvRemoteTaskRecorded })
	})

	statusRuns := func() int {
		data, err := os.ReadFile(filepath.Join(dir, "count"))
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		return len(data)
	}
	nudge := func(task string) {
		t.Helper()
		body := `{"task":"` + task + `"}`
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write([]byte(body))
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, client.BaseURL+"/v1/remote-tasks/nudge", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusAccepted {
			t.Fatalf("nudge = %d", resp.StatusCode)
		}
	}
	touch := func(name string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}

	time.Sleep(300 * time.Millisecond)
	if runs := statusRuns(); runs != 0 {
		t.Fatalf("status ran %d times without a nudge before the 1h poll", runs)
	}
	nudge("T-unknown")
	time.Sleep(300 * time.Millisecond)
	if runs := statusRuns(); runs != 0 {
		t.Fatalf("a nudge for an unknown task woke the run: %d status runs", runs)
	}

	touch("hold")
	for range 3 {
		nudge("T1")
	}
	clienv.WaitFor(t, func() bool { return statusRuns() == 1 })
	for range 3 {
		nudge("T1")
	}
	if err := os.Remove(filepath.Join(dir, "hold")); err != nil {
		t.Fatal(err)
	}
	clienv.WaitFor(t, func() bool { return statusRuns() == 2 })
	time.Sleep(300 * time.Millisecond)
	if runs := statusRuns(); runs != 2 {
		t.Fatalf("repeated nudges gave %d status runs, want one immediate check and one follow-up", runs)
	}
	if run := clienv.RemoteRestartRun(t, client, "R1"); run.Closed {
		t.Fatalf("a nudge changed the run: %+v", run)
	}

	touch("done")
	nudge("T1")
	clienv.WaitFor(t, func() bool { return clienv.RemoteRestartRun(t, client, "R1").Closed })
	if run := clienv.RemoteRestartRun(t, client, "R1"); run.ClosedReason != flow.CloseSubmitted {
		t.Fatalf("completed run = %+v\n%s", run, log.String())
	}
	if runs := statusRuns(); runs != 3 {
		t.Fatalf("status ran %d times in total, want 3", runs)
	}
	nudged, delivered := 0, 0
	for _, event := range clienv.RemoteRestartEvents(t, client) {
		switch event.Type {
		case flow.EvRemoteTaskNudged:
			nudged++
		case flow.EvRemoteTaskNudgeDelivered:
			delivered++
		}
	}
	if nudged != 3 || delivered != 3 {
		t.Fatalf("nudged %d, delivered %d; want 3 coalesced requests, each read once by the run", nudged, delivered)
	}
}
