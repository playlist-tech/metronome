package cli_test

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/cli"
	"github.com/jystringfellow/metronome/internal/clitest/clienv"
)

func TestWorkstreamAccessCLI(t *testing.T) {
	dir := t.TempDir()
	db, config := filepath.Join(dir, "test.db"), filepath.Join(dir, "config.json")
	ws := map[string]any{"name": "team", "owners": []string{"owner"}}
	data := map[string]any{"version": 1, "actor": "instance", "operators": []string{"ops"}, "workstreams": []any{ws}}
	client, _, stop := clienv.StartStoredLoopService(t, db, config, data, cli.Deps{})
	defer stop()
	reader := client
	reader.Actor = "reader"
	if out := clienv.RunLoopCLI(t, reader, 0, "workstream", "access", "request", "team", "I can help with docs."); !strings.Contains(out, "workstream_access_requested") {
		t.Fatal(out)
	}
	if out := clienv.RunLoopCLI(t, reader, 0, "workstream", "access", "request", "team"); !strings.Contains(out, "already pending") {
		t.Fatal(out)
	}
	if out := clienv.RunLoopCLI(t, reader, 1, "workstream", "access", "approve", "team", "A1"); !strings.Contains(out, "own access request") {
		t.Fatal(out)
	}
	out := clienv.RunLoopCLI(t, client, 0, "workstream", "access", "list", "team")
	if !strings.Contains(out, "A1") || !strings.Contains(out, "pending") || !strings.Contains(out, "I can help with docs.") {
		t.Fatal(out)
	}
	if out := clienv.RunLoopCLI(t, client, 0, "workstream", "access", "approve", "team", "A1"); !strings.Contains(out, "workstream_access_approved") || !strings.Contains(out, "workstream_collaborator_added") {
		t.Fatal(out)
	}
	if out := clienv.RunLoopCLI(t, client, 0, "workstream", "collaborators", "list", "team"); strings.TrimSpace(out) != "reader" {
		t.Fatal(out)
	}
	if out := clienv.RunLoopCLI(t, reader, 0, "workstream", "access", "list", "team"); !strings.Contains(out, "approved") || !strings.Contains(out, "owner") {
		t.Fatal(out)
	}
	other := client
	other.Actor = "lee"
	clienv.RunLoopCLI(t, other, 0, "workstream", "access", "request", "team")
	clienv.RunLoopCLI(t, other, 0, "workstream", "access", "withdraw", "team", "A2")
	clienv.RunLoopCLI(t, other, 0, "workstream", "access", "request", "team")
	if out := clienv.RunLoopCLI(t, client, 0, "workstream", "access", "decline", "team", "A3", "Not this quarter."); !strings.Contains(out, "workstream_access_declined") {
		t.Fatal(out)
	}
	out = clienv.RunLoopCLI(t, other, 0, "workstream", "access", "list", "team")
	if !strings.Contains(out, "withdrawn") || !strings.Contains(out, "declined") || !strings.Contains(out, "Not this quarter.") || strings.Contains(out, "A1") {
		t.Fatal(out)
	}
	if out := clienv.RunLoopCLI(t, other, 1, "workstream", "access", "request", "team"); !strings.Contains(out, "declined") {
		t.Fatal(out)
	}
	clienv.RunLoopCLI(t, client, 2, "workstream", "access", "approve", "team")
}
