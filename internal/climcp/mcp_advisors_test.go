package climcp_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/instance"
	"github.com/jystringfellow/metronome/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func newAdvisorEnv(t *testing.T) (*clienv.Env, *flow.Engine) {
	t.Helper()
	config := flow.DefaultConfig()
	config.Operators = []string{"operator"}
	registry, err := (instance.Config{Commands: []instance.RegisteredCommand{
		{Name: "advice", Kind: "advise", Command: []string{"true"}, Actor: "operator", Params: []instance.Parameter{{Name: "model", Pattern: "[a-z]+"}}},
		{Name: "chat", Kind: "publish", Command: []string{"true"}},
	}}).LoopPolicy(nil)
	if err != nil {
		t.Fatal(err)
	}
	config.Loops = registry
	storage := store.NewMemory()
	engine, err := flow.NewEngine(t.Context(), config, storage, nil)
	if err != nil {
		t.Fatal(err)
	}
	clienv.MustDispatch(t)(engine.SeedOwners(t.Context(), "operator", map[string][]string{"default": {"pat"}}))
	clienv.MustDispatch(t)(engine.AddCollaborator(t.Context(), "pat", "", "default", "lee"))
	mode := flow.RecommendationRecord
	clienv.MustDispatch(t)(engine.SetWorkstreamRecommendation(t.Context(), "pat", "", "default", flow.PartialRecommendationSettings{Mode: &mode}))
	service := api.NewService()
	service.Ready(engine, storage)
	return &clienv.Env{T: t, HTTP: &http.Client{Transport: clienv.HandlerTransport{Handler: service}}, Dir: t.TempDir()}, engine
}

func addAdvice(t *testing.T, engine *flow.Engine) {
	t.Helper()
	spec := flow.DefaultAdvisorSpec()
	spec.Name, spec.Command, spec.Params = "advice", "advice", map[string]string{"model": "small"}
	clienv.MustDispatch(t)(engine.AddAdvisor(t.Context(), "pat", "", "default", spec))
}

func storedAdvice(engine *flow.Engine) *flow.StoredAdvisor {
	var found *flow.StoredAdvisor
	engine.View(func(st *flow.State) {
		if a := st.Workstreams["default"].Advisors["advice"]; a != nil {
			copy := *a
			found = &copy
		}
	})
	return found
}

func TestMCPAdvisorListMatchesCLI(t *testing.T) {
	env, engine := newAdvisorEnv(t)
	addAdvice(t, engine)
	clienv.MustDispatch(t)(engine.PauseAdvisor(t.Context(), "pat", "", "default", "advice"))
	peer := clienv.StartMCP(t, env.Deps(), clienv.MCPArgs("reader")...)
	list := peer.OK("list_advisors", map[string]any{"workstream": "default"}, nil)
	cliList := env.OK("reader", "advisor", "list", "default", "--json")
	if !reflect.DeepEqual(clienv.DecodeAny(t, list), clienv.DecodeAny(t, cliList)) {
		t.Fatalf("list_advisors differs from the CLI:\nMCP: %s\nCLI: %s", list, cliList)
	}
	var views []api.AdvisorView
	if err := json.Unmarshal([]byte(list), &views); err != nil || len(views) != 1 || views[0].Command != "advice" || views[0].Params["model"] != "small" ||
		views[0].Batch != flow.DefaultAdvisorBatch || views[0].Timeout != flow.DefaultAdvisorTimeout || !views[0].Paused || views[0].Revision == 0 {
		t.Fatalf("list_advisors lost fields: %s", list)
	}
	peer.Fails("list_advisors", map[string]any{"workstream": "bad/name"}, "invalid workstream name")
}

func TestMCPAdvisorWriteGating(t *testing.T) {
	writes := []string{"add_advisor", "set_advisor", "remove_advisor", "pause_advisor", "resume_advisor"}
	for _, write := range []bool{false, true} {
		env, _ := newAdvisorEnv(t)
		args := clienv.MCPArgs("pat")
		if write {
			args = clienv.MCPArgs("pat", "--write")
		}
		peer := clienv.StartMCP(t, env.Deps(), args...)
		tools, err := peer.Session.ListTools(t.Context(), nil)
		if err != nil {
			t.Fatal(err)
		}
		listed := map[string]bool{}
		for _, tool := range tools.Tools {
			listed[tool.Name] = true
		}
		if !listed["list_advisors"] {
			t.Fatal("list_advisors missing")
		}
		for _, name := range writes {
			if listed[name] != write {
				t.Errorf("write=%t: %s listed %t", write, name, listed[name])
			}
		}
	}
}

