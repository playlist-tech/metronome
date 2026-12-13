package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

func TestBoardCarriesAFindingsSummaryUnlessFullFindingsAreAsked(t *testing.T) {
	cfg := operatedConfig()
	cfg.Loops = managementTestPolicy{}
	eng, err := flow.NewEngine(t.Context(), cfg, store.NewMemory(), nil)
	if err != nil {
		t.Fatal(err)
	}
	watch := flow.WatchSpec{Component: "checkout", DedupeKey: "fingerprint", Window: "1h", Owner: "pat"}
	if _, err := eng.AddSource(t.Context(), "operator", "", "default", flow.SourceSpec{Name: "checkout-watch", Command: "watch", Watch: &watch}); err != nil {
		t.Fatal(err)
	}
	details := strings.Repeat("stack frame\n", 300)
	if _, err := eng.RecordFindings(t.Context(), "operator", "", "default", "checkout-watch", []flow.Finding{
		{Summary: "timeouts rose", Details: details, Attributes: map[string]string{"fingerprint": "E1", "region": "eu"}, Evidence: []string{"https://example.com/graphs/1"}},
		{Summary: "timeouts still high", Attributes: map[string]string{"fingerprint": "E1"}, Evidence: []string{"https://example.com/graphs/2"}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.ReactToFinding(t.Context(), "pat", "", "I1", "I1.F1", flow.ReactionMute); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(api.Handler(eng))
	defer server.Close()
	board := func(path string) (flow.ItemWatch, string) {
		t.Helper()
		resp, body := request(t, server, http.MethodGet, path)
		var b api.Board
		if resp.StatusCode != http.StatusOK || json.Unmarshal(body, &b) != nil || len(b.Items) != 1 || b.Items[0].Watch == nil {
			t.Fatalf("%s returned %d: %s", path, resp.StatusCode, body)
		}
		return *b.Items[0].Watch, string(body)
	}

	summary, body := board("/v1/board")
	if summary.Count != 2 || len(summary.Findings) != 2 || summary.Key != "E1" || summary.Findings[0].ID != "I1.F1" || summary.Findings[0].Summary != "timeouts rose" ||
		len(summary.Findings[0].Reactions) != 1 || summary.Findings[0].Reactions[0].Reaction != flow.ReactionMute {
		t.Fatalf("board watch summary = %+v", summary)
	}
	for _, f := range summary.Findings {
		if f.Details != "" || len(f.Evidence) != 0 || len(f.Attributes) != 0 || f.Component != "" {
			t.Fatalf("board carried finding evidence: %+v", f)
		}
	}
	if strings.Contains(body, "example.com/graphs") || strings.Contains(body, `"region"`) {
		t.Fatalf("board body carried finding evidence: %s", body)
	}

	full, _ := board("/v1/board?findings=full&workstream=default")
	if full.Count != 2 || full.Findings[0].Details != details || full.Findings[0].Evidence[0] != "https://example.com/graphs/1" ||
		full.Findings[0].Attributes["region"] != "eu" || len(full.Findings[0].Reactions) != 1 {
		t.Fatalf("full board watch = %+v", full)
	}
	eng.View(func(st *flow.State) {
		if w := st.Items["I1"].Watch; w.Count != 0 || w.Findings[0].Details != details {
			t.Fatalf("board views changed stored watch: %+v", w)
		}
	})

	for _, path := range []string{"/v1/board?findings=summary", "/v1/board?findings=full&findings=full"} {
		if resp, body := request(t, server, http.MethodGet, path); resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("%s returned %d: %s", path, resp.StatusCode, body)
		}
	}
}
