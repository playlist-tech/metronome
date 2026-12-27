package climcp_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMCPAttachRecommendation(t *testing.T) {
	scenario := clienv.WriteFixture(t, "answer_ask")
	flag := scenario.Target
	args := map[string]any{"ask_id": flag, "owner": "pat", "criteria_revision": 0, "answer": "CSV",
		"reason": "every consumer already reads CSV", "advisor": "format-advisor", "run_ref": "run-3", "confidence": 0.6}
	var messages []string
	start := func(actor string) *clienv.MCPPeer {
		return clienv.StartMCPWith(t, scenario.Env.Deps(), clienv.MCPClientOptions{
			Elicit: func(ctx context.Context, request *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
				messages = append(messages, request.Params.Message)
				return clienv.AcceptMCP(ctx, request)
			}}, clienv.MCPArgs(actor, "--write")...)
	}
	peer := start("operator")
	before := scenario.Engine.LastSeq()
	peer.Fails("attach_recommendation", args, "recommendation.mode off")
	if scenario.Engine.LastSeq() != before {
		t.Fatal("a refused attach wrote an event")
	}
	mode := flow.RecommendationRecord
	result, err := scenario.Engine.SetWorkstreamRecommendation(t.Context(), "operator", "", "default", flow.PartialRecommendationSettings{Mode: &mode})
	clienv.MustWrite(t, result, err)
	owner := start("pat")
	owner.Fails("attach_recommendation", args, "pat may not attach a recommendation", "who may attach")
	var out map[string]any
	peer.OK("attach_recommendation", args, &out)
	if out["status"] != "recommendation_attached" {
		t.Fatal(out)
	}
	last := messages[len(messages)-1]
	for _, want := range []string{"Attach an advisory recommendation to ask " + flag, `Recommended answer: "CSV"`, "Advisor: format-advisor (run-3)", "never answers the ask"} {
		if !strings.Contains(last, want) {
			t.Fatalf("confirmation %q misses %q", last, want)
		}
	}
	var rec *flow.Recommendation
	scenario.Engine.View(func(s *flow.State) { rec = s.CurrentRecommendation(flag) })
	if rec == nil || rec.Answer != "CSV" || rec.By != "operator" || rec.Confidence == nil || *rec.Confidence != 0.6 {
		t.Fatalf("%+v", rec)
	}
	if inbox := owner.OK("my_inbox", nil, nil); !strings.Contains(inbox, "Which format?") || strings.Contains(inbox, "every consumer already reads CSV") || strings.Contains(inbox, "format-advisor") {
		t.Fatalf("record mode showed the recommendation in my_inbox: %s", inbox)
	}
	peer.Fails("attach_recommendation", map[string]any{"ask_id": flag, "owner": "pat", "criteria_revision": 0, "choice": "approve", "reason": "x", "advisor": "x"}, "offers no fixed choices")
	if peer.Close() != 0 || owner.Close() != 0 {
		t.Fatal(peer.Stderr.String(), owner.Stderr.String())
	}
}

func TestMCPInboxRecordsARenderReceiptOnlyForAShownRecommendation(t *testing.T) {
	scenario := clienv.WriteFixture(t, "answer_ask")
	flag := scenario.Target
	mode := func(mode string) {
		result, err := scenario.Engine.SetWorkstreamRecommendation(t.Context(), "operator", "", "default", flow.PartialRecommendationSettings{Mode: &mode})
		clienv.MustWrite(t, result, err)
	}
	attach := func(answer string) {
		result, err := scenario.Engine.AttachRecommendation(t.Context(), "operator", "", flag, flow.RecommendationRequest{Owner: "pat", Answer: answer, Reason: "every consumer already reads CSV", Advisor: "format-advisor"})
		clienv.MustWrite(t, result, err)
	}
	receipts := func() []flow.RenderReceipt {
		var out []flow.RenderReceipt
		for _, event := range scenario.Engine.EventsAfter(0, 0) {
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
	owner := clienv.StartMCP(t, scenario.Env.Deps(), clienv.MCPArgs("pat")...)

	mode(flow.RecommendationRecord)
	attach("CSV")
	owner.OK("my_inbox", nil, nil)
	if got := receipts(); len(got) != 0 {
		t.Fatalf("record mode recorded %+v", got)
	}

	mode(flow.RecommendationShow)
	for range 2 {
		if inbox := owner.OK("my_inbox", nil, nil); !strings.Contains(inbox, "format-advisor") {
			t.Fatalf("my_inbox did not show the recommendation: %s", inbox)
		}
	}
	want := flow.RenderReceipt{FlagID: flag, Recommendation: flag + ".r1", Surface: flow.RenderSurfaceMCPInbox, Recipient: "pat"}
	if got := receipts(); len(got) != 1 || got[0] != want {
		t.Fatalf("receipts = %+v", got)
	}

	attach("JSON")
	owner.OK("my_inbox", nil, nil)
	if got := receipts(); len(got) != 2 || got[1].Recommendation != flag+".r2" {
		t.Fatalf("receipts = %+v", got)
	}
	if owner.Close() != 0 {
		t.Fatal(owner.Stderr.String())
	}
}

func TestMCPInboxRecordsNoRenderReceiptWhenTheBoardFetchFails(t *testing.T) {
	scenario := clienv.WriteFixture(t, "answer_ask")
	flag := scenario.Target
	mode := flow.RecommendationShow
	result, err := scenario.Engine.SetWorkstreamRecommendation(t.Context(), "operator", "", "default", flow.PartialRecommendationSettings{Mode: &mode})
	clienv.MustWrite(t, result, err)
	result, err = scenario.Engine.AttachRecommendation(t.Context(), "operator", "", flag, flow.RecommendationRequest{Owner: "pat", Answer: "CSV", Reason: "every consumer already reads CSV", Advisor: "format-advisor"})
	clienv.MustWrite(t, result, err)
	receipts := func() []flow.RenderReceipt {
		var out []flow.RenderReceipt
		for _, event := range scenario.Engine.EventsAfter(0, 0) {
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
	var boardDown atomic.Bool
	next := scenario.Env.HTTP.Transport
	scenario.Env.HTTP.Transport = clienv.RoundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == http.MethodGet && r.URL.Path == "/v1/board" && boardDown.Load() {
			return &http.Response{StatusCode: http.StatusServiceUnavailable, Status: "503 Service Unavailable", Body: io.NopCloser(strings.NewReader("busy")), Header: http.Header{}, Request: r}, nil
		}
		return next.RoundTrip(r)
	})
	owner := clienv.StartMCP(t, scenario.Env.Deps(), clienv.MCPArgs("pat")...)

	boardDown.Store(true)
	owner.Fails("my_inbox", nil)
	if got := receipts(); len(got) != 0 {
		t.Fatalf("a failed my_inbox recorded %+v", got)
	}

	boardDown.Store(false)
	if inbox := owner.OK("my_inbox", nil, nil); !strings.Contains(inbox, "format-advisor") {
		t.Fatalf("my_inbox did not show the recommendation: %s", inbox)
	}
	want := flow.RenderReceipt{FlagID: flag, Recommendation: flag + ".r1", Surface: flow.RenderSurfaceMCPInbox, Recipient: "pat"}
	if got := receipts(); len(got) != 1 || got[0] != want {
		t.Fatalf("receipts = %+v", got)
	}
	if owner.Close() != 0 {
		t.Fatal(owner.Stderr.String())
	}
}
