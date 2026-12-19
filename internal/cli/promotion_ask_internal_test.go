package cli

import (
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
)

func TestPromotionAskHasNoInboxToolsAndRefusesAnswers(t *testing.T) {
	flag := flow.Flag{ID: "F1", Ask: flow.AskPromotion, Subject: flow.Subject{Kind: flow.SubjectSlice, ID: "I1.1"}, Owner: "pat"}
	board := api.Board{Flags: []flow.Flag{flag}}
	if tool, others, _ := inboxTools(board, flag, nil); tool != "" || len(others) != 0 {
		t.Fatalf("tools %q %v", tool, others)
	}
	if err := answerableFlagError(board, flag); err == nil || err.Error() != flow.PromotionAskRefusal {
		t.Fatal(err)
	}
}
