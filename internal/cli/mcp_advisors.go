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

type advisorRefInput struct {
	Workstream string `json:"workstream"`
	Name       string `json:"name" jsonschema:"advisor name"`
}

type advisorFields struct {
	Params      *map[string]string `json:"params,omitempty" jsonschema:"parameters the registered command declares; on set, {} clears them"`
	Every       *string            `json:"every,omitempty" jsonschema:"longest wait between rounds as a positive whole-second Go duration (1m by default); a change on the server starts a round sooner"`
	Batch       *int               `json:"batch,omitempty" jsonschema:"asks handed to one command run, 1 to 50 (10 by default)"`
	Concurrency *int               `json:"concurrency,omitempty" jsonschema:"command runs at once, 1 to 4 (1 by default)"`
	Timeout     *string            `json:"timeout,omitempty" jsonschema:"per-run deadline as a Go duration from 1s to 30m (2m by default)"`
	MaxFailures *int               `json:"max_failures,omitempty" jsonschema:"failed rounds in a row before the loop stops, 1 to 20 (5 by default)"`
	Recheck     *string            `json:"recheck,omitempty" jsonschema:"offer an unchanged ask again after this Go duration, 1m to 168h; empty never rechecks"`
}

type addAdvisorInput struct {
	Workstream string `json:"workstream"`
	Name       string `json:"name" jsonschema:"advisor name"`
	Command    string `json:"command" jsonschema:"name of a command the operator registered for advise; raw command lines are not accepted"`
	advisorFields
}

type setAdvisorInput struct {
	Workstream string  `json:"workstream"`
	Name       string  `json:"name" jsonschema:"advisor name"`
	Command    *string `json:"command,omitempty" jsonschema:"name of a command the operator registered for advise; raw command lines are not accepted"`
	advisorFields
}

type advisorPin struct {
	Workstream string
	Name       string
	Action     string
	Current    *flow.StoredAdvisor
	Result     *flow.AdvisorSpec
}

var advisorCLI = map[string]string{
	"add":    "metronome advisor add WORKSTREAM NAME --command REGISTERED_COMMAND",
	"set":    "metronome advisor set WORKSTREAM NAME",
	"remove": "metronome advisor remove WORKSTREAM NAME",
	"pause":  "metronome advisor pause WORKSTREAM NAME",
	"resume": "metronome advisor resume WORKSTREAM NAME",
}

func (s *mcpSession) registerAdvisors(server *mcp.Server, readOnly *mcp.ToolAnnotations) {
	mcp.AddTool(server, &mcp.Tool{Name: "list_advisors", Annotations: readOnly,
		Description: "List a workstream's stored advisors with their registered command, params, bounds, paused state and loop state, as `metronome advisor list --json` shows them."},
		func(ctx context.Context, _ *mcp.CallToolRequest, input listDispatchersInput) (*mcp.CallToolResult, any, error) {
			if !flow.ValidWorkstreamName(input.Workstream) {
				return s.fail(errors.New("invalid workstream name"))
			}
			var views []api.AdvisorView
			if err := s.app.client.Get(ctx, workstreamPath(input.Workstream)+"/advisors", &views); err != nil {
				return s.fail(err)
			}
			return s.reply(views)
		})
	if !s.write {
		return
	}
	const owners = " Requires a workstream owner or operator, and recommendation.mode record or show."
	mcp.AddTool(server, confirmedWriteTool("add_advisor", "After the person confirms the full advisor, add a stored advisor that runs a registered advise command, with no credential, on open asks raised for a person and attaches the recommendations it prints."+owners),
		confirmedToolWithCLI(s, "add_advisor", advisorCLI["add"], prepareAddAdvisor, commitAdvisor))
	mcp.AddTool(server, confirmedWriteTool("set_advisor", "After the person confirms the full resulting advisor, change a stored advisor. Omitted fields keep their values; a changed advisor is offered every open ask again."+owners),
		confirmedToolWithCLI(s, "set_advisor", advisorCLI["set"], prepareSetAdvisor, commitAdvisor))
	for _, action := range []string{"remove", "pause", "resume"} {
		description := map[string]string{
			"remove": "After the person confirms, remove a stored advisor.",
			"pause":  "After the person confirms, pause a stored advisor; asks are raised and answered as without it.",
			"resume": "After the person confirms, resume a stored advisor, which also restarts one stopped after repeated failures.",
		}[action]
		mcp.AddTool(server, confirmedWriteTool(action+"_advisor", description+" Requires a workstream owner or operator."),
			confirmedToolWithCLI(s, action+"_advisor", advisorCLI[action], prepareAdvisorRef(action), commitAdvisor))
	}
}

