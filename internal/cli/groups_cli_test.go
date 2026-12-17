package cli_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
)

func TestWorkstreamGroupsCLI(t *testing.T) {
	e := clienv.NewEnv(t)
	e.OK("pat", "workstream", "create", "billing")
	e.OK("sam", "workstream", "create", "search")

	e.OK("pat", "workstream", "set", "billing", "--groups", "Platform,pat,platform")
	e.OK("sam", "workstream", "set", "search", "--groups", "platform")

	text := e.OK("pat", "workstream", "list")
	if !strings.Contains(text, "billing groups: pat, platform\n") || !strings.Contains(text, "search groups: platform\n") {
		t.Fatalf("unexpected workstream list output:\n%s", text)
	}

	var views []flow.WorkstreamView
	if err := json.Unmarshal([]byte(e.OK("pat", "workstream", "list", "--group", "pat", "--json")), &views); err != nil {
		t.Fatal(err)
	}
	if len(views) != 1 || views[0].Name != "billing" || !reflect.DeepEqual(views[0].Groups, []string{"pat", "platform"}) {
		t.Fatalf("unexpected grouped list: %+v", views)
	}

	if err := json.Unmarshal([]byte(e.OK("pat", "workstream", "list", "--group", "platform", "--json")), &views); err != nil {
		t.Fatal(err)
	}
	if len(views) != 2 || views[0].Name != "billing" || views[1].Name != "search" {
		t.Fatalf("unexpected platform list: %+v", views)
	}

	dir := t.TempDir()
	billingFile := filepath.Join(dir, "billing.json")
	searchFile := filepath.Join(dir, "search.json")
	if err := os.WriteFile(billingFile, []byte(`{"items":[{"ref":"ACME-1","title":"Billing task","owner":"pat"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(searchFile, []byte(`{"items":[{"ref":"ACME-2","title":"Search task","owner":"sam"}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	e.OK("pat", "backlog", "sync", "--workstream", "billing", billingFile)
	e.OK("sam", "backlog", "sync", "--workstream", "search", searchFile)

	var board api.Board
	if err := json.Unmarshal([]byte(e.OK("pat", "board", "--group", "pat", "--json")), &board); err != nil {
		t.Fatal(err)
	}
	if len(board.Workstreams) != 1 || board.Workstreams[0].Name != "billing" || len(board.Items) != 1 || board.Items[0].Ref != "ACME-1" {
		t.Fatalf("unexpected grouped board: %+v", board)
	}

	if _, code := e.Run("pat", "workstream", "set", "billing", "--groups", "pat", "--execute", "3"); code == 0 {
		t.Fatal("expected error combining --groups with --execute")
	}

	e.OK("pat", "workstream", "set", "billing", "--groups", "")
	if text := e.OK("pat", "workstream", "list"); strings.Contains(text, "billing groups:") {
		t.Fatalf("expected cleared groups for billing:\n%s", text)
	}
}
