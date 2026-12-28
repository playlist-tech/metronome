package cli

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strings"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type routerRefInput struct {
	Workstream string `json:"workstream"`
	Name       string `json:"name" jsonschema:"router name"`
}

type routerFields struct {
	Params      *map[string]string `json:"params,omitempty" jsonschema:"parameters the registered command declares; on set, {} clears them"`
	Every       *string            `json:"every,omitempty" jsonschema:"longest wait between rounds as a positive whole-second Go duration (1m by default)"`
	Batch       *int               `json:"batch,omitempty" jsonschema:"asks handed to one command run, 1 to 50 (10 by default)"`
	Concurrency *int               `json:"concurrency,omitempty" jsonschema:"command runs at once, 1 to 4 (1 by default)"`
	Timeout     *string            `json:"timeout,omitempty" jsonschema:"per-run deadline as a Go duration from 1s to 30m (2m by default)"`
	MaxFailures *int               `json:"max_failures,omitempty" jsonschema:"failed rounds in a row before the loop stops, 1 to 20 (5 by default)"`
}

type addRouterInput struct {
	Workstream string `json:"workstream"`
	Name       string `json:"name" jsonschema:"router name"`
	Command    string `json:"command" jsonschema:"name of a command the operator registered for route; raw command lines are not accepted"`
	routerFields
}

type setRouterInput struct {
	Workstream string  `json:"workstream"`
	Name       string  `json:"name" jsonschema:"router name"`
	Command    *string `json:"command,omitempty" jsonschema:"name of a command the operator registered for route; raw command lines are not accepted"`
	routerFields
}

type routerPin struct {
	Workstream string
	Name       string
	Action     string
	Current    *flow.StoredRoute
	Result     *flow.RouteSpec
}

var routerCLI = map[string]string{
	"add":    "metronome route add WORKSTREAM NAME --command REGISTERED_COMMAND",
	"set":    "metronome route set WORKSTREAM NAME",
	"remove": "metronome route remove WORKSTREAM NAME",
	"pause":  "metronome route pause WORKSTREAM NAME",
	"resume": "metronome route resume WORKSTREAM NAME",
}

func (s *mcpSession) registerRouters(server *mcp.Server, readOnly *mcp.ToolAnnotations) {
	mcp.AddTool(server, &mcp.Tool{Name: "list_route", Annotations: readOnly,
		Description: "List a workstream's stored routers with their registered command, params, bounds and paused state, as `metronome route list --json` shows them."},
		func(ctx context.Context, _ *mcp.CallToolRequest, input listDispatchersInput) (*mcp.CallToolResult, any, error) {
			if !flow.ValidWorkstreamName(input.Workstream) {
				return s.fail(errors.New("invalid workstream name"))
			}
			var views []api.RouteView
			if err := s.app.client.Get(ctx, workstreamPath(input.Workstream)+"/routes", &views); err != nil {
				return s.fail(err)
			}
			return s.reply(views)
		})
	if !s.write {
		return
	}
	const owners = " Requires a workstream owner or operator."
	mcp.AddTool(server, confirmedWriteTool("add_route", "After the person confirms the full router, add a stored router that names a registered route command. Storing a router hands it no ask."+owners),
		confirmedToolWithCLI(s, "add_route", routerCLI["add"], prepareAddRouter, commitRouter))
	mcp.AddTool(server, confirmedWriteTool("set_route", "After the person confirms the full resulting router, change a stored router. Omitted fields keep their values."+owners),
		confirmedToolWithCLI(s, "set_route", routerCLI["set"], prepareSetRouter, commitRouter))
	for _, action := range []string{"remove", "pause", "resume"} {
		description := map[string]string{
			"remove": "After the person confirms, remove a stored router.",
			"pause":  "After the person confirms, pause a stored router.",
			"resume": "After the person confirms, resume a stored router, which also writes a new revision for it.",
		}[action]
		mcp.AddTool(server, confirmedWriteTool(action+"_route", description+owners),
			confirmedToolWithCLI(s, action+"_route", routerCLI[action], prepareRouterRef(action), commitRouter))
	}
}

func (o routerFields) patch(command *string) (flow.RoutePatch, error) {
	if err := registeredCommand(command); err != nil {
		return flow.RoutePatch{}, err
	}
	if err := wholeSeconds("every", o.Every); err != nil {
		return flow.RoutePatch{}, err
	}
	patch := flow.RoutePatch{Batch: o.Batch, Concurrency: o.Concurrency, Timeout: o.Timeout, MaxFailures: o.MaxFailures}
	patch.Command, patch.Every = command, o.Every
	if o.Params != nil {
		params := maps.Clone(*o.Params)
		if params == nil {
			params = map[string]string{}
		}
		patch.Params = &params
	}
	return patch, nil
}

func readRouter(ctx context.Context, client api.Client, ws, name string) (*flow.StoredRoute, error) {
	if !flow.ValidWorkstreamName(ws) || !flow.ValidWorkstreamName(name) {
		return nil, &flow.Error{Code: flow.CodeInvalid, Message: "invalid workstream or router name"}
	}
	if err := activeWorkstream(ctx, client, ws); err != nil {
		return nil, err
	}
	var views []api.RouteView
	if err := client.Get(ctx, workstreamPath(ws)+"/routes", &views); err != nil {
		return nil, err
	}
	for _, view := range views {
		if view.Name == name {
			stored := view.StoredRoute
			stored.Params = maps.Clone(stored.Params)
			return &stored, nil
		}
	}
	return nil, nil
}

