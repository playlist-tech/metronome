package flow

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

func replayFixtureEvents(t *testing.T, name string) (*State, int64) {
	t.Helper()
	data, err := os.ReadFile("testdata/" + name + ".jsonl")
	if err != nil {
		t.Fatal(err)
	}
	state, seq := NewState(), int64(0)
	scanner := bufio.NewScanner(bytes.NewReader(data))
	scanner.Buffer(make([]byte, 0, 1<<20), 1<<20)
	for scanner.Scan() {
		var event Event
		if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
			t.Fatal(err)
		}
		if err := state.Apply(event); err != nil {
			t.Fatal(err)
		}
		seq = event.Seq
	}
	return state, seq
}

func wantGoldenState(t *testing.T, state *State, name string) {
	t.Helper()
	got, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("testdata/" + name + ".golden.json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(append(got, '\n'), want) {
		t.Fatalf("replayed to a different state:\n%s", got)
	}
}

func recommendationEvent(t *testing.T, seq int64, typ string, payload any) Event {
	t.Helper()
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	return Event{Seq: seq, ID: typ + "-" + string(rune('a'+seq%26)), Type: typ, At: time.Date(2026, 11, 26, 10, 0, 0, 0, time.UTC), Actor: "operator", Data: data}
}

func TestPreRecommendationLogReplaysUnchanged(t *testing.T) {
	const fixture = "pre_deploy_choice_failed"
	state, _ := replayFixtureEvents(t, fixture)
	wantGoldenState(t, state, fixture)
	for id, f := range state.Flags {
		if f.recommendation != nil || f.recommendations != 0 || state.CurrentRecommendation(id) != nil {
			t.Fatalf("flag %s replayed with a recommendation", id)
		}
	}
	if mode := state.Workstreams["default"].RecommendationSettings().Mode; mode != RecommendationOff {
		t.Fatal(mode)
	}
}

func TestRecommendationEventsReplayForwardOnly(t *testing.T) {
	const fixture = "pre_deploy_choice_failed"
	state, seq := replayFixtureEvents(t, fixture)
	flag := state.Flags["F2"]
	if flag == nil || flag.Closed || !state.isDeployFailureAsk("F2") {
		t.Fatal("fixture has no open failed-deploy ask F2")
	}
	mode := RecommendationRecord
	events := []Event{
		recommendationEvent(t, seq+1, EvWorkstreamRecommendationSet, workstreamRecommendationSet{Workstream: "default", Recommendation: PartialRecommendationSettings{Mode: &mode}}),
		recommendationEvent(t, seq+2, EvRecommendationAttached, recommendationAttached{ID: "F2.r1", FlagID: "F2", RecommendationRequest: RecommendationRequest{
			Owner: "pat", Choice: DeployChoiceRevert, Reason: "the schema change is not backwards compatible", Advisor: "advisor", Integrity: "{ \"kept\":  true }",
		}}),
		recommendationEvent(t, seq+3, EvRecommendationAttached, recommendationAttached{ID: "F2.r2", FlagID: "F2", Replaces: "F2.r1", RecommendationRequest: RecommendationRequest{
			Owner: "pat", Abstain: true, MissingFacts: []string{"pipeline logs"}, Reason: "cannot read the pipeline", Advisor: "advisor",
		}}),
	}
	for _, event := range events {
		if !KnownEventType(event.Type) {
			t.Fatal(event.Type)
		}
		if err := state.Apply(event); err != nil {
			t.Fatal(err)
		}
	}
	rec := state.CurrentRecommendation("F2")
	if rec == nil || rec.ID != "F2.r2" || rec.Replaces != "F2.r1" || !rec.Abstain || rec.By != "operator" || rec.basis.seq != seq+3 || flag.recommendations != 2 {
		t.Fatalf("%+v", rec)
	}
	if state.Workstreams["default"].RecommendationSettings().Mode != RecommendationRecord {
		t.Fatal("the setting did not replay")
	}
	exported, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(exported), "cannot read the pipeline") {
		t.Fatal("the state export shows the recommendation")
	}
	resolved := recommendationEvent(t, seq+4, EvFlagResolved, flagResolved{FlagID: "F2", Answer: "try again", Resolution: flagAnswered,
		Recommendation: "F2.r2", RecommendationDisplay: RecommendationRecord, RecommendationDecision: RecommendationAbstained})
	if err := state.Apply(resolved); err != nil {
		t.Fatal(err)
	}
	if !flag.Closed || state.CurrentRecommendation("F2") != nil || flag.recommendation.ID != "F2.r2" {
		t.Fatal("the resolved ask kept a current recommendation")
	}
	late := recommendationEvent(t, seq+5, EvRecommendationAttached, recommendationAttached{ID: "F2.r3", FlagID: "F2", RecommendationRequest: RecommendationRequest{Owner: "pat", Answer: "x", Reason: "x", Advisor: "x"}})
	if err := state.Apply(late); err == nil {
		t.Fatal("a recommendation replayed onto a closed ask")
	}
}

