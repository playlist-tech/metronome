package flow

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestRecommendationResponseFieldsReplayForwardOnly(t *testing.T) {
	const fixture = "pre_deploy_choice_failed"
	replayed := func(resolved flagResolved) []byte {
		t.Helper()
		state, seq := replayFixtureEvents(t, fixture)
		mode := RecommendationShow
		receipt := RenderReceipt{FlagID: "F2", Recommendation: "F2.r1", Surface: RenderSurfaceInbox, Recipient: "pat"}
		receiptEvent := recommendationEvent(t, seq+3, EvRenderReceipt, receipt)
		receiptEvent.ID, receiptEvent.Actor = eventID(receipt.RequestID(), 0), SystemActor
		for _, event := range []Event{
			recommendationEvent(t, seq+1, EvWorkstreamRecommendationSet, workstreamRecommendationSet{Workstream: "default", Recommendation: PartialRecommendationSettings{Mode: &mode}}),
			recommendationEvent(t, seq+2, EvRecommendationAttached, recommendationAttached{ID: "F2.r1", FlagID: "F2", RecommendationRequest: RecommendationRequest{
				Owner: "pat", Choice: DeployChoiceRevert, Reason: "the schema change is not backwards compatible", Advisor: "advisor",
			}}),
			receiptEvent,
			recommendationEvent(t, seq+4, EvFlagResolved, resolved),
		} {
			if !KnownEventType(event.Type) {
				t.Fatal(event.Type)
			}
			if err := state.Apply(event); err != nil {
				t.Fatal(err)
			}
		}
		if !state.Flags["F2"].Closed {
			t.Fatal("the ask did not close")
		}
		got, err := json.Marshal(state)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	shown := true
	without := flagResolved{FlagID: "F2", Answer: "fix-forward: patch it", Resolution: flagAnswered,
		Recommendation: "F2.r1", RecommendationDisplay: RecommendationShow, RecommendationDecision: RecommendationDiffers, RecommendationShown: &shown}
	with := without
	with.RecommendationResponse, with.RecommendationResponseReason = RecommendationRejected, "the migration can be patched"

	data, err := json.Marshal(with)
	if err != nil {
		t.Fatal(err)
	}
	var older struct {
		FlagID                 string `json:"flag_id"`
		RecommendationDecision string `json:"recommendation_decision"`
	}
	if err := json.Unmarshal(data, &older); err != nil || older.RecommendationDecision != RecommendationDiffers {
		t.Fatalf("the response changed recommendation_decision: %s", data)
	}
	if !bytes.Equal(replayed(with), replayed(without)) {
		t.Fatal("the recommendation_response fields changed the replayed state")
	}

	state, _ := replayFixtureEvents(t, fixture)
	wantGoldenState(t, state, fixture)
}
