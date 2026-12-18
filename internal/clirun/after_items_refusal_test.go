package clirun_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/clitest"
	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
)

const afterItemsGuidance = "after_items: list only the reference of a whole item in the same workstream, as shown on the board, e.g. owner/repo#123; a pull-request number or a slice ID is refused."

func TestPlanningBriefStatesTheAfterItemsForm(t *testing.T) {
	e := clienv.NewEnv(t)
	clienv.SeedPlanning(e)
	out := e.OK("planner", "next", "--stage", "plan", "--runner", "laptop", "--item", "I1")
	if !strings.Contains(out, "\n"+afterItemsGuidance+"\n") || !strings.Contains(out, afterItemsGuidance+"\npropose: metronome plan propose") {
		t.Fatal(out)
	}
}

func TestUsageAndProposeSchemaStateTheAfterItemsForm(t *testing.T) {
	if help := clienv.NewEnv(t).OK("pat", "help"); !strings.Contains(help, `REF is the reference of a whole item in the same workstream as shown on the board, e.g. owner/repo#123, not a PR number or slice ID`) {
		t.Fatal(help)
	}
	p := clienv.StartMCP(t, clienv.NewBriefEnv(t).Deps(), clienv.MCPArgs("agent")...)
	res, err := p.Session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var schema string
	for _, tool := range res.Tools {
		if tool.Name == "propose_plan" {
			encoded, err := json.Marshal(tool.InputSchema)
			if err != nil {
				t.Fatal(err)
			}
			schema = string(encoded)
		}
	}
	if want := "references of whole items in the same workstream that must be done first, as shown on the board, e.g. owner/repo#123; a pull-request number or a slice ID is refused"; !strings.Contains(schema, want) {
		t.Fatal(schema)
	}
	if code := p.Close(); code != 0 {
		t.Fatal(code, p.Stderr.String())
	}
}

func TestRunPlanningCarriesTheAfterItemsRefusalToTheNextClaim(t *testing.T) {
	e := clienv.NewEnv(t)
	e.OK("pat", "backlog", "sync", e.File("items.json", map[string]any{"items": []flow.BacklogItem{{Ref: "ACME-1", Title: "Export", Owner: "pat"}, {Ref: "ACME-2", Title: "Import", Owner: "pat"}}}))
	e.OK("operator", "workstream", "set", "default", "--repos", "acme/app")
	plan := `{"slices":[{"title":"Export CSV","repo":"acme/app","after_items":["I2"]}]}`
	out, code := e.Run("planner", append([]string{"run", "--stage", "plan", "--runner", "laptop", "--item", "I1", "--"}, clitest.Helper(t, "plan", plan)...)...)
	message := "item ACME-1 lists after I2, which is an item ID, not an item reference; after_items accepts only an item's reference as shown on the board, e.g. owner/repo#123. Use ACME-2 for the item it belongs to"
	refusal := "invalid plan: " + message
	if code == 0 || !strings.Contains(out, "invalid plan: invalid: "+message) {
		t.Fatal(out, code)
	}
	text := e.OK("planner", "--request-id", "after-items", "next", "--stage", "plan", "--runner", "laptop", "--item", "I1")
	if !strings.Contains(text, "gave up: "+refusal+" (act next: runner)\n") {
		t.Fatal(text)
	}
	if reason := clienv.DecodeBrief(t, e.OK("planner", "--request-id", "after-items", "next", "--stage", "plan", "--runner", "laptop", "--item", "I1", "--json"))["history"]["give_up_reason"]; reason != refusal {
		t.Fatal(reason)
	}
}

func TestAfterItemsRefusalFitsTheGiveUpReasonLimit(t *testing.T) {
	e := clienv.NewEnv(t)
	clienv.SeedPlanning(e)
	e.OK("operator", "workstream", "set", "default", "--repos", "acme/app")
	entry := "acme/" + strings.Repeat("r", 190) + "#1"
	plan := `{"slices":[{"title":"Export CSV","repo":"acme/app","after_items":["` + entry + `"]}]}`
	out, code := e.Run("planner", append([]string{"run", "--stage", "plan", "--runner", "laptop", "--item", "I1", "--"}, clitest.Helper(t, "plan", plan)...)...)
	if code == 0 || !strings.Contains(out, "invalid plan: invalid: item ACME-1 lists after "+entry+", which is not a reference to any item Metronome holds;") {
		t.Fatal(out, code)
	}
	reason := clienv.DecodeBrief(t, e.OK("planner", "next", "--stage", "plan", "--runner", "laptop", "--item", "I1", "--json"))["history"]["give_up_reason"].(string)
	if !strings.Contains(reason, entry) || len(reason) > flow.GiveUpReasonLimit {
		t.Fatal(len(reason), reason)
	}
}
