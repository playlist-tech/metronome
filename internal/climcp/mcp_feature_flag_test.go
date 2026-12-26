package climcp_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jystringfellow/metronome/internal/cli"
	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type featureFlagFieldOutput struct {
	Field  string `json:"field"`
	Value  any    `json:"value"`
	Source string `json:"source"`
}

func featureFlagOutputField(t *testing.T, fields []featureFlagFieldOutput, name string) featureFlagFieldOutput {
	t.Helper()
	for _, field := range fields {
		if field.Field == name {
			return field
		}
	}
	t.Fatalf("no field %s in %+v", name, fields)
	return featureFlagFieldOutput{}
}

func TestMCPGetFeatureFlagReportsResolvedValuesAndSources(t *testing.T) {
	env, engine := clienv.NewDispatcherEnv(t)
	clienv.MustDispatch(t)(engine.SetFeatureFlagSettings(t.Context(), "pat", "", "default", flow.PartialFeatureFlagSettings{
		Read: flow.PartialFeatureFlagAction{Enabled: new(true), At: new(flow.FeatureFlagAtReleaseFinished), Environments: &[]string{"staging", "production"}},
	}))
	peer := clienv.StartMCP(t, env.Deps(), clienv.MCPArgs("reader")...)
	tools, err := peer.Session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools.Tools {
		if tool.Name == "set_feature_flag" {
			t.Fatal("set_feature_flag exposed without --write")
		}
		if tool.Name == "get_feature_flag" && (tool.Annotations == nil || !tool.Annotations.ReadOnlyHint) {
			t.Fatal("get_feature_flag is not read-only")
		}
	}
	var output struct {
		Workstream string                   `json:"workstream"`
		Fields     []featureFlagFieldOutput `json:"fields"`
	}
	peer.OK("get_feature_flag", map[string]any{"workstream": "default"}, &output)
	if output.Workstream != "default" || len(output.Fields) != 21 {
		t.Fatalf("output = %+v", output)
	}
	if f := featureFlagOutputField(t, output.Fields, "feature_flag.read.at"); f.Value != "release_finished" || f.Source != flow.SettingSourceWorkstream {
		t.Fatalf("read.at = %+v", f)
	}
	if f := featureFlagOutputField(t, output.Fields, "feature_flag.read.environments"); !reflect.DeepEqual(f.Value, []any{"staging", "production"}) || f.Source != flow.SettingSourceWorkstream {
		t.Fatalf("read.environments = %+v", f)
	}
	if f := featureFlagOutputField(t, output.Fields, "feature_flag.change.enabled"); f.Value != false || f.Source != flow.SettingSourceBuiltIn {
		t.Fatalf("change.enabled = %+v", f)
	}
	peer.Fails("get_feature_flag", map[string]any{"workstream": "bad/name"}, "invalid workstream name")
	peer.Fails("get_feature_flag", map[string]any{"workstream": "missing"}, "unknown workstream")
}

func TestMCPSetFeatureFlagRequiresWrite(t *testing.T) {
	env, engine := clienv.NewDispatcherEnv(t)
	peer := clienv.StartMCP(t, env.Deps(), clienv.MCPArgs("pat")...)
	before := engine.LastSeq()
	res, err := peer.Session.CallTool(t.Context(), &mcp.CallToolParams{Name: "set_feature_flag", Arguments: map[string]any{"workstream": "default", "exposure_wait": false}})
	if err == nil && (res == nil || !res.IsError) {
		t.Fatal("set_feature_flag callable without --write", res)
	}
	if engine.LastSeq() != before {
		t.Fatal("read-only session wrote")
	}
	write := clienv.StartMCP(t, env.Deps(), clienv.MCPArgs("pat", "--write")...)
	tools, err := write.Session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, tool := range tools.Tools {
		if tool.Name == "set_feature_flag" {
			found = true
			schema, _ := json.Marshal(tool.InputSchema)
			if tool.Annotations == nil || tool.Annotations.DestructiveHint == nil || !*tool.Annotations.DestructiveHint || !strings.Contains(tool.Description, "owner or operator") ||
				!strings.Contains(string(schema), `"exposure_wait"`) || !strings.Contains(string(schema), `"environments"`) {
				t.Fatalf("set_feature_flag = %+v %s", tool, schema)
			}
		}
	}
	if !found {
		t.Fatal("set_feature_flag missing with --write")
	}
}

