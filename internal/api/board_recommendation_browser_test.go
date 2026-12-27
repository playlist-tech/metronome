package api_test

import (
	"fmt"
	"testing"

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
