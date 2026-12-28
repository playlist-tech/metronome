package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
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

type recommendationBoard struct {
	*boardSessionBrowser
	flag   string
	frozen *atomic.Bool
	// lose makes accept-recommendation answer 502, like a proxy that drops the response: the first attempt still
	// commits, and the board's automatic retries of that key are answered 502 as well.
	lose *atomic.Bool
}

func newRecommendationBoard(t *testing.T, mode string) *recommendationBoard {
	t.Helper()
	frozen, lose, committed := new(atomic.Bool), new(atomic.Bool), new(atomic.Bool)
	freeze := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasSuffix(r.URL.Path, "/accept-recommendation") && lose.Load() {
				if committed.CompareAndSwap(false, true) {
					response := httptest.NewRecorder()
					next.ServeHTTP(response, r)
					if response.Code != http.StatusOK {
						t.Errorf("accept before simulated proxy failure: %d %s", response.Code, response.Body)
					}
				}
				http.Error(w, "response lost", http.StatusBadGateway)
				return
			}
			if frozen.Load() && r.Method == http.MethodGet && r.URL.Path == "/v1/board" && r.Header.Get("If-None-Match") != "" {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
	fixture := newBoardSessionBrowser(t, true, false, freeze)
	ctx, ok := t.Context(), boardRequireResult(t)
	ok(fixture.eng.RaiseFlag(ctx, "planner", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskAnswer, "Which format?", "pat"))
	board := &recommendationBoard{boardSessionBrowser: fixture, frozen: frozen, lose: lose}
	fixture.eng.View(func(state *flow.State) {
		for _, f := range state.Inbox("pat") {
			if f.Question == "Which format?" {
				board.flag = f.ID
			}
		}
	})
	board.mode(mode)
	board.attach(func(r *flow.RecommendationRequest) { r.Answer = "CSV" })
	return board
}

func (b *recommendationBoard) mode(mode string) {
	boardRequireResult(b.t)(b.eng.SetWorkstreamRecommendation(b.t.Context(), "operator", "", flow.DefaultWorkstream, flow.PartialRecommendationSettings{Mode: &mode}))
}

func (b *recommendationBoard) attach(edit func(*flow.RecommendationRequest)) {
	req := flow.RecommendationRequest{Owner: "pat", Reason: "the export already reads CSV", Advisor: "format-advisor", RunRef: "run-4"}
	b.eng.View(func(s *flow.State) { req.CriteriaRevision = s.Items["I1"].CriteriaRevision })
	edit(&req)
	boardRequireResult(b.t)(b.eng.AttachRecommendation(b.t.Context(), "operator", "", b.flag, req))
}

// open signs pat in, opens I1 and waits until the board has recorded that pat was shown recommendation rec.
func (b *recommendationBoard) open(rec, action string) {
	b.t.Helper()
	b.page.open("/?workstream=default")
	b.signIn()
	b.item("I1", action)
	b.waitForReceipt(rec)
}

func (b *recommendationBoard) waitForReceipt(rec string) {
	b.t.Helper()
	want := flow.RenderReceipt{FlagID: b.flag, Recommendation: rec, Surface: flow.RenderSurfaceBoard, Recipient: "pat"}
	deadline := time.Now().Add(10 * time.Second)
	for {
		for _, event := range b.eng.EventsAfter(0, 0) {
			var receipt flow.RenderReceipt
			if event.Type == flow.EvRenderReceipt && json.Unmarshal(event.Data, &receipt) == nil && receipt == want {
				return
			}
		}
		if time.Now().After(deadline) {
			b.t.Fatalf("no board receipt for %s", rec)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (b *recommendationBoard) resolution(before int64) map[string]any {
	b.t.Helper()
	var out map[string]any
	for _, event := range b.eng.EventsAfter(before, 0) {
		if event.Type != flow.EvFlagResolved {
			continue
		}
		var data map[string]any
		if err := json.Unmarshal(event.Data, &data); err != nil {
			b.t.Fatal(err)
		}
		if data["flag_id"] != b.flag {
			continue
		}
		if out != nil || event.Actor != "pat" || event.Auth == nil || event.Auth.Subject != "pat-sub" {
			b.t.Fatalf("ask %s not settled once by the signed-in pat: %+v", b.flag, event)
		}
		out = data
	}
	if out == nil {
		b.t.Fatalf("ask %s was not settled", b.flag)
	}
	return out
}

func (b *recommendationBoard) refused(before int64, action, want string) {
	b.t.Helper()
	b.page.allowErrors(browserErrorEntry{"/v1/flags/" + b.flag + "/accept-recommendation", http.StatusConflict})
	b.page.click(actionSelector(action))
	b.page.waitFor(fmt.Sprintf(`(%s ?? '').includes(%q) && (%s ?? '').endsWith(' Nothing changed.')`, actionStatus, want, actionStatus))
	b.noEventsSince(before)
	b.eng.View(func(state *flow.State) {
		if state.Flags[b.flag].Closed {
			b.t.Fatal("a refused accept settled the ask")
		}
	})
}

func TestBoardPageAcceptsTheRecommendationInOneAction(t *testing.T) {
	boardBrowserPath(t)
	b := newRecommendationBoard(t, flow.RecommendationShow)
	rec := b.flag + ".r1"
	b.open(rec, "accept:"+b.flag)
	ask := fmt.Sprintf(`Array.from(%s?.querySelectorAll('li') ?? []).find(li => li.querySelector('strong')?.textContent.startsWith(%q))`, boardDialogSection("Asks"), b.flag+" · ")
	b.page.check(ask + `.querySelector('[data-advisory-recommendation]').nextElementSibling.querySelector('[data-action="accept:` + b.flag + `"]')?.textContent === 'Accept recommendation'`)
	before := b.eng.LastSeq()
	b.page.click(actionSelector("accept:" + b.flag))
	b.page.waitFor(fmt.Sprintf(`%s === 'Accepted the recommendation.' && !%s`, actionStatus, actionButton("accept:"+b.flag)))
	got := b.resolution(before)
	if got["answer"] != "CSV" || got["recommendation"] != rec ||
		got["recommendation_response"] != flow.RecommendationAcceptedUnchanged || got["recommendation_shown"] != true {
		t.Fatalf("resolution %v", got)
	}
}

func TestBoardPageOffersOneActionAcceptOnlyToTheAskOwnerInShowMode(t *testing.T) {
	boardBrowserPath(t)
	b := newRecommendationBoard(t, flow.RecommendationRecord)
	b.page.open("/?workstream=default")
	b.signIn()
	b.item("I1", "answer:"+b.flag)
	b.page.check(`!` + actionButton("accept:"+b.flag) + ` && !document.querySelector('[role="dialog"] select[name="recommendation_response"]')`)
	b.mode(flow.RecommendationShow)
	b.page.waitFor(actionButton("accept:" + b.flag))
	b.page.check(`document.querySelector('[role="dialog"] select[name="recommendation_response"]')`)
}

func TestBoardPageKeepsAHalfTypedAnswerWhenTheRecommendationLineChanges(t *testing.T) {
	boardBrowserPath(t)
	b := newRecommendationBoard(t, flow.RecommendationShow)
	b.open(b.flag+".r1", "answer:"+b.flag)
	form := `form:has([data-action="answer:` + b.flag + `"]) `
	answer := `document.querySelector('` + form + `input[name="answer"], ` + form + `textarea[name="answer"]:not([aria-hidden])')?.value`
	response := `document.querySelector('[role="dialog"] [data-recommendation-response]')`
	fillWorkstreamAction(b.page, "answer:"+b.flag, "answer", "CSV with a hea")
	b.page.waitFor(answer + ` === 'CSV with a hea'`)

	b.mode(flow.RecommendationRecord)
	b.page.waitFor(`!` + response + ` && !document.querySelector('[role="dialog"] [data-advisory-recommendation]')`)
	b.page.check(answer + ` === 'CSV with a hea'`)

	b.mode(flow.RecommendationShow)
	b.page.waitFor(response + ` && document.querySelector('[role="dialog"] [data-advisory-recommendation]')`)
	b.page.check(answer + ` === 'CSV with a hea'`)
}

func TestBoardPageRefusesOneActionAccept(t *testing.T) {
	boardBrowserPath(t)
	for name, tc := range map[string]struct {
		change func(b *recommendationBoard)
		want   string
	}{
		"off mode":    {func(b *recommendationBoard) { b.mode(flow.RecommendationOff) }, "has recommendation.mode off, so ask"},
		"record mode": {func(b *recommendationBoard) { b.mode(flow.RecommendationRecord) }, "has recommendation.mode record, so ask"},
		"a stale recommendation": {func(b *recommendationBoard) {
			boardRequireResult(b.t)(b.eng.SetOwner(b.t.Context(), "pat", "", "I1", "sam"))
		}, "is stale: the owner, the criteria or plan revision, the allowed choices or the context of ask"},
	} {
		t.Run(name, func(t *testing.T) {
			b := newRecommendationBoard(t, flow.RecommendationShow)
			b.open(b.flag+".r1", "accept:"+b.flag)
			b.frozen.Store(true)
			tc.change(b)
			b.refused(b.eng.LastSeq(), "accept:"+b.flag, tc.want)
		})
	}
	t.Run("an abstention", func(t *testing.T) {
		b := newRecommendationBoard(t, flow.RecommendationShow)
		b.attach(func(r *flow.RecommendationRequest) {
			r.Abstain, r.MissingFacts, r.Reason = true, []string{"who reads the export"}, "the consumers are unknown"
		})
		rec := b.flag + ".r2"
		b.open(rec, "accept:"+b.flag)
		b.page.check(`document.querySelector('[role="dialog"] [data-advisory-recommendation]').textContent.startsWith('Advisory abstention from format-advisor')`)
		b.refused(b.eng.LastSeq(), "accept:"+b.flag, "recommendation "+rec+" is an abstention, so there is nothing to accept")
	})
	t.Run("an approval the owner could not give by hand", func(t *testing.T) {
		b := newRecommendationBoard(t, flow.RecommendationShow)
		ctx, ok := t.Context(), boardRequireResult(t)
		ok(b.eng.ProposePlan(ctx, "pat", "", "I1", []flow.SliceSpec{{Title: "Self-proposed slice", Repo: "example/app", Approvers: []string{"rev"}}}, ""))
		var revision int64
		b.eng.View(func(state *flow.State) {
			b.flag, revision = state.Items["I1"].ProposalFlag, state.Items["I1"].ActionPlanRevision()
		})
		ok(b.eng.AttachRecommendation(ctx, "operator", "", b.flag, flow.RecommendationRequest{Owner: "pat", ProposalRevision: revision,
			Choice: flow.RecommendationApprove, Reason: "small and covered", Advisor: "plan-advisor"}))
		b.open(b.flag+".r1", "accept:"+b.flag)
		b.refused(b.eng.LastSeq(), "accept:"+b.flag, "because they could not approve it by hand")
		b.eng.View(func(state *flow.State) {
			if state.Items["I1"].Status != flow.ItemPlanning {
				t.Fatalf("item %s", state.Items["I1"].Status)
			}
		})
	})
}

func TestBoardPageDoesNotClaimNothingChangedWhenAcceptOutcomeIsUnknown(t *testing.T) {
	boardBrowserPath(t)
	b := newRecommendationBoard(t, flow.RecommendationShow)
	b.open(b.flag+".r1", "accept:"+b.flag)
	b.frozen.Store(true)
	b.lose.Store(true)
	before := b.eng.LastSeq()
	// postAction tries a 502 three times (two automatic retries) before it reports the failure.
	lost := browserErrorEntry{"/v1/flags/" + b.flag + "/accept-recommendation", http.StatusBadGateway}
	b.page.allowErrors(lost, lost, lost)
	b.page.click(actionSelector("accept:" + b.flag))
	b.page.waitFor(fmt.Sprintf(`%s === 'Action failed (502).' && %s?.textContent === 'Retry: Accept recommendation'`,
		actionStatus, actionButton("accept:"+b.flag)))
	b.page.check(fmt.Sprintf(`!(%s ?? '').includes('Nothing changed.')`, actionStatus))
	if got := b.resolution(before); got["recommendation_response"] != flow.RecommendationAcceptedUnchanged {
		t.Fatalf("resolution %v", got)
	}
}
