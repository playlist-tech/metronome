package api

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

func TestStartedBriefFields(t *testing.T) {
	item := flow.Item{ID: "I1", PlannedSlices: []flow.SliceSpec{{Title: "Export", Repo: "acme/app"}}}
	check := func(brief any, hasSlices bool) {
		t.Helper()
		data, err := json.Marshal(brief)
		if err != nil {
			t.Fatal(err)
		}
		var decoded struct{ Item map[string]json.RawMessage }
		if err := json.Unmarshal(data, &decoded); err != nil {
			t.Fatal(err)
		}
		started, present := decoded.Item["started"]
		if (item.Started != "") != present || (present && string(started) != `"Active"`) {
			t.Fatalf("unexpected started field: %s", data)
		}
		if _, present := decoded.Item["slices"]; present != hasSlices {
			t.Fatalf("unexpected slices field: %s", data)
		}
	}
	for _, started := range []string{"", "Active"} {
		item.Started = started
		check(ExecutionBrief(flow.Claim{}, flow.Slice{}, nil, item, flow.SliceHistory{}), false)
		planning, err := PlanningContext(flow.PlanClaim{ItemID: item.ID}, []flow.Item{item}, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		check(planning, started != "")
	}
}

func TestExecutionBriefPushRepo(t *testing.T) {
	for _, pushRepo := range []string{"", "example/app"} {
		for _, rework := range []bool{false, true} {
			brief := ExecutionBrief(flow.Claim{}, flow.Slice{Repo: "acme/app", PushRepo: pushRepo}, nil, flow.Item{}, flow.SliceHistory{Rework: rework})
			want := pushRepo
			if want == "" {
				want = "acme/app"
			}
			if brief.Slice.PushRepo != want {
				t.Fatal(brief)
			}
		}
	}
}

func TestExecutionBriefCarriesTimedOutQuestionAndWhatLiftedTheHold(t *testing.T) {
	answeredAt := time.Date(2026, 12, 1, 10, 0, 0, 0, time.FixedZone("x", 3600))
	asks := []flow.HistoryAsk{
		{ID: "F2", Type: flow.AskAnswer, Question: "Which endpoint?", Answer: "the v2 one", AnsweredBy: "pat", AnsweredAt: answeredAt},
		{ID: "F3", Type: flow.AskAnswer, Question: "Which format?", Answer: "retry: use JSON", AnsweredBy: "pat", AnsweredAt: answeredAt},
		{ID: "F4", Type: flow.AskAnswer, Question: "Which auth?", Answer: "closed: the acceptance criteria or plan changed after the ask was raised", AnsweredBy: "metronome", AnsweredAt: answeredAt},
	}
	brief := ExecutionBrief(flow.Claim{}, flow.Slice{Repo: "acme/app"}, nil, flow.Item{}, flow.SliceHistory{Reason: flow.ResumeAskTimedOut, Asks: asks})
	data, err := json.Marshal(brief.History)
	if err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		Reason string `json:"reason"`
		Asks   []struct {
			ID         string    `json:"id"`
			Type       string    `json:"type"`
			Question   string    `json:"question"`
			Answer     string    `json:"answer"`
			AnsweredBy string    `json:"answered_by"`
			AnsweredAt time.Time `json:"answered_at"`
		} `json:"asks"`
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	if decoded.Reason != string(flow.ResumeAskTimedOut) || len(decoded.Asks) != len(asks) {
		t.Fatalf("history = %s", data)
	}
	for i, want := range asks {
		got := decoded.Asks[i]
		if got.ID != want.ID || got.Type != string(want.Type) || got.Question != want.Question || got.Answer != want.Answer || got.AnsweredBy != want.AnsweredBy || !got.AnsweredAt.Equal(answeredAt) {
			t.Fatalf("ask %d = %+v, want %+v", i, got, want)
		}
	}
	if !strings.Contains(string(data), `"answered_at":"2026-12-01T09:00:00Z"`) {
		t.Fatalf("answered_at is not UTC: %s", data)
	}
}
