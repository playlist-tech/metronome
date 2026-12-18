package clienv

import (
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
)

func DispatchArgs(options ...string) []string {
	return append([]string{"dispatch", "--runner", "example"}, options...)
}

func ProfileFile(e *Env, stages map[string]any) string {
	e.T.Helper()
	return e.File("runner.json", map[string]any{"version": 1, "runner": "laptop", "stages": stages})
}

func ReadPauseStatus(t *testing.T, client api.Client) flow.DispatcherStatus {
	t.Helper()
	var status flow.DispatcherStatus
	if err := client.Get(t.Context(), PauseStatusPath, &status); err != nil {
		t.Fatal(err)
	}
	return status
}

const PauseStatusPath = "/v1/workstreams/default/dispatchers/build/status"
