package cli

import (
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
)

func TestBriefTextRendersDetails(t *testing.T) {
	for _, test := range []struct {
		name, intent string
		render       func(io.Writer, api.BriefItem) error
	}{
		{"execution", "intent:    Export\n", func(out io.Writer, item api.BriefItem) error {
			return (brief{Brief: api.Brief{Item: item}}).writeText(out)
		}},
		{"planning", "intent:\n> Export\n", func(out io.Writer, item api.BriefItem) error {
			return writePlanningText(out, planningBrief{Item: api.PlanningItem{BriefItem: item}})
		}},
		{"release", "intent:\n> Export\n", func(out io.Writer, item api.BriefItem) error {
			return writeReleaseText(out, releaseBrief{Item: api.ReleaseItem{BriefItem: item}})
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			var out strings.Builder
			item := api.BriefItem{Intent: "Export", Details: "Problem:\n\n- first\x1b\u202e\n\t- second"}
			if err := test.render(&out, item); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out.String(), test.intent+"details:\n> Problem:\n> \n> - first��\n> \t- second\n") {
				t.Fatal(out.String())
			}
			out.Reset()
			item.Details = ""
			if err := test.render(&out, item); err != nil || strings.Contains(out.String(), "details:") {
				t.Fatal(out.String(), err)
			}
		})
	}
}

func TestPlanningBriefRendersSendBackReason(t *testing.T) {
	brief := planningBrief{History: flow.PlanHistory{Reason: flow.ResumeSentBack, PreviousRun: "R1", SendBackReason: "Split the export"}}
	var out strings.Builder
	if err := writePlanningText(&out, brief); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "resume: sent_back (R1)\nsend-back reason (quoted data):\n> Split the export") {
		t.Fatal(out.String())
	}
	brief.History.SendBackReasonStale = true
	out.Reset()
	if err := writePlanningText(&out, brief); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "source changed since send-back):\n> Split the export") {
		t.Fatal(out.String())
	}
}

func TestPlanningBriefRendersEverySendBack(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	brief := planningBrief{History: flow.PlanHistory{Reason: flow.ResumeSentBack, PreviousRun: "R2", SendBackReason: "Keep one export", SendBacks: []flow.SendBack{
		{Revision: 7, Kind: flow.SendBackDeclined, Reason: "Split the export\nby format", By: "pat", At: at, SourceChanged: true},
		{Revision: 12, Kind: flow.SendBackWithdrawn, Reason: "Keep one export", By: "sam", At: at.Add(time.Hour), CriteriaRevision: 2},
	}}}
	var out strings.Builder
	if err := writePlanningText(&out, brief); err != nil {
		t.Fatal(err)
	}
	want := "send-back 1 of 2: declined plan revision 7 by pat at 2026-01-02T03:04:05Z; source changed since send-back (quoted data):\n> Split the export\n> by format\n" +
		"send-back 2 of 2: withdrawn plan revision 12 by sam at 2026-01-02T04:04:05Z; criteria revised to revision 2 (quoted data):\n> Keep one export\n"
	if !strings.Contains(out.String(), want) || strings.Contains(out.String(), "send-back reason (quoted data)") {
		t.Fatal(out.String())
	}
}

func TestPlanningBriefRendersMissingDependencyReason(t *testing.T) {
	brief := planningBrief{Item: planningItem{Dependencies: []briefItemDependency{{Ref: "ACME-3", Reason: "not in Metronome"}}}}
	var out strings.Builder
	if err := writePlanningText(&out, brief); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "after:\n> ACME-3 (not in Metronome; not waited on)") {
		t.Fatal(out.String())
	}
}

func TestExecutionBriefTextRendersPRLine(t *testing.T) {
	var out strings.Builder
	b := brief{Brief: api.Brief{Slice: api.BriefSlice{SourceIssue: &api.BriefSourceIssue{Ref: "acme/app#7", PRLine: "Part of acme/app#7"}}}}
	if err := b.writeText(&out); err != nil || !strings.Contains(out.String(), "pr line:   Part of acme/app#7 (last open slice: false)\n") {
		t.Fatal(out.String(), err)
	}
	out.Reset()
	b.Slice.SourceIssue = nil
	if err := b.writeText(&out); err != nil || strings.Contains(out.String(), "pr line:") {
		t.Fatal(out.String(), err)
	}
}