func prepareAddRouter(ctx context.Context, client api.Client, _ string, input addRouterInput) (confirmation[routerPin], error) {
	patch, err := input.patch(&input.Command)
	if err != nil {
		return confirmation[routerPin]{}, err
	}
	current, err := readRouter(ctx, client, input.Workstream, input.Name)
	if err != nil {
		return confirmation[routerPin]{}, err
	}
	if current != nil {
		return confirmation[routerPin]{}, &flow.Error{Code: flow.CodeConflict, Message: "a stored loop with this name already exists"}
	}
	spec := flow.DefaultRouteSpec()
	spec.Name = input.Name
	patch.Apply(&spec)
	return routerConfirmation("add", input.Workstream, nil, &spec)
}

func prepareSetRouter(ctx context.Context, client api.Client, _ string, input setRouterInput) (confirmation[routerPin], error) {
	patch, err := input.patch(input.Command)
	if err != nil {
		return confirmation[routerPin]{}, err
	}
	current, err := readRouter(ctx, client, input.Workstream, input.Name)
	if err != nil {
		return confirmation[routerPin]{}, err
	}
	if current == nil {
		return confirmation[routerPin]{}, &flow.Error{Code: flow.CodeNotFound, Message: "unknown router"}
	}
	spec := current.RouteSpec
	spec.Params = maps.Clone(spec.Params)
	patch.Apply(&spec)
	return routerConfirmation("set", input.Workstream, current, &spec)
}

func prepareRouterRef(action string) func(context.Context, api.Client, string, routerRefInput) (confirmation[routerPin], error) {
	return func(ctx context.Context, client api.Client, _ string, input routerRefInput) (confirmation[routerPin], error) {
		current, err := readRouter(ctx, client, input.Workstream, input.Name)
		if err != nil {
			return confirmation[routerPin]{}, err
		}
		if current == nil {
			return confirmation[routerPin]{}, &flow.Error{Code: flow.CodeNotFound, Message: "unknown router"}
		}
		return routerConfirmation(action, input.Workstream, current, nil)
	}
}

func routerConfirmation(action, ws string, current *flow.StoredRoute, result *flow.RouteSpec) (confirmation[routerPin], error) {
	pin := routerPin{Workstream: ws, Action: action, Current: current, Result: result}
	shown := result
	if current != nil {
		pin.Name = current.Name
		if shown == nil {
			shown = &current.RouteSpec
		}
	}
	if result != nil {
		pin.Name = result.Name
		if err := result.Validate(); err != nil {
			return confirmation[routerPin]{}, err
		}
	}
	var text strings.Builder
	fmt.Fprintf(&text, "%s router %q in workstream %q?\n", action, pin.Name, ws)
	if result != nil && action != "add" {
		text.WriteString("Resulting router:\n")
	}
	text.WriteString(routerText(*shown))
	if action == "add" || action == "set" {
		text.WriteString("\nThe command gets no Metronome credential, and storing the router hands it no ask")
	}
	if current != nil {
		fmt.Fprintf(&text, "\nCurrent revision: %d\nPaused: %t", current.Revision, current.Paused)
	}
	if action == "set" && current != nil {
		changed := routerChanges(current.RouteSpec, *result)
		if len(changed) != 0 {
			fmt.Fprintf(&text, "\nChanged: %s", strings.Join(changed, ", "))
		} else {
			text.WriteString("\nChanged: nothing")
		}
	}
	return confirmation[routerPin]{pin: pin, message: text.String()}, nil
}

func routerText(spec flow.RouteSpec) string {
	params := "none"
	if len(spec.Params) != 0 {
		params = loopParamsText(spec.Params)
	}
	return fmt.Sprintf("Registered command: %s\nParams: %s\nInterval (every): %s\nBatch: %d\nConcurrency: %d\nTimeout: %s\nMax failures: %d",
		spec.Command, params, spec.Every, spec.Batch, spec.Concurrency, spec.Timeout, spec.MaxFailures)
}

func routerChanges(before, after flow.RouteSpec) []string {
	var changed []string
	for _, field := range []struct {
		name string
		same bool
	}{
		{"command", before.Command == after.Command}, {"params", maps.Equal(before.Params, after.Params)},
		{"every", before.Every == after.Every}, {"batch", before.Batch == after.Batch}, {"concurrency", before.Concurrency == after.Concurrency},
		{"timeout", before.Timeout == after.Timeout}, {"max_failures", before.MaxFailures == after.MaxFailures},
	} {
		if !field.same {
			changed = append(changed, field.name)
		}
	}
	return changed
}

func commitRouter(ctx context.Context, client api.Client, _ string, pin routerPin, _, nonce string) (any, error) {
	path := workstreamPath(pin.Workstream) + "/routes/" + escapePathSegment(pin.Name)
	var payload any = struct{}{}
	switch pin.Action {
	case "add":
		path, payload = workstreamPath(pin.Workstream)+"/routes", *pin.Result
	case "set":
		spec := *pin.Result
		params := maps.Clone(spec.Params)
		if params == nil {
			params = map[string]string{}
		}
		patch := flow.RoutePatch{Batch: &spec.Batch, Concurrency: &spec.Concurrency, Timeout: &spec.Timeout, MaxFailures: &spec.MaxFailures}
		patch.Command, patch.Every, patch.Params = &spec.Command, &spec.Every, &params
		payload = patch
	default:
		path += "/" + pin.Action
	}
	var result flow.Result
	if err := client.Post(ctx, path, "mcp-confirm:"+nonce, payload, &result); err != nil {
		return nil, err
	}
	output := mcpCommitResult(result)
	if len(result.Events) != 0 {
		output["status"] = map[string]string{"add": "added", "set": "updated", "remove": "removed", "pause": "paused", "resume": "resumed"}[pin.Action]
	}
	if pin.Action != "remove" {
		view, err := readRouter(ctx, client, pin.Workstream, pin.Name)
		if err != nil {
			return nil, err
		}
		output["router"] = view
	}
	return output, nil
}