func (o advisorFields) patch(command *string) (flow.AdvisorPatch, error) {
	if err := registeredCommand(command); err != nil {
		return flow.AdvisorPatch{}, err
	}
	if err := wholeSeconds("every", o.Every); err != nil {
		return flow.AdvisorPatch{}, err
	}
	patch := flow.AdvisorPatch{Batch: o.Batch, Concurrency: o.Concurrency, Timeout: o.Timeout, MaxFailures: o.MaxFailures, Recheck: o.Recheck}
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

func readAdvisor(ctx context.Context, client api.Client, ws, name string) (*flow.StoredAdvisor, error) {
	if !flow.ValidWorkstreamName(ws) || !flow.ValidWorkstreamName(name) {
		return nil, &flow.Error{Code: flow.CodeInvalid, Message: "invalid workstream or advisor name"}
	}
	if err := activeWorkstream(ctx, client, ws); err != nil {
		return nil, err
	}
	var views []api.AdvisorView
	if err := client.Get(ctx, workstreamPath(ws)+"/advisors", &views); err != nil {
		return nil, err
	}
	for _, view := range views {
		if view.Name == name {
			stored := view.StoredAdvisor
			stored.Params = maps.Clone(stored.Params)
			return &stored, nil
		}
	}
	return nil, nil
}

func prepareAddAdvisor(ctx context.Context, client api.Client, _ string, input addAdvisorInput) (confirmation[advisorPin], error) {
	patch, err := input.patch(&input.Command)
	if err != nil {
		return confirmation[advisorPin]{}, err
	}
	current, err := readAdvisor(ctx, client, input.Workstream, input.Name)
	if err != nil {
		return confirmation[advisorPin]{}, err
	}
	if current != nil {
		return confirmation[advisorPin]{}, &flow.Error{Code: flow.CodeConflict, Message: "a stored loop with this name already exists"}
	}
	spec := flow.DefaultAdvisorSpec()
	spec.Name = input.Name
	patch.Apply(&spec)
	return advisorConfirmation("add", input.Workstream, nil, &spec)
}

func prepareSetAdvisor(ctx context.Context, client api.Client, _ string, input setAdvisorInput) (confirmation[advisorPin], error) {
	patch, err := input.patch(input.Command)
	if err != nil {
		return confirmation[advisorPin]{}, err
	}
	current, err := readAdvisor(ctx, client, input.Workstream, input.Name)
	if err != nil {
		return confirmation[advisorPin]{}, err
	}
	if current == nil {
		return confirmation[advisorPin]{}, &flow.Error{Code: flow.CodeNotFound, Message: "unknown advisor"}
	}
	spec := current.AdvisorSpec
	spec.Params = maps.Clone(spec.Params)
	patch.Apply(&spec)
	return advisorConfirmation("set", input.Workstream, current, &spec)
}

func prepareAdvisorRef(action string) func(context.Context, api.Client, string, advisorRefInput) (confirmation[advisorPin], error) {
	return func(ctx context.Context, client api.Client, _ string, input advisorRefInput) (confirmation[advisorPin], error) {
		current, err := readAdvisor(ctx, client, input.Workstream, input.Name)
		if err != nil {
			return confirmation[advisorPin]{}, err
		}
		if current == nil {
			return confirmation[advisorPin]{}, &flow.Error{Code: flow.CodeNotFound, Message: "unknown advisor"}
		}
		return advisorConfirmation(action, input.Workstream, current, nil)
	}
}

func advisorConfirmation(action, ws string, current *flow.StoredAdvisor, result *flow.AdvisorSpec) (confirmation[advisorPin], error) {
	pin := advisorPin{Workstream: ws, Action: action, Current: current, Result: result}
	shown := result
	if current != nil {
		pin.Name = current.Name
		if shown == nil {
			shown = &current.AdvisorSpec
		}
	}
	if result != nil {
		pin.Name = result.Name
		if err := result.Validate(); err != nil {
			return confirmation[advisorPin]{}, err
		}
	}
	var text strings.Builder
	fmt.Fprintf(&text, "%s advisor %q in workstream %q?\n", action, pin.Name, ws)
	if result != nil && action != "add" {
		text.WriteString("Resulting advisor:\n")
	}
	text.WriteString(advisorText(*shown))
	if action == "add" || action == "set" {
		text.WriteString("\nThe command gets no Metronome credential; it is handed open asks on stdin and its recommendations are attached as the command's registered actor")
	}
	if current != nil {
		fmt.Fprintf(&text, "\nCurrent revision: %d\nPaused: %t", current.Revision, current.Paused)
	}
	if action == "set" && current != nil {
		changed := advisorChanges(current.AdvisorSpec, *result)
		if len(changed) != 0 {
			fmt.Fprintf(&text, "\nChanged: %s", strings.Join(changed, ", "))
		} else {
			text.WriteString("\nChanged: nothing")
		}
	}
	return confirmation[advisorPin]{pin: pin, message: text.String()}, nil
}

func advisorText(spec flow.AdvisorSpec) string {
	params := "none"
	if len(spec.Params) != 0 {
		params = loopParamsText(spec.Params)
	}
	return fmt.Sprintf("Registered command: %s\nParams: %s\nInterval (every): %s\nBatch: %d\nConcurrency: %d\nTimeout: %s\nMax failures: %d\nRecheck: %s",
		spec.Command, params, spec.Every, spec.Batch, spec.Concurrency, spec.Timeout, spec.MaxFailures, dash(spec.Recheck))
}

func advisorChanges(before, after flow.AdvisorSpec) []string {
	var changed []string
	for _, field := range []struct {
		name string
		same bool
	}{
		{"command", before.Command == after.Command}, {"params", maps.Equal(before.Params, after.Params)},
		{"every", before.Every == after.Every}, {"batch", before.Batch == after.Batch}, {"concurrency", before.Concurrency == after.Concurrency},
		{"timeout", before.Timeout == after.Timeout}, {"max_failures", before.MaxFailures == after.MaxFailures}, {"recheck", before.Recheck == after.Recheck},
	} {
		if !field.same {
			changed = append(changed, field.name)
		}
	}
	return changed
}

func commitAdvisor(ctx context.Context, client api.Client, _ string, pin advisorPin, _, nonce string) (any, error) {
	path := workstreamPath(pin.Workstream) + "/advisors/" + escapePathSegment(pin.Name)
	var payload any = struct{}{}
	switch pin.Action {
	case "add":
		path, payload = workstreamPath(pin.Workstream)+"/advisors", *pin.Result
	case "set":
		spec := *pin.Result
		params := maps.Clone(spec.Params)
		if params == nil {
			params = map[string]string{}
		}
		patch := flow.AdvisorPatch{Batch: &spec.Batch, Concurrency: &spec.Concurrency, Timeout: &spec.Timeout, MaxFailures: &spec.MaxFailures, Recheck: &spec.Recheck}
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
		view, err := readAdvisor(ctx, client, pin.Workstream, pin.Name)
		if err != nil {
			return nil, err
		}
		output["advisor"] = view
	}
	return output, nil
}