func TestRecommendationOnlyChangesTheRecommendation(t *testing.T) {
	state, seq := replayFixtureEvents(t, "pre_deploy_choice_failed")
	before := *state.Flags["F2"]
	choices := state.askChoices(state.Flags["F2"])
	mode := RecommendationRecord
	for _, event := range []Event{
		recommendationEvent(t, seq+1, EvWorkstreamRecommendationSet, workstreamRecommendationSet{Workstream: "default", Recommendation: PartialRecommendationSettings{Mode: &mode}}),
		recommendationEvent(t, seq+2, EvRecommendationAttached, recommendationAttached{ID: "F2.r1", FlagID: "F2", RecommendationRequest: RecommendationRequest{Owner: "pat", Choice: DeployChoiceDrop, Reason: "x", Advisor: "x"}}),
	} {
		if err := state.Apply(event); err != nil {
			t.Fatal(err)
		}
	}
	after := *state.Flags["F2"]
	after.recommendation, after.recommendations = nil, 0
	if after != before {
		t.Fatalf("the ask changed:\n%+v\n%+v", before, after)
	}
	if got := state.askChoices(state.Flags["F2"]); strings.Join(got, ",") != strings.Join(choices, ",") {
		t.Fatal(got)
	}
}

func TestRenderReceiptsReplayForwardOnly(t *testing.T) {
	const fixture = "pre_deploy_choice_failed"
	state, seq := replayFixtureEvents(t, fixture)
	wantGoldenState(t, state, fixture)
	for id, f := range state.Flags {
		if f.recommendation != nil && f.recommendation.rendered {
			t.Fatalf("flag %s replayed with a render receipt", id)
		}
	}
	mode := RecommendationShow
	receipt := RenderReceipt{FlagID: "F2", Recommendation: "F2.r1", Surface: RenderSurfaceBoard, Recipient: "pat"}
	receiptEvent := func(seq int64, r RenderReceipt) Event {
		event := recommendationEvent(t, seq, EvRenderReceipt, r)
		event.ID, event.Actor = eventID(r.RequestID(), 0), SystemActor
		return event
	}
	events := []Event{
		recommendationEvent(t, seq+1, EvWorkstreamRecommendationSet, workstreamRecommendationSet{Workstream: "default", Recommendation: PartialRecommendationSettings{Mode: &mode}}),
		recommendationEvent(t, seq+2, EvRecommendationAttached, recommendationAttached{ID: "F2.r1", FlagID: "F2", RecommendationRequest: RecommendationRequest{
			Owner: "pat", Choice: DeployChoiceRevert, Reason: "the schema change is not backwards compatible", Advisor: "advisor",
		}}),
		receiptEvent(seq+3, receipt),
	}
	for _, event := range events {
		if !KnownEventType(event.Type) {
			t.Fatal(event.Type)
		}
		if err := state.Apply(event); err != nil {
			t.Fatal(err)
		}
	}
	if !state.Flags["F2"].recommendation.rendered {
		t.Fatal("the render receipt did not replay")
	}
	forged := receiptEvent(seq+4, RenderReceipt{FlagID: "F2", Recommendation: "F2.r1", Surface: "email", Recipient: "pat"})
	if err := state.Apply(forged); err == nil {
		t.Fatal("a receipt for a surface outside the closed set replayed")
	}
	byPerson := receiptEvent(seq+4, RenderReceipt{FlagID: "F2", Recommendation: "F2.r1", Surface: RenderSurfaceInbox, Recipient: "pat"})
	byPerson.Actor = "pat"
	if err := state.Apply(byPerson); err == nil {
		t.Fatal("a receipt not written by Metronome replayed")
	}
	replaced := recommendationEvent(t, seq+4, EvRecommendationAttached, recommendationAttached{ID: "F2.r2", FlagID: "F2", Replaces: "F2.r1", RecommendationRequest: RecommendationRequest{
		Owner: "pat", Choice: DeployChoiceDrop, Reason: "x", Advisor: "advisor",
	}})
	if err := state.Apply(replaced); err != nil {
		t.Fatal(err)
	}
	stale := receiptEvent(seq+5, RenderReceipt{FlagID: "F2", Recommendation: "F2.r1", Surface: RenderSurfaceInbox, Recipient: "pat"})
	if err := state.Apply(stale); err == nil {
		t.Fatal("a receipt for a replaced recommendation replayed")
	}
	shown := true
	resolved := recommendationEvent(t, seq+5, EvFlagResolved, flagResolved{FlagID: "F2", Answer: "try again", Resolution: flagAnswered,
		Recommendation: "F2.r2", RecommendationDisplay: RecommendationShow, RecommendationDecision: RecommendationDiffers, RecommendationShown: &shown})
	if err := state.Apply(resolved); err != nil {
		t.Fatal(err)
	}
	if !state.Flags["F2"].Closed {
		t.Fatal("the ask did not close")
	}
}
