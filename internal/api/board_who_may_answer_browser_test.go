package api_test

import (
	"fmt"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
)

func whoMayAnswerBoard(t *testing.T) (*evidenceLinkFixture, string, string) {
	t.Helper()
	f := newEvidenceLinkFixture(t)
	signoff := f.reportedRelease()
	result, err := f.eng.RaiseFlag(t.Context(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskAnswer, "Which format?", "lee")
	boardRequireResult(t)(result, err)
	var open string
	f.eng.View(func(s *flow.State) {
		for _, flag := range s.Flags {
			if flag.Ask == flow.AskAnswer {
				open = flag.ID
			}
		}
	})
	if open == "" {
		t.Fatal("no open ask")
	}
	return f, signoff, open
}

func TestBoardServesWhoMayAnswerEachAsk(t *testing.T) {
	f, signoff, open := whoMayAnswerBoard(t)
	var board api.Board
	if err := f.client.Get(t.Context(), "/v1/board", &board); err != nil {
		t.Fatal(err)
	}
	got := map[string]flow.Answerer{}
	for _, flag := range board.Flags {
		got[flag.ID] = flag.Answerer
	}
	if len(got) != 2 || got[signoff] != flow.AnswererItemOwner || got[open] != flow.AnswererWorkstreamRole {
		t.Fatalf("board answerers = %v", got)
	}
}

func TestBoardServesNoAnswererForAnAskTheAnswerRouteRefuses(t *testing.T) {
	f, _, _ := whoMayAnswerBoard(t)
	result, err := f.eng.RaiseFlag(t.Context(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskApprove, "Approve the plan?", "lee")
	boardRequireResult(t)(result, err)
	var board api.Board
	if err := f.client.Get(t.Context(), "/v1/board", &board); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, flag := range board.Flags {
		if flag.Ask == flow.AskApprove {
			found = true
			if flag.Answerer != flow.AnswererNone {
				t.Errorf("board answerer for %s = %q, want none", flag.ID, flag.Answerer)
			}
		}
	}
	if !found {
		t.Fatalf("board flags = %+v", board.Flags)
	}
}

func TestBoardPageAsksShowWhoMayAnswer(t *testing.T) {
	boardBrowserPath(t)
	f, signoff, open := whoMayAnswerBoard(t)
	page := openBoardBrowser(t, api.Handler(f.eng))
	page.open("/items/I1?workstream=default")
	for id, label := range map[string]string{signoff: "the item owner", open: "any workstream role"} {
		page.waitFor(fmt.Sprintf(`Array.from(%s?.querySelectorAll('li') ?? []).some(li =>
			li.querySelector('strong')?.textContent.startsWith(%q) &&
			li.querySelector('[data-who-may-answer]')?.textContent === %q)`, boardDialogSection("Asks"), id+" · ", "Who may answer: "+label))
	}
}