func TestMCPSetFeatureFlagRefusesARunToken(t *testing.T) {
	t.Setenv("METRONOME_RUN_TOKEN", "present")
	env, engine := clienv.NewDispatcherEnv(t)
	before := engine.LastSeq()
	var out, diagnostics bytes.Buffer
	if code := cli.RunWithDeps(t.Context(), clienv.MCPArgs("pat", "--write"), &out, &diagnostics, env.Deps()); code != 2 || out.Len() != 0 || !strings.Contains(diagnostics.String(), "run token") {
		t.Fatal(code, out.String(), diagnostics.String())
	}
	if engine.LastSeq() != before {
		t.Fatal("a run token reached the engine")
	}
}

func TestMCPSetFeatureFlagWrites(t *testing.T) {
	args := map[string]any{"workstream": "default", "read": map[string]any{"enabled": true, "at": "release_finished", "environments": []string{"staging"}}, "exposure_wait": false}
	for _, variant := range []string{"accept", "decline", "stale", "no form", "non-owner", "collaborator", "invalid"} {
		t.Run(variant, func(t *testing.T) {
			env, engine := clienv.NewDispatcherEnv(t)
			var forms, posts atomic.Int32
			transport := env.HTTP.Transport
			env.HTTP.Transport = clienv.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
				if req.Method == http.MethodPost {
					posts.Add(1)
				}
				return transport.RoundTrip(req)
			})
			options := clienv.ConfirmingClient(t, func(req *mcp.ElicitRequest) {
				forms.Add(1)
				for _, part := range []string{`set feature_flag settings in workstream "default"?`, `"at":"release_finished"`, "Current values:", "feature_flag.read.enabled: false (built_in)"} {
					if !strings.Contains(req.Params.Message, part) {
						t.Errorf("confirmation missing %q:\n%s", part, req.Params.Message)
					}
				}
				if variant == "stale" {
					clienv.MustDispatch(t)(engine.SetFeatureFlagSettings(t.Context(), "pat", "", "default", flow.PartialFeatureFlagSettings{ExposureWait: new(false)}))
				}
			}, func() *mcp.ElicitResult {
				if variant == "decline" {
					return &mcp.ElicitResult{Action: "decline"}
				}
				return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"confirm": true}}
			})
			actor := "pat"
			if variant == "non-owner" || variant == "collaborator" {
				actor = "sam"
			}
			if variant == "collaborator" {
				clienv.MustDispatch(t)(engine.AddCollaborator(t.Context(), "pat", "", "default", actor))
			}
			if variant == "no form" {
				options = clienv.MCPClientOptions{}
			}
			input := args
			if variant == "invalid" {
				input = map[string]any{"workstream": "default", "read": map[string]any{"at": "backlog"}}
			}
			peer := clienv.StartMCPWith(t, env.Deps(), options, clienv.MCPArgs(actor, "--write")...)
			before := engine.LastSeq()
			result, err := peer.Session.CallTool(t.Context(), &mcp.CallToolParams{Name: "set_feature_flag", Arguments: input})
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
				if result.IsError || forms.Load() != 1 || posts.Load() != 1 || output["changed"] != true || output["status"] != "updated" || output["feature_flag"] == nil {
					t.Fatalf("accept: %s (forms %d, posts %d)", text, forms.Load(), posts.Load())
				}
				var view flow.WorkstreamView
				engine.View(func(st *flow.State) {
					for _, v := range st.WorkstreamViews() {
						if v.Name == "default" {
							view = v
						}
					}
				})
				if !view.FeatureFlag.Read.Enabled || view.FeatureFlag.Read.At != "release_finished" || view.Sources["feature_flag.read.at"] != flow.SettingSourceWorkstream {
					t.Fatalf("settings not applied: %+v", view.FeatureFlag)
				}
				if engine.LastSeq() != before+1 {
					t.Fatalf("events written: %d", engine.LastSeq()-before)
				}
			case "decline":
				if result.IsError || !strings.Contains(text, "declined") || posts.Load() != 0 || engine.LastSeq() != before {
					t.Fatalf("decline: %s", text)
				}
			case "stale":
				clienv.AssertToolError(t, result, err, "conflict", 409)
				if posts.Load() != 0 || engine.LastSeq() != before+1 {
					t.Fatalf("stale confirmation wrote: %s (posts %d)", text, posts.Load())
				}
			case "no form":
				if !result.IsError || !strings.Contains(text, "metronome workstream set WORKSTREAM --feature-flag FILE") || posts.Load() != 0 || engine.LastSeq() != before {
					t.Fatalf("no form: %s", text)
				}
			case "non-owner", "collaborator":
				clienv.AssertToolError(t, result, err, "forbidden", 403)
				if !strings.Contains(text, "owner or operator") || engine.LastSeq() != before {
					t.Fatalf("non-owner: %s", text)
				}
			case "invalid":
				if !result.IsError || !strings.Contains(text, "feature_flag read at must be one of") || forms.Load() != 0 || posts.Load() != 0 || engine.LastSeq() != before {
					t.Fatalf("invalid: %s", text)
				}
			}
		})
	}
}

