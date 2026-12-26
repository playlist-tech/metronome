package climcp_test

import (
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestMCPPreviewTakeBackHandoffReadsWithoutWriting(t *testing.T) {
	env, engine := clienv.NewWriteEnv(t)
	check := func(result flow.Result, err error) { t.Helper(); clienv.MustWrite(t, result, err) }
	check(engine.SyncBacklog(t.Context(), "pat", "", "default", []flow.BacklogItem{{Ref: "ACME-1", Title: "Export", Owner: "pat"}}))
	check(engine.Assign(t.Context(), "pat", "", "I1", "laptop"))
	check(engine.HandOff(t.Context(), "pat", "", "laptop", "cloud", "", "", false))
	var posts atomic.Int32
	transport := env.HTTP.Transport
	env.HTTP.Transport = clienv.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Method != http.MethodGet {
			posts.Add(1)
		}
		return transport.RoundTrip(req)
	})
	peer := clienv.StartMCP(t, env.Deps(), clienv.MCPArgs("pat")...)
	before := engine.LastSeq()
	var preview flow.TakeBackPreview
	peer.OK("preview_take_back_handoff", map[string]any{"handoff_id": "H1"}, &preview)
	if len(preview.Items) != 1 || preview.Items[0].ID != "I1" || preview.Items[0].Restored == nil || preview.Items[0].Restored.Runner != "laptop" {
		t.Fatalf("preview = %+v", preview)
	}
	peer.Fails("preview_take_back_handoff", map[string]any{"handoff_id": " "}, "handoff_id is required")
	if posts.Load() != 0 || engine.LastSeq() != before || peer.Close() != 0 {
		t.Fatal("preview wrote", posts.Load(), peer.Stderr.String())
	}
}

func TestMCPReportFeatureFlagRolledOutConfirmsBeforePosting(t *testing.T) {
	for _, variant := range []string{"decline", "accept"} {
		t.Run(variant, func(t *testing.T) {
			env, engine := clienv.NewWriteEnv(t)
			clienv.MustWrite(t, flow.Result{}, func() error {
				_, err := engine.SyncBacklog(t.Context(), "pat", "", "default", []flow.BacklogItem{{Ref: "ACME-1", Title: "Export", Owner: "pat"}})
				return err
			}())
			var posts atomic.Int32
			var path string
			transport := env.HTTP.Transport
			env.HTTP.Transport = clienv.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
				if req.Method == http.MethodPost {
					posts.Add(1)
					path = req.URL.Path
					if !strings.HasPrefix(req.Header.Get("Idempotency-Key"), "mcp-confirm:") {
						t.Errorf("request headers: %v", req.Header)
					}
				}
				return transport.RoundTrip(req)
			})
			var forms atomic.Int32
			options := clienv.ConfirmingClient(t, func(req *mcp.ElicitRequest) {
				forms.Add(1)
				if !strings.Contains(req.Params.Message, "fully rolled out") || !strings.Contains(req.Params.Message, "I1") {
					t.Errorf("form = %s", req.Params.Message)
				}
			}, func() *mcp.ElicitResult {
				if variant == "decline" {
					return &mcp.ElicitResult{Action: "decline"}
				}
				return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"confirm": true}}
			})
			peer := clienv.StartMCPWith(t, env.Deps(), options, clienv.MCPArgs("pat", "--write")...)
			before := engine.LastSeq()
			result, err := peer.Session.CallTool(t.Context(), &mcp.CallToolParams{Name: "report_feature_flag_rolled_out", Arguments: map[string]any{"item_id": "I1"}})
			if err != nil || forms.Load() != 1 {
				t.Fatal(err, forms.Load())
			}
			if variant == "decline" {
				if posts.Load() != 0 || engine.LastSeq() != before {
					t.Fatal("declined confirmation wrote")
				}
				return
			}
			if posts.Load() != 1 || path != "/v1/items/I1/feature-flag-rolled-out" {
				t.Fatal(posts.Load(), path)
			}
			if !result.IsError || engine.LastSeq() != before {
				t.Fatalf("result = %+v", result)
			}
			if engine.LastSeq() != before {
				t.Fatal("a non-cleanup item recorded a rollout")
			}
		})
	}
}
