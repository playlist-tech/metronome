package cli

import (
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
)

func TestReleaseEvidenceAskHasNoInboxToolsAndRefusesAnswers(t *testing.T) {
	flag := flow.Flag{ID: "F1", Ask: flow.AskReleaseEvidence, Subject: flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, Owner: "pat"}
	item := &flow.Item{ID: "I1", Owner: "pat", Status: flow.ItemReleasing}
	board := api.Board{Flags: []flow.Flag{flag}}
	if tool, others, _ := inboxTools(board, flag, item); tool != "" || len(others) != 0 {
		t.Fatalf("tools %q %v", tool, others)
	}
	if err := answerableFlagError(board, flag); err == nil || err.Error() != flow.ReleaseEvidenceAskRefusal {
		t.Fatal(err)
	}
}