func TestMCPSetFeatureFlagOperatorAndEmptyInput(t *testing.T) {
	env, engine := clienv.NewDispatcherEnv(t)
	peer := clienv.StartMCPWith(t, env.Deps(), clienv.ConfirmingClient(t, nil, nil), clienv.MCPArgs("operator", "--write")...)
	before := engine.LastSeq()
	peer.Fails("set_feature_flag", map[string]any{"workstream": "default"}, "no feature_flag settings given")
	if engine.LastSeq() != before {
		t.Fatal("an empty call wrote")
	}
	var output map[string]any
	peer.OK("set_feature_flag", map[string]any{"workstream": "default", "change": map[string]any{"enabled": true, "at": "release_finished", "environments": []string{"staging"}}}, &output)
	if output["status"] != "updated" || engine.LastSeq() != before+1 {
		t.Fatal(output)
	}
}

func TestMCPSetFeatureFlagRefusesWhatTheServerRefusesBeforeTheForm(t *testing.T) {
	for name, tc := range map[string]struct {
		input map[string]any
		want  string
	}{
		"bad at":                     {map[string]any{"read": map[string]any{"at": "backlog"}}, "feature_flag read at must be one of"},
		"enabled without at":         {map[string]any{"read": map[string]any{"enabled": true}}, "feature_flag read is on and needs at"},
		"bad environment":            {map[string]any{"read": map[string]any{"environments": []string{"Not Valid"}}}, "environment"},
		"exposure wait precondition": {map[string]any{"exposure_wait": true}, "exposure_wait needs read on"},
	} {
		t.Run(name, func(t *testing.T) {
			env, engine := clienv.NewDispatcherEnv(t)
			var forms, posts atomic.Int32
			transport := env.HTTP.Transport
			env.HTTP.Transport = clienv.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
				if req.Method == http.MethodPost {
					posts.Add(1)
				}
				return transport.RoundTrip(req)
			})
			options := clienv.ConfirmingClient(t, func(*mcp.ElicitRequest) { forms.Add(1) }, nil)
			peer := clienv.StartMCPWith(t, env.Deps(), options, clienv.MCPArgs("pat", "--write")...)
			before := engine.LastSeq()
			tc.input["workstream"] = "default"
			result, err := peer.Session.CallTool(t.Context(), &mcp.CallToolParams{Name: "set_feature_flag", Arguments: tc.input})
			if err != nil {
				t.Fatal(err)
			}
			text := ""
			if len(result.Content) == 1 {
				text = result.Content[0].(*mcp.TextContent).Text
			}
			if !result.IsError || !strings.Contains(text, tc.want) || forms.Load() != 0 || posts.Load() != 0 || engine.LastSeq() != before {
				t.Fatalf("%s (forms %d, posts %d, events %d)", text, forms.Load(), posts.Load(), engine.LastSeq()-before)
			}
		})
	}
}

func TestMCPSetFeatureFlagReportsACommittedWriteWhenTheReadBackFails(t *testing.T) {
	env, engine := clienv.NewDispatcherEnv(t)
	var posted atomic.Bool
	transport := env.HTTP.Transport
	env.HTTP.Transport = clienv.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.Method == http.MethodGet && posted.Load() {
			return nil, errors.New("read-back unavailable")
		}
		resp, err := transport.RoundTrip(req)
		if req.Method == http.MethodPost && err == nil {
			posted.Store(true)
		}
		return resp, err
	})
	options := clienv.ConfirmingClient(t, nil, nil)
	peer := clienv.StartMCPWith(t, env.Deps(), options, clienv.MCPArgs("pat", "--write")...)
	before := engine.LastSeq()
	result, err := peer.Session.CallTool(t.Context(), &mcp.CallToolParams{Name: "set_feature_flag", Arguments: map[string]any{"workstream": "default", "change": map[string]any{"enabled": true, "at": "release_finished", "environments": []string{"staging"}}}})
	if err != nil {
		t.Fatal(err)
	}
	output, _ := result.StructuredContent.(map[string]any)
	if result.IsError || !posted.Load() || output["status"] != "updated" || output["changed"] != true || output["feature_flag"] != nil || engine.LastSeq() != before+1 {
		t.Fatalf("%+v (posted %v, events %d)", result, posted.Load(), engine.LastSeq()-before)
	}
}
