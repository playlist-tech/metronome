package climcp_test

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
)

func TestMCPRecordOutcomeLink(t *testing.T) {
	const reason = "the rollout was rolled back in production"
	for _, variant := range []string{"recorded", "operator", "blank reason", "unknown kind", "unknown decision", "outsider", "decline"} {
		t.Run(variant, func(t *testing.T) {
			env, _ := clienv.NewWriteEnv(t)
			clienv.SeedRelease(env)
			item := env.Board().Items[0]
			if len(item.DecisionOutcomes) != 1 || item.DecisionOutcomes[0].Kind != flow.DecisionPlanApproval {
				t.Fatalf("decision outcomes = %+v", item.DecisionOutcomes)
			}
			ref := item.DecisionOutcomes[0].Decision
			args := map[string]any{"item_id": "I1", "kind": "rolled_back", "ask_id": ref.AskID, "revision": ref.Revision, "resolution_seq": ref.ResolutionSeq, "reason": reason}
			body := fmt.Sprintf(`{"kind":"rolled_back","decision":{"ask_id":%q,"revision":%d,"resolution_seq":%d},"reason":%q}`, ref.AskID, ref.Revision, ref.ResolutionSeq, reason)
			test := clienv.ItemWriteTest{Tool: "record_outcome_link", Args: args}
			shown := []string{
				`Record by hand that the plan_approval decision on "Export" (I1,`,
				fmt.Sprintf("Decision: ask %s, revision %d, resolution %d (currently: no recorded outcome)", ref.AskID, ref.Revision, ref.ResolutionSeq),
				"Reason: " + reason, "marked as hand-recorded",
			}
			recorded := false
			switch variant {
			case "recorded", "operator":
				if variant == "operator" {
					test.Actor = "operator"
				}
				test.Shown, test.Path, test.Body, test.Status = shown, "/v1/items/I1/outcome-link", body, "outcome_recorded"
				recorded = true
			case "blank reason":
				args["reason"] = "  "
				test.NoForm = true
			case "unknown kind":
				args["kind"] = "undone"
				test.NoForm = true
			case "unknown decision":
				args["resolution_seq"] = ref.ResolutionSeq + 1
				test.NoForm, test.Conflict = true, true
			case "outsider":
				test.Actor, test.Shown, test.Path, test.Body, test.Forbidden = "outsider", shown, "/v1/items/I1/outcome-link", body, true
			case "decline":
				test.Action, test.Shown = "decline", shown
			}
			clienv.RunItemWrite(t, env, "", test)
			after := env.Board().Items[0]
			if !recorded {
				if len(after.OutcomeLinks) != 0 || after.DecisionOutcomes[0].Outcome != flow.NoRecordedOutcome {
					t.Fatalf("links = %+v, outcomes = %+v", after.OutcomeLinks, after.DecisionOutcomes)
				}
				return
			}
			by := "pat"
			if test.Actor != "" {
				by = test.Actor
			}
			want := flow.OutcomeLink{Kind: flow.OutcomeRolledBack, Source: flow.OutcomeHandRecorded, Decision: ref, By: by, Reason: reason}
			if !reflect.DeepEqual(after.OutcomeLinks, []flow.OutcomeLink{want}) {
				t.Fatalf("links = %+v, want %+v", after.OutcomeLinks, want)
			}
			if outcome := after.DecisionOutcomes[0]; outcome.Outcome != flow.OutcomeRecorded || !reflect.DeepEqual(outcome.Links, []flow.OutcomeLink{want}) {
				t.Fatalf("decision outcome = %+v", outcome)
			}
		})
	}
}
