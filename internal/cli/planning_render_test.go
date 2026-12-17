package cli

import (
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