func TestMCPAdvisorWrites(t *testing.T) {
	for _, test := range []struct {
		tool    string
		setup   bool
		args    map[string]any
		message []string
		check   func(*testing.T, *flow.Engine)
		status  string
	}{
		{
			tool: "add_advisor",
			args: map[string]any{"workstream": "default", "name": "advice", "command": "advice", "params": map[string]any{"model": "small"}, "batch": 4, "recheck": "6h"},
			message: []string{`add advisor "advice" in workstream "default"?`, "Registered command: advice", "Params: model=small", "Batch: 4", "Timeout: 2m",
				"Recheck: 6h", "no Metronome credential"},
			check: func(t *testing.T, engine *flow.Engine) {
				if a := storedAdvice(engine); a == nil || a.Batch != 4 || a.Recheck != "6h" || a.Params["model"] != "small" {
					t.Fatalf("added advisor: %+v", a)
				}
			},
			status: "added",
		},
		{
			tool: "set_advisor", setup: true,
			args:    map[string]any{"workstream": "default", "name": "advice", "concurrency": 2, "params": map[string]any{}},
			message: []string{`set advisor "advice" in workstream "default"?`, "Resulting advisor:", "Concurrency: 2", "Params: none", "Changed: params, concurrency"},
			check: func(t *testing.T, engine *flow.Engine) {
				if a := storedAdvice(engine); a == nil || a.Concurrency != 2 || len(a.Params) != 0 {
					t.Fatalf("set advisor: %+v", a)
				}
			},
			status: "updated",
		},
		{
			tool: "pause_advisor", setup: true,
			args:    map[string]any{"workstream": "default", "name": "advice"},
			message: []string{`pause advisor "advice" in workstream "default"?`, "Paused: false"},
			check: func(t *testing.T, engine *flow.Engine) {
				if a := storedAdvice(engine); a == nil || !a.Paused {
					t.Fatal("advisor not paused")
				}
			},
			status: "paused",
		},
		{
			tool: "resume_advisor", setup: true,
			args:    map[string]any{"workstream": "default", "name": "advice"},
			message: []string{`resume advisor "advice" in workstream "default"?`},
			check: func(t *testing.T, engine *flow.Engine) {
				if a := storedAdvice(engine); a == nil || a.Paused {
					t.Fatal("advisor paused")
				}
			},
			status: "resumed",
		},
		{
			tool: "remove_advisor", setup: true,
			args:    map[string]any{"workstream": "default", "name": "advice"},
			message: []string{`remove advisor "advice" in workstream "default"?`},
			check: func(t *testing.T, engine *flow.Engine) {
				if storedAdvice(engine) != nil {
					t.Fatal("advisor not removed")
				}
			},
			status: "removed",
		},
	} {
		for _, variant := range []string{"accept", "decline", "collaborator"} {
			t.Run(test.tool+"/"+variant, func(t *testing.T) {
				env, engine := newAdvisorEnv(t)
				if test.setup {
					addAdvice(t, engine)
				}
				var forms atomic.Int32
				options := clienv.ConfirmingClient(t, func(req *mcp.ElicitRequest) {
					forms.Add(1)
					for _, part := range test.message {
						if !strings.Contains(req.Params.Message, part) {
							t.Errorf("confirmation missing %q:\n%s", part, req.Params.Message)
						}
					}
				}, func() *mcp.ElicitResult {
					if variant == "decline" {
						return &mcp.ElicitResult{Action: "decline"}
					}
					return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"confirm": true}}
				})
				actor := "pat"
				if variant == "collaborator" {
					actor = "lee"
				}
				peer := clienv.StartMCPWith(t, env.Deps(), options, clienv.MCPArgs(actor, "--write")...)
				before := engine.LastSeq()
				result, err := peer.Session.CallTool(t.Context(), &mcp.CallToolParams{Name: test.tool, Arguments: test.args})
				if err != nil {
					t.Fatal(err)
				}
				text := ""
				if len(result.Content) == 1 {
					text = result.Content[0].(*mcp.TextContent).Text
				}
				switch variant {
				case "accept":
					output, _ := result.StructuredContent.(map[string]any)
					if result.IsError || forms.Load() != 1 || output["status"] != test.status {
						t.Fatalf("accept: %s", text)
					}
					test.check(t, engine)
				case "decline":
					if result.IsError || !strings.Contains(text, "declined") || engine.LastSeq() != before {
						t.Fatalf("decline: %s", text)
					}
				case "collaborator":
					clienv.AssertToolError(t, result, err, "forbidden", 403)
					if !strings.Contains(text, "owner or operator") || engine.LastSeq() != before {
						t.Fatalf("collaborator: %s", text)
					}
				}
			})
		}
	}
}

func TestMCPAdvisorValidation(t *testing.T) {
	env, engine := newAdvisorEnv(t)
	addAdvice(t, engine)
	var forms atomic.Int32
	peer := clienv.StartMCPWith(t, env.Deps(), clienv.ConfirmingClient(t, func(*mcp.ElicitRequest) { forms.Add(1) }, nil), clienv.MCPArgs("pat", "--write")...)
	before := engine.LastSeq()
	peer.Fails("add_advisor", map[string]any{"workstream": "default", "name": "other", "command": "advice", "batch": 0}, "batch must be 1 to 50")
	peer.Fails("add_advisor", map[string]any{"workstream": "default", "name": "advice", "command": "advice"}, "already exists")
	peer.Fails("set_advisor", map[string]any{"workstream": "default", "name": "missing"}, "unknown advisor")
	peer.Fails("add_advisor", map[string]any{"workstream": "default", "name": "other", "command": "sh -c x"}, "")
	if forms.Load() != 0 || engine.LastSeq() != before {
		t.Fatalf("invalid advisor input asked for confirmation or wrote: forms %d", forms.Load())
	}
}