func TestShipTextRendersRolloutVariations(t *testing.T) {
	full := &flow.RolloutPlan{Flag: "acme-export", Audiences: []string{"internal", "everyone"}, Variations: []string{"control", "compact", "wide"}, HealthCheck: "error rate under 1%", Observation: "1h", Rollback: "turn the flag off"}
	onlyVariations := &flow.RolloutPlan{Variations: []string{"control", "compact"}}
	links := []api.BriefLink{{Label: "acme/app#1", URL: "https://example.com/acme/app/pull/1"}}
	deploy := func(rollout *flow.RolloutPlan) (string, error) {
		var out strings.Builder
		err := writeDeployText(&out, api.DeployBrief{Items: []api.DeployItem{{ReleaseItem: api.ReleaseItem{Rollout: rollout}, Links: links}}})
		return out.String(), err
	}
	release := func(rollout *flow.RolloutPlan) (string, error) {
		var out strings.Builder
		err := writeReleaseText(&out, releaseBrief{Item: api.ReleaseItem{Rollout: rollout}, Links: links})
		return out.String(), err
	}
	for _, test := range []struct {
		name   string
		render func(*flow.RolloutPlan) (string, error)
	}{{"deploy", deploy}, {"release", release}} {
		t.Run(test.name+" prints variations among the other fields", func(t *testing.T) {
			got, err := test.render(full)
			if err != nil {
				t.Fatal(err)
			}
			want := "rollout (quoted data):\n> flag: acme-export\n> audiences: internal, everyone\n> variations: control, compact, wide\n> health check: error rate under 1%\n> observation: 1h\n> rollback: turn the flag off\nlinks:\n"
			if !strings.Contains(got, want) {
				t.Fatal(got)
			}
		})
		t.Run(test.name+" prints a plan that names only variations", func(t *testing.T) {
			got, err := test.render(onlyVariations)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(got, "rollout (quoted data):\n> variations: control, compact\nlinks:\n") || strings.Contains(got, "rollout: none") {
				t.Fatal(got)
			}
		})
		t.Run(test.name+" prints a plan without variations as before", func(t *testing.T) {
			got, err := test.render(&flow.RolloutPlan{Flag: "acme-export", Audiences: []string{"internal"}})
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(got, "rollout (quoted data):\n> flag: acme-export\n> audiences: internal\nlinks:\n") || strings.Contains(got, "variations") {
				t.Fatal(got)
			}
		})
		t.Run(test.name+" prints no plan as before", func(t *testing.T) {
			got, err := test.render(nil)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(got, "rollout: none\nlinks:\n") || strings.Contains(got, "variations") {
				t.Fatal(got)
			}
		})
	}
}

func TestShipTextWithoutVariationsIsUnchanged(t *testing.T) {
	var out strings.Builder
	quote := func(value string) { out.WriteString("> " + value + "\n") }
	writeShipText(&out, &flow.RolloutPlan{Flag: "acme-export", Audiences: []string{"internal", "everyone"}, HealthCheck: "error rate under 1%", Observation: "1h", Rollback: "turn the flag off"}, []api.BriefLink{{Label: "acme/app#1", URL: "https://example.com/acme/app/pull/1"}}, quote)
	want := "rollout (quoted data):\n> flag: acme-export\n> audiences: internal, everyone\n> health check: error rate under 1%\n> observation: 1h\n> rollback: turn the flag off\nlinks:\n  acme/app#1 https://example.com/acme/app/pull/1\n"
	if out.String() != want {
		t.Fatalf("got %q, want %q", out.String(), want)
	}
}

func TestBriefJSONOmitsEmptyVariations(t *testing.T) {
	plan := &flow.RolloutPlan{Flag: "acme-export", Audiences: []string{"internal"}, HealthCheck: "error rate under 1%"}
	body, err := json.Marshal(api.DeployBrief{Items: []api.DeployItem{{ReleaseItem: api.ReleaseItem{Rollout: plan}}}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `"rollout":{"flag":"acme-export","audiences":["internal"],"health_check":"error rate under 1%"}`) || strings.Contains(string(body), "variations") {
		t.Fatal(string(body))
	}
	plan.Variations = []string{"control", "compact"}
	body, err = json.Marshal(api.DeployBrief{Items: []api.DeployItem{{ReleaseItem: api.ReleaseItem{Rollout: plan}}}})
	if err != nil || !strings.Contains(string(body), `"variations":["control","compact"]`) {
		t.Fatal(string(body), err)
	}
}

func TestPlanningBriefRendersOwnerGuidance(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	brief := planningBrief{History: flow.PlanHistory{PreviousRun: "R3", SendBackReason: "Drop after_items", OwnerGuidance: true,
		SendBacks: []flow.SendBack{{Revision: 7, Kind: flow.SendBackDeclined, Reason: "Split the export", By: "pat", At: at}}}}
	var out strings.Builder
	if err := writePlanningText(&out, brief); err != nil {
		t.Fatal(err)
	}
	text := out.String()
	if !strings.Contains(text, "owner guidance (quoted data; the owner's answer that lifted the invalid-plan hold):\n> Drop after_items") ||
		!strings.Contains(text, "send-back 1 of 1: declined plan revision 7 by pat") || strings.Contains(text, "send-back reason (quoted data") {
		t.Fatal(text)
	}
}
