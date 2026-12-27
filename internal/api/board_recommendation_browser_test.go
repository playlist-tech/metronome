package api_test

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
)

func TestBoardPageAsksShowTheAdvisoryRecommendationOnlyInShowMode(t *testing.T) {
	boardBrowserPath(t)
	f, _, open := whoMayAnswerBoard(t)
	must := boardRequireResult(t)
	mode := func(mode string) {
		must(f.eng.SetWorkstreamRecommendation(t.Context(), "operator", "", flow.DefaultWorkstream, flow.PartialRecommendationSettings{Mode: &mode}))
	}
	attach := func(edit func(*flow.RecommendationRequest)) {
		req := flow.RecommendationRequest{Owner: "lee", Reason: "the export already reads CSV", Advisor: "format-advisor", RunRef: "run-4"}
		f.eng.View(func(s *flow.State) { req.CriteriaRevision = s.Items["I1"].CriteriaRevision })
		edit(&req)
		must(f.eng.AttachRecommendation(t.Context(), "operator", "", open, req))
	}
	page := openBoardBrowser(t, api.Handler(f.eng))
	ask := fmt.Sprintf(`Array.from(%s?.querySelectorAll('li') ?? []).find(li => li.querySelector('strong')?.textContent.startsWith(%q))`, boardDialogSection("Asks"), open+" · ")
	advisory := ask + `?.querySelector('[data-advisory-recommendation]')?.textContent`

	mode(flow.RecommendationRecord)
	attach(func(r *flow.RecommendationRequest) { r.Answer = "CSV" })
	page.open("/items/I1?workstream=default")
	page.waitFor(ask + `?.querySelector('[data-who-may-answer]')`)
	page.check(`!` + ask + `.querySelector('[data-advisory-recommendation]') && !document.body.textContent.includes('format-advisor')`)

	mode(flow.RecommendationShow)
	page.open("/items/I1?workstream=default")
	page.waitFor(fmt.Sprintf(`%s === %q`, advisory,
		`Advisory recommendation from format-advisor, run run-4 (not a decision): answer "CSV". Reason: the export already reads CSV`))

	attach(func(r *flow.RecommendationRequest) {
		r.Abstain, r.MissingFacts, r.Reason = true, []string{"who reads the export", "file size"}, "the consumers are unknown"
	})
	page.open("/items/I1?workstream=default")
	page.waitFor(fmt.Sprintf(`%s === %q`, advisory,
		"Advisory abstention from format-advisor, run run-4 (not a decision): no recommendation. Reason: the consumers are unknown. Missing facts: who reads the export; file size"))
	page.check(`!document.body.textContent.includes('the export already reads CSV')`)

	mode(flow.RecommendationRecord)
	page.open("/items/I1?workstream=default")
	page.waitFor(ask + `?.querySelector('[data-who-may-answer]')`)
	page.check(`!` + ask + `.querySelector('[data-advisory-recommendation]') && !document.body.textContent.includes('format-advisor')`)
}

func TestBoardPageRecordsARenderReceiptForTheSignedInViewer(t *testing.T) {
	boardBrowserPath(t)
	fixture := newBoardSessionBrowser(t, true, false)
	page, ctx, ok := fixture.page, t.Context(), boardRequireResult(t)
	ok(fixture.eng.RaiseFlag(ctx, "planner", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskAnswer, "Which format?", "pat"))
	var flag string
	fixture.eng.View(func(state *flow.State) {
		for _, f := range state.Inbox("pat") {
			if f.Question == "Which format?" {
				flag = f.ID
			}
		}
	})
	mode := flow.RecommendationShow
	ok(fixture.eng.SetWorkstreamRecommendation(ctx, "operator", "", flow.DefaultWorkstream, flow.PartialRecommendationSettings{Mode: &mode}))
	req := flow.RecommendationRequest{Owner: "pat", Answer: "CSV", Reason: "the export already reads CSV", Advisor: "format-advisor"}
	fixture.eng.View(func(s *flow.State) { req.CriteriaRevision = s.Items["I1"].CriteriaRevision })
	ok(fixture.eng.AttachRecommendation(ctx, "operator", "", flag, req))
	receipts := func() []flow.RenderReceipt {
		var out []flow.RenderReceipt
		for _, event := range fixture.eng.EventsAfter(0, 0) {
			if event.Type == flow.EvRenderReceipt {
				var receipt flow.RenderReceipt
				if err := json.Unmarshal(event.Data, &receipt); err != nil {
					t.Fatal(err)
				}
				out = append(out, receipt)
			}
		}
		return out
	}
	advisory := `Array.from(document.querySelectorAll('[role="dialog"] [data-advisory-recommendation]')).some(line => line.textContent.includes('format-advisor'))`

	page.open("/")
	page.waitFor(`document.querySelector('[data-key="events:toggle"]')`)
	boardSetView(page, "/items/I1?workstream=default")
	page.waitFor(advisory)
	if got := receipts(); len(got) != 0 {
		t.Fatalf("an anonymous view recorded %+v", got)
	}
	boardSetView(page, "/?workstream=default")
	fixture.signIn()
	fixture.item("I1", "assign")
	page.waitFor(advisory)
	want := flow.RenderReceipt{FlagID: flag, Recommendation: flag + ".r1", Surface: flow.RenderSurfaceBoard, Recipient: "pat"}
	deadline := time.Now().Add(10 * time.Second)
	for got := receipts(); len(got) != 1 || got[0] != want; got = receipts() {
		if time.Now().After(deadline) {
			t.Fatalf("receipts = %+v", got)
		}
		time.Sleep(20 * time.Millisecond)
	}
	boardSetView(page, "/?workstream=default")
	fixture.item("I1", "assign")
	page.waitFor(advisory)
	if got := receipts(); len(got) != 1 {
		t.Fatalf("a repeat view recorded again: %+v", got)
	}
}
