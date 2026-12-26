package cli

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func zeroArguments(t *testing.T, schema any) map[string]any {
	t.Helper()
	data, err := json.Marshal(schema)
	if err != nil {
		t.Fatal(err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(data, &parsed); err != nil {
		t.Fatal(err)
	}
	return zeroObject(parsed)
}

func zeroObject(schema map[string]any) map[string]any {
	properties, _ := schema["properties"].(map[string]any)
	required, _ := schema["required"].([]any)
	object := map[string]any{}
	for _, name := range required {
		property, _ := properties[name.(string)].(map[string]any)
		kind, _ := property["type"].(string)
		if kinds, ok := property["type"].([]any); ok {
			for _, candidate := range kinds {
				if candidate != "null" {
					kind, _ = candidate.(string)
				}
			}
		}
		switch kind {
		case "string":
			object[name.(string)] = "x"
		case "integer", "number":
			object[name.(string)] = 1
		case "boolean":
			object[name.(string)] = false
		case "array":
			object[name.(string)] = []any{}
		default:
			object[name.(string)] = zeroObject(property)
		}
	}
	return object
}

func TestMCPHeldRunRefusesEveryRouteWrite(t *testing.T) {
	for _, scope := range []string{"held run", "runner", "read-only"} {
		t.Run(scope, func(t *testing.T) {
			session := &mcpSession{app: &app{client: &api.Client{HTTP: &http.Client{Transport: forbiddenInboxTransport{t}}}}, write: true, runs: map[string]*heldRun{}}
			want := "inbox writes require metronome mcp --write without a runner or run token"
			switch scope {
			case "held run":
				session.runs["R1"] = &heldRun{}
				want = "holds a run"
			case "runner":
				session.runner = "laptop"
			}
			server := mcp.NewServer(&mcp.Implementation{Name: "test"}, nil)
			session.registerWorkstreamSettings(server)
			session.registerWorkstreamWrites(server)
			session.registerItemRouteWrites(server)
			if scope == "read-only" {
				session.write = false
			}
			serverTransport, clientTransport := mcp.NewInMemoryTransports()
			if _, err := server.Connect(t.Context(), serverTransport, nil); err != nil {
				t.Fatal(err)
			}
			client, err := mcp.NewClient(&mcp.Implementation{Name: "client"}, nil).Connect(t.Context(), clientTransport, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer client.Close()
			tools, err := client.ListTools(t.Context(), nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(tools.Tools) != 49 {
				t.Fatalf("registered %d route write tools", len(tools.Tools))
			}
			for _, tool := range tools.Tools {
				result, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: tool.Name, Arguments: zeroArguments(t, tool.InputSchema)})
				if err != nil || result == nil || !result.IsError || !strings.Contains(result.Content[0].(*mcp.TextContent).Text, want) {
					t.Errorf("%s: got %+v, %v; want refusal %q", tool.Name, result, err, want)
				}
			}
		})
	}
}
