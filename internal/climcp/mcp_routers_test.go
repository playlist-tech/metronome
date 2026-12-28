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

func newRouterEnv(t *testing.T) (*clienv.Env, *flow.Engine) {
	t.Helper()
	config := flow.DefaultConfig()
	config.Operators = []string{"operator"}
	registry, err := (instance.Config{Commands: []instance.RegisteredCommand{
		{Name: "router", Kind: "route", Command: []string{"true"}, Actor: "operator", Params: []instance.Parameter{{Name: "team", Pattern: "[a-z]+"}}},
		{Name: "advice", Kind: "advise", Command: []string{"true"}, Actor: "operator"},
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
	service := api.NewService()
	service.Ready(engine, storage)
	return &clienv.Env{T: t, HTTP: &http.Client{Transport: clienv.HandlerTransport{Handler: service}}, Dir: t.TempDir()}, engine
}

func addRouter(t *testing.T, engine *flow.Engine) {
	t.Helper()
	spec := flow.DefaultRouteSpec()
	spec.Name, spec.Command, spec.Params = "owners", "router", map[string]string{"team": "data"}
	clienv.MustDispatch(t)(engine.AddRoute(t.Context(), "pat", "", "default", spec))
}

func storedRouter(engine *flow.Engine) *flow.StoredRoute {
	var found *flow.StoredRoute
	engine.View(func(st *flow.State) {
		if r := st.Workstreams["default"].Routes["owners"]; r != nil {
			copy := *r
			found = &copy
		}
	})
	return found
}

func TestMCPRouteListMatchesCLI(t *testing.T) {
	env, engine := newRouterEnv(t)
	empty := clienv.StartMCP(t, env.Deps(), clienv.MCPArgs("reader")...)
	if list := empty.OK("list_route", map[string]any{"workstream": "default"}, nil); strings.TrimSpace(list) != "[]" {
		t.Fatalf("list_route with no router: %s", list)
	}
	addRouter(t, engine)
	clienv.MustDispatch(t)(engine.PauseRoute(t.Context(), "pat", "", "default", "owners"))
	peer := clienv.StartMCP(t, env.Deps(), clienv.MCPArgs("reader")...)
	list := peer.OK("list_route", map[string]any{"workstream": "default"}, nil)
	cliList := env.OK("reader", "route", "list", "default", "--json")
	if !reflect.DeepEqual(clienv.DecodeAny(t, list), clienv.DecodeAny(t, cliList)) {
		t.Fatalf("list_route differs from the CLI:\nMCP: %s\nCLI: %s", list, cliList)
	}
	var views []api.RouteView
	if err := json.Unmarshal([]byte(list), &views); err != nil || len(views) != 1 || views[0].Command != "router" || views[0].Params["team"] != "data" ||
		views[0].Batch != flow.DefaultRouteBatch || views[0].Timeout != flow.DefaultRouteTimeout || !views[0].Paused || views[0].Revision == 0 {
		t.Fatalf("list_route lost fields: %s", list)
	}
	peer.Fails("list_route", map[string]any{"workstream": "bad/name"}, "invalid workstream name")
}

func TestMCPRouteWriteGating(t *testing.T) {
	writes := []string{"add_route", "set_route", "remove_route", "pause_route", "resume_route"}
	for _, write := range []bool{false, true} {
		env, _ := newRouterEnv(t)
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
		if !listed["list_route"] {
			t.Fatal("list_route missing")
		}
		for _, name := range writes {
			if listed[name] != write {
				t.Errorf("write=%t: %s listed %t", write, name, listed[name])
			}
		}
	}
}

func TestMCPRouteWrites(t *testing.T) {
	for _, test := range []struct {
		tool    string
		setup   bool
		args    map[string]any
		message []string
		check   func(*testing.T, *flow.Engine)
		status  string
	}{
		{
			tool: "add_route",
			args: map[string]any{"workstream": "default", "name": "owners", "command": "router", "params": map[string]any{"team": "data"}, "batch": 4, "timeout": "1m"},
			message: []string{`add router "owners" in workstream "default"?`, "Registered command: router", "Params: team=data", "Batch: 4", "Timeout: 1m",
				"Max failures: 5", "no Metronome credential", "hands it no ask"},
			check: func(t *testing.T, engine *flow.Engine) {
				if r := storedRouter(engine); r == nil || r.Batch != 4 || r.Timeout != "1m" || r.Params["team"] != "data" {
					t.Fatalf("added router: %+v", r)
				}
			},
			status: "added",
		},
		{
			tool: "set_route", setup: true,
			args:    map[string]any{"workstream": "default", "name": "owners", "concurrency": 2, "params": map[string]any{}},
			message: []string{`set router "owners" in workstream "default"?`, "Resulting router:", "Concurrency: 2", "Params: none", "Changed: params, concurrency"},
			check: func(t *testing.T, engine *flow.Engine) {
				if r := storedRouter(engine); r == nil || r.Concurrency != 2 || len(r.Params) != 0 {
					t.Fatalf("set router: %+v", r)
				}
			},
			status: "updated",
		},
		{
			tool: "pause_route", setup: true,
			args:    map[string]any{"workstream": "default", "name": "owners"},
			message: []string{`pause router "owners" in workstream "default"?`, "Paused: false"},
			check: func(t *testing.T, engine *flow.Engine) {
				if r := storedRouter(engine); r == nil || !r.Paused {
					t.Fatal("router not paused")
				}
			},
			status: "paused",
		},
		{
			tool: "resume_route", setup: true,
			args:    map[string]any{"workstream": "default", "name": "owners"},
			message: []string{`resume router "owners" in workstream "default"?`},
			check: func(t *testing.T, engine *flow.Engine) {
				if r := storedRouter(engine); r == nil || r.Paused {
					t.Fatal("router paused")
				}
			},
			status: "resumed",
		},
		{
			tool: "remove_route", setup: true,
			args:    map[string]any{"workstream": "default", "name": "owners"},
			message: []string{`remove router "owners" in workstream "default"?`},
			check: func(t *testing.T, engine *flow.Engine) {
				if storedRouter(engine) != nil {
					t.Fatal("router not removed")
				}
			},
			status: "removed",
		},
	} {
		for _, variant := range []string{"accept", "decline", "collaborator"} {
			t.Run(test.tool+"/"+variant, func(t *testing.T) {
				env, engine := newRouterEnv(t)
				if test.setup {
					addRouter(t, engine)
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

func TestMCPRouteValidation(t *testing.T) {
	env, engine := newRouterEnv(t)
	addRouter(t, engine)
	var forms atomic.Int32
	peer := clienv.StartMCPWith(t, env.Deps(), clienv.ConfirmingClient(t, func(*mcp.ElicitRequest) { forms.Add(1) }, nil), clienv.MCPArgs("pat", "--write")...)
	before := engine.LastSeq()
	peer.Fails("add_route", map[string]any{"workstream": "default", "name": "other", "command": "router", "batch": 0}, "batch must be 1 to 50")
	peer.Fails("add_route", map[string]any{"workstream": "default", "name": "owners", "command": "router"}, "already exists")
	peer.Fails("set_route", map[string]any{"workstream": "default", "name": "missing"}, "unknown router")
	peer.Fails("pause_route", map[string]any{"workstream": "default", "name": "missing"}, "unknown router")
	peer.Fails("add_route", map[string]any{"workstream": "default", "name": "other", "command": "sh -c x"}, "")
	if forms.Load() != 0 || engine.LastSeq() != before {
		t.Fatalf("invalid router input asked for confirmation or wrote: forms %d", forms.Load())
	}
}
