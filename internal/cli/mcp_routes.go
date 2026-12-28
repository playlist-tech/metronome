package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type routePin struct {
	Path  string
	Body  string
	NoKey bool
}

type routeWrite struct {
	path    string
	body    any
	message string
	noKey   bool
}

func addRouteWrite[Input any](s *mcpSession, server *mcp.Server, name, cli, description string, plan func(context.Context, api.Client, Input) (routeWrite, error)) {
	prepare := func(ctx context.Context, client api.Client, _ string, input Input) (confirmation[routePin], error) {
		write, err := plan(ctx, client, input)
		if err != nil {
			return confirmation[routePin]{}, err
		}
		body, err := json.Marshal(write.body)
		if err != nil {
			return confirmation[routePin]{}, err
		}
		pin := routePin{Path: write.path, Body: string(body), NoKey: write.noKey}
		return confirmation[routePin]{pin: pin, message: fmt.Sprintf("%s\nRequest: POST %s %s", write.message, write.path, body)}, nil
	}
	mcp.AddTool(server, confirmedWriteTool(name, description), confirmedToolWithCLI(s, name, cli, prepare, commitRouteWrite))
}

func commitRouteWrite(ctx context.Context, client api.Client, _ string, pin routePin, _, nonce string) (any, error) {
	if pin.NoKey {
		var result json.RawMessage
		if err := client.Post(ctx, pin.Path, "", json.RawMessage(pin.Body), &result); err != nil {
			return nil, err
		}
		return map[string]any{"result": result}, nil
	}
	return postInboxAction(ctx, client, pin.Path, nonce, json.RawMessage(pin.Body), "")
}

func addRouteRead[Input any](s *mcpSession, server *mcp.Server, readOnly *mcp.ToolAnnotations, name, description string, path func(Input) (string, error)) {
	mcp.AddTool(server, &mcp.Tool{Name: name, Description: description, Annotations: readOnly},
		func(ctx context.Context, _ *mcp.CallToolRequest, input Input) (*mcp.CallToolResult, any, error) {
			target, err := path(input)
			if err != nil {
				return s.fail(err)
			}
			var result json.RawMessage
			if err := s.app.client.Get(ctx, target, &result); err != nil {
				return s.fail(err)
			}
			return s.reply(result)
		})
}

func withQuery(path string, values map[string]string) string {
	query := url.Values{}
	for key, value := range values {
		if value != "" {
			query.Set(key, value)
		}
	}
	if len(query) == 0 {
		return path
	}
	return path + "?" + query.Encode()
}

func validWorkstreamPath(name string) (string, error) {
	if !flow.ValidWorkstreamName(name) {
		return "", errors.New("invalid workstream name")
	}
	return workstreamPath(name), nil
}

func requiredID(field, value string) (string, error) {
	if strings.TrimSpace(value) == "" {
		return "", fmt.Errorf("%s is required", field)
	}
	return url.PathEscape(value), nil
}

type boardQueryInput struct {
	Workstream string `json:"workstream,omitempty" jsonschema:"only this workstream"`
	Group      string `json:"group,omitempty" jsonschema:"only workstreams in this group"`
	Label      string `json:"label,omitempty" jsonschema:"only items with this label"`
}

type finishedInput struct {
	boardQueryInput
	How   string `json:"how,omitempty" jsonschema:"all (default), merged, deployed, released or dropped"`
	Limit int    `json:"limit,omitempty" jsonschema:"size of each server page read while following every page, 1 to 100 (100 by default); it does not cap the result"`
}

type cycleTimesInput struct {
	boardQueryInput
	Start string `json:"start,omitempty" jsonschema:"start of the period, as metronome cycle-times --start takes it"`
	End   string `json:"end,omitempty" jsonschema:"end of the period, as metronome cycle-times --end takes it"`
}

type unroutableInput struct {
	Limit int    `json:"limit,omitempty" jsonschema:"page size, 1 to 100 (50 by default)"`
	After string `json:"after,omitempty" jsonschema:"OWNER/REPO#N cursor from the previous page's next"`
}

type workstreamInput struct {
	Workstream string `json:"workstream"`
}

type runReadInput struct {
	RunID string `json:"run_id" jsonschema:"any run ID, such as R12"`
}

type emptyInput struct{}

func (s *mcpSession) registerRouteReads(server *mcp.Server, readOnly *mcp.ToolAnnotations) {
	mcp.AddTool(server, &mcp.Tool{Name: "list_finished", Description: "List every finished item (merged, deployed, released or dropped), newest first, following the route's next cursor through every page as `metronome finished --json` does and printing the same JSON.", Annotations: readOnly},
		func(ctx context.Context, _ *mcp.CallToolRequest, in finishedInput) (*mcp.CallToolResult, any, error) {
			query := url.Values{"limit": {"100"}}
			if in.Limit != 0 {
				query.Set("limit", strconv.Itoa(in.Limit))
			}
			for key, value := range map[string]string{"workstream": in.Workstream, "group": in.Group, "label": in.Label, "how": in.How} {
				if value != "" {
					query.Set(key, value)
				}
			}
			all, err := finishedAll(ctx, s.app.client, query)
			if err != nil {
				return s.fail(err)
			}
			return s.reply(all)
		})
	addRouteRead(s, server, readOnly, "get_cycle_times", "Read median cycle times per stage, as `metronome cycle-times --json` prints them.",
		func(in cycleTimesInput) (string, error) {
			return withQuery("/v1/board/cycle-times", map[string]string{"workstream": in.Workstream, "group": in.Group, "label": in.Label, "start": in.Start, "end": in.End}), nil
		})
	addRouteRead(s, server, readOnly, "get_workstream_readiness", "Read a workstream's readiness checks, as `metronome workstream ready --json` prints them.",
		func(in workstreamInput) (string, error) {
			path, err := validWorkstreamPath(in.Workstream)
			return path + "/ready", err
		})
	for _, read := range []struct{ name, route, description string }{
		{"list_owners", "owners", "List a workstream's owners, as `metronome workstream owners list WORKSTREAM` prints them."},
		{"list_members", "members", "List a workstream's legacy members, as `metronome workstream members list WORKSTREAM` prints them. Members grant no permissions; collaborators do."},
		{"list_access_requests", "access", "List the access requests in a workstream that you can see, and whether you can decide them, as `metronome workstream access list WORKSTREAM` prints them."},
		{"list_sources", "sources", "List a workstream's stored sources with their registered command, params and interval, as `metronome source list WORKSTREAM --json` prints them."},
	} {
		addRouteRead(s, server, readOnly, read.name, read.description, func(in workstreamInput) (string, error) {
			path, err := validWorkstreamPath(in.Workstream)
			return path + "/" + read.route, err
		})
	}
	addRouteRead(s, server, readOnly, "get_my_settings", "Read your own personal settings, such as Slack notifications, as `metronome settings show` prints them. Needs a verified sign-in.",
		func(emptyInput) (string, error) { return "/v1/me/settings", nil })
	addRouteRead(s, server, readOnly, "get_run", "Read one run by ID: its stage, status, claimant and lease. Never claims or renews.",
		func(in runReadInput) (string, error) {
			id, err := requiredID("run_id", in.RunID)
			return "/v1/runs/" + id, err
		})
	addRouteRead(s, server, readOnly, "get_run_history", "Read the history of the slice or item a run worked on, as the run's brief carries it.",
		func(in runReadInput) (string, error) {
			id, err := requiredID("run_id", in.RunID)
			return "/v1/runs/" + id + "/history", err
		})
	addRouteRead(s, server, readOnly, "list_skills", "List the server's registered skills, as `metronome skill list --json` prints them.",
		func(emptyInput) (string, error) { return "/v1/skills", nil })
	addRouteRead(s, server, readOnly, "list_unroutable_prs", "List one page of PRs the team-notify loop could not route to a workstream, as `metronome board --all-unroutable` pages through them.",
		func(in unroutableInput) (string, error) {
			limit := ""
			if in.Limit != 0 {
				limit = strconv.Itoa(in.Limit)
			}
			return withQuery("/v1/team-notify/unroutable", map[string]string{"limit": limit, "after": in.After}), nil
		})
}

type workstreamSettingInput[T any] struct {
	Workstream string `json:"workstream"`
	Settings   T      `json:"settings" jsonschema:"the request body of the workstream setting route; omitted fields keep their values where the route takes partial settings"`
}

func addWorkstreamSetting[T any](s *mcpSession, server *mcp.Server, route, description string) {
	name := "set_workstream_" + strings.ReplaceAll(route, "-", "_")
	addRouteWrite(s, server, name, "metronome workstream set WORKSTREAM", "After the person confirms, "+description+" Requires a workstream owner or operator; the tracker applies the same checks as `metronome workstream set`.",
		func(ctx context.Context, client api.Client, in workstreamSettingInput[T]) (routeWrite, error) {
			path, err := validWorkstreamPath(in.Workstream)
			if err != nil {
				return routeWrite{}, err
			}
			if err := activeWorkstream(ctx, client, in.Workstream); err != nil {
				return routeWrite{}, err
			}
			return routeWrite{path: path + "/" + route, body: in.Settings, message: fmt.Sprintf("Change the %s setting of workstream %q?", route, in.Workstream)}, nil
		})
}

func (s *mcpSession) registerWorkstreamSettings(server *mcp.Server) {
	addWorkstreamSetting[flow.PartialLimits](s, server, "limits", "set a workstream's stage WIP limits.")
	addWorkstreamSetting[api.InheritRequest](s, server, "inherit", "make the named settings fields inherit the instance defaults again.")
	addWorkstreamSetting[api.AdoptLabelRequest](s, server, "adopt-label", "set the label that marks PRs for adoption into a workstream.")
	addWorkstreamSetting[api.RunAsRequest](s, server, "run-as", "set the identity a workstream's runs act as.")
	addWorkstreamSetting[api.OwnerOnClaimRequest](s, server, "owner-on-claim", "set who becomes an item's owner when it is claimed.")
	addWorkstreamSetting[api.PlanAutoStartRequest](s, server, "plan-auto-start", "turn automatic planning starts on or off.")
	addWorkstreamSetting[api.RankConfirmAboveRequest](s, server, "rank-confirm-above", "set the rank above which a person confirms a prioritizer's rank.")
	addWorkstreamSetting[api.RefineConfirmAboveRequest](s, server, "refine-confirm-above", "set the tier above which a person agrees to a refine outcome.")
	addWorkstreamSetting[api.WorkstreamNotifyRequest](s, server, "notify", "set a workstream's notification targets.")
	addWorkstreamSetting[flow.PartialFlowHealth](s, server, "flow-health", "set a workstream's flow-health thresholds.")
	addWorkstreamSetting[flow.PartialBranchCheck](s, server, "branch-check", "set a workstream's branch-check settings.")
	addWorkstreamSetting[flow.PartialRecommendationSettings](s, server, "recommendation", "set whether asks in a workstream take advisory recommendations (off, record or show).")
	addWorkstreamSetting[flow.PartialRoutingSettings](s, server, "routing", "set whether asks in a workstream may be handed to a registered router, which kinds qualify, what evidence may leave the workstream and who may answer (routing.mode off or on).")
	addWorkstreamSetting[flow.PartialMergeSettings](s, server, "merge", "set a workstream's merge settings.")
	addWorkstreamSetting[flow.PlanGate](s, server, "plan-gate", "set a workstream's plan gate, which decides which plans a person approves.")
	addWorkstreamSetting[flow.PartialReleaseSettings](s, server, "release", "set a workstream's release settings.")
	addWorkstreamSetting[flow.PartialReviewSettings](s, server, "review", "set a workstream's review settings.")
	addWorkstreamSetting[api.ReposRequest](s, server, "repos", "set the repositories a workstream works in.")
	addWorkstreamSetting[api.GroupsRequest](s, server, "groups", "set the groups a workstream belongs to.")
	addWorkstreamSetting[api.StagesRequest](s, server, "stages", "set a workstream's stages and stage-skip rules.")
}

type createWorkstreamInput struct {
	Name   string             `json:"name"`
	Limits flow.PartialLimits `json:"limits,omitzero" jsonschema:"optional starting stage WIP limits"`
}

type workstreamActorInput struct {
	Workstream string `json:"workstream"`
	Actor      string `json:"actor"`
}

type requestAccessInput struct {
	Workstream string `json:"workstream"`
	Message    string `json:"message,omitempty"`
}

type accessDecisionInput struct {
	Workstream string `json:"workstream"`
	RequestID  string `json:"request_id"`
	Reason     string `json:"reason,omitempty"`
}

type accessRefInput struct {
	Workstream string `json:"workstream"`
	RequestID  string `json:"request_id"`
}

type sourceFields struct {
	Params *map[string]string `json:"params,omitempty" jsonschema:"parameters the registered command declares; on set, {} clears them"`
	Every  *string            `json:"every,omitempty" jsonschema:"intake interval as a positive whole-second Go duration"`
}

type addSourceInput struct {
	Workstream string `json:"workstream"`
	Name       string `json:"name" jsonschema:"source name"`
	Command    string `json:"command" jsonschema:"name of a command the operator registered for intake; raw command lines are not accepted"`
	sourceFields
}

type setSourceInput struct {
	Workstream string  `json:"workstream"`
	Name       string  `json:"name" jsonschema:"source name"`
	Command    *string `json:"command,omitempty" jsonschema:"name of a command the operator registered for intake; raw command lines are not accepted"`
	sourceFields
}

type sourceRefInput struct {
	Workstream string `json:"workstream"`
	Name       string `json:"name" jsonschema:"source name"`
}

type adoptSourceInput struct {
	Workstream string   `json:"workstream"`
	Name       string   `json:"name" jsonschema:"source name"`
	Refs       []string `json:"refs" jsonschema:"references of the source's items to adopt, as the source reports them"`
	DryRun     bool     `json:"dry_run,omitempty" jsonschema:"report what would be adopted without adopting it"`
}

func workstreamWrite(ctx context.Context, client api.Client, name string, archivedOK bool) (string, error) {
	path, err := validWorkstreamPath(name)
	if err != nil {
		return "", err
	}
	if archivedOK {
		_, err = fetchWorkstream(ctx, &client, name)
	} else {
		err = activeWorkstream(ctx, client, name)
	}
	return path, err
}

// accessRequestShown re-reads a workstream's access requests and describes
// the one an access decision acts on, so the person confirming sees who asked
// and what they wrote. An ID the tracker does not list for this viewer fails
// here, before anything is sent.
func accessRequestShown(ctx context.Context, client api.Client, path, id string) (string, error) {
	var listed api.AccessRequestsResponse
	if err := client.Get(ctx, path+"/access", &listed); err != nil {
		return "", err
	}
	for _, request := range listed.Requests {
		if request.ID == id {
			return fmt.Sprintf("Requester: %s\nMessage: %q\nStatus: %s", request.Requester, request.Message, request.Status), nil
		}
	}
	return "", fmt.Errorf("access request %q not found in workstream; list them with list_access_requests", id)
}

func validLoopName(name string) error {
	if !flow.ValidWorkstreamName(name) {
		return errors.New("invalid source name")
	}
	return nil
}

func (s *mcpSession) registerWorkstreamWrites(server *mcp.Server) {
	const manage = " Requires a workstream owner or operator; the tracker applies the same checks as the CLI."
	addRouteWrite(s, server, "create_workstream", "metronome workstream create NAME", "After the person confirms, create a workstream with optional starting limits. The instance's workstream-creation setting decides who may.",
		func(_ context.Context, _ api.Client, in createWorkstreamInput) (routeWrite, error) {
			if !flow.ValidWorkstreamName(in.Name) {
				return routeWrite{}, errors.New("invalid workstream name")
			}
			return routeWrite{path: "/v1/workstreams", body: api.WorkstreamCreateRequest{Name: in.Name, PartialLimits: in.Limits}, message: fmt.Sprintf("Create workstream %q?", in.Name)}, nil
		})
	for _, action := range []string{"archive", "unarchive"} {
		addRouteWrite(s, server, action+"_workstream", "metronome workstream "+action+" WORKSTREAM", "After the person confirms, "+action+" a workstream. Archiving drops Ready and shelved items and releases refs. Requires an instance operator; the tracker applies the same checks as the CLI.",
			func(ctx context.Context, client api.Client, in workstreamInput) (routeWrite, error) {
				path, err := workstreamWrite(ctx, client, in.Workstream, true)
				if err != nil {
					return routeWrite{}, err
				}
				return routeWrite{path: path + "/" + action, body: struct{}{}, message: fmt.Sprintf("%s workstream %q?", action, in.Workstream)}, nil
			})
	}
	for _, people := range []string{"owners", "members"} {
		for _, action := range []string{"add", "remove"} {
			name := action + "_" + strings.TrimSuffix(people, "s")
			addRouteWrite(s, server, name, "metronome workstream "+people+" "+action+" WORKSTREAM ACTOR", "After the person confirms, "+action+" a workstream "+strings.TrimSuffix(people, "s")+"."+manage,
				func(ctx context.Context, client api.Client, in workstreamActorInput) (routeWrite, error) {
					if !flow.ValidMember(in.Actor) || s.clean(in.Actor) != in.Actor {
						return routeWrite{}, errors.New("invalid identity")
					}
					path, err := workstreamWrite(ctx, client, in.Workstream, false)
					if err != nil {
						return routeWrite{}, err
					}
					var current any
					if err := client.Get(ctx, path+"/"+people, &current); err != nil {
						return routeWrite{}, err
					}
					listed, _ := json.Marshal(current)
					return routeWrite{path: path + "/" + people + "/" + action, body: api.OwnerRequest{Actor: in.Actor}, message: fmt.Sprintf("%s %s %q in workstream %q?\nCurrent %s: %s", action, strings.TrimSuffix(people, "s"), in.Actor, in.Workstream, people, listed)}, nil
				})
		}
	}
	addRouteWrite(s, server, "request_access", "metronome workstream access request WORKSTREAM", "After the person confirms, ask a workstream's owners for access, with an optional message.",
		func(ctx context.Context, client api.Client, in requestAccessInput) (routeWrite, error) {
			path, err := workstreamWrite(ctx, client, in.Workstream, false)
			if err != nil {
				return routeWrite{}, err
			}
			return routeWrite{path: path + "/access/request", body: api.AccessRequestBody{Message: in.Message}, message: fmt.Sprintf("Request access to workstream %q?\nMessage: %q", in.Workstream, in.Message)}, nil
		})
	for _, action := range []string{"approve", "decline"} {
		addRouteWrite(s, server, action+"_access", "metronome workstream access "+action+" WORKSTREAM ID", "After the person confirms, "+action+" an access request, with an optional reason. The tracker decides who may.",
			func(ctx context.Context, client api.Client, in accessDecisionInput) (routeWrite, error) {
				path, err := workstreamWrite(ctx, client, in.Workstream, false)
				if err != nil {
					return routeWrite{}, err
				}
				id, err := requiredID("request_id", in.RequestID)
				if err != nil {
					return routeWrite{}, err
				}
				shown, err := accessRequestShown(ctx, client, path, in.RequestID)
				if err != nil {
					return routeWrite{}, err
				}
				return routeWrite{path: path + "/access/" + id + "/" + action, body: api.AccessDecisionBody{Reason: in.Reason}, message: fmt.Sprintf("%s access request %s in workstream %q?\n%s\nReason: %q", action, in.RequestID, in.Workstream, shown, in.Reason)}, nil
			})
	}
	addRouteWrite(s, server, "withdraw_access", "metronome workstream access withdraw WORKSTREAM ID", "After the person confirms, withdraw your own access request.",
		func(ctx context.Context, client api.Client, in accessRefInput) (routeWrite, error) {
			path, err := workstreamWrite(ctx, client, in.Workstream, false)
			if err != nil {
				return routeWrite{}, err
			}
			id, err := requiredID("request_id", in.RequestID)
			if err != nil {
				return routeWrite{}, err
			}
			shown, err := accessRequestShown(ctx, client, path, in.RequestID)
			if err != nil {
				return routeWrite{}, err
			}
			return routeWrite{path: path + "/access/" + id + "/withdraw", body: struct{}{}, message: fmt.Sprintf("Withdraw access request %s in workstream %q?\n%s", in.RequestID, in.Workstream, shown)}, nil
		})
	addRouteWrite(s, server, "add_source", "metronome source add WORKSTREAM NAME --command REGISTERED_COMMAND", "After the person confirms, add a stored source that runs a command the operator registered for intake."+manage,
		func(ctx context.Context, client api.Client, in addSourceInput) (routeWrite, error) {
			if err := validLoopName(in.Name); err != nil {
				return routeWrite{}, err
			}
			if err := registeredCommand(&in.Command); err != nil {
				return routeWrite{}, err
			}
			if err := wholeSeconds("every", in.Every); err != nil {
				return routeWrite{}, err
			}
			path, err := workstreamWrite(ctx, client, in.Workstream, false)
			if err != nil {
				return routeWrite{}, err
			}
			spec := flow.SourceSpec{Name: in.Name, Command: in.Command}
			if in.Params != nil {
				spec.Params = *in.Params
			}
			if in.Every != nil {
				spec.Every = *in.Every
			}
			return routeWrite{path: path + "/sources", body: spec, message: fmt.Sprintf("Add source %q to workstream %q running registered command %q?", in.Name, in.Workstream, in.Command)}, nil
		})
	addRouteWrite(s, server, "set_source", "metronome source set WORKSTREAM NAME", "After the person confirms, change a stored source's registered command, params or interval. Omitted fields keep their values."+manage,
		func(ctx context.Context, client api.Client, in setSourceInput) (routeWrite, error) {
			if err := validLoopName(in.Name); err != nil {
				return routeWrite{}, err
			}
			if err := registeredCommand(in.Command); err != nil {
				return routeWrite{}, err
			}
			if err := wholeSeconds("every", in.Every); err != nil {
				return routeWrite{}, err
			}
			path, err := workstreamWrite(ctx, client, in.Workstream, false)
			if err != nil {
				return routeWrite{}, err
			}
			patch := flow.SourcePatch{Command: in.Command, Params: in.Params, Every: in.Every}
			if patch.Params != nil && *patch.Params == nil {
				patch.Params = &map[string]string{}
			}
			return routeWrite{path: path + "/sources/" + escapePathSegment(in.Name), body: patch, message: fmt.Sprintf("Change source %q in workstream %q?", in.Name, in.Workstream)}, nil
		})
	addRouteWrite(s, server, "remove_source", "metronome source remove WORKSTREAM NAME", "After the person confirms, remove a stored source."+manage,
		func(ctx context.Context, client api.Client, in sourceRefInput) (routeWrite, error) {
			if err := validLoopName(in.Name); err != nil {
				return routeWrite{}, err
			}
			path, err := workstreamWrite(ctx, client, in.Workstream, false)
			if err != nil {
				return routeWrite{}, err
			}
			return routeWrite{path: path + "/sources/" + escapePathSegment(in.Name) + "/remove", body: struct{}{}, message: fmt.Sprintf("Remove source %q from workstream %q?", in.Name, in.Workstream)}, nil
		})
	addRouteWrite(s, server, "retry_slice_creates", "metronome slice retry-creates --source NAME --code CODE --reason TEXT [--workstream W]", "After the person confirms, ask one source's publisher to create again every slice whose ADO create it rejected with the named terminal code. The publisher reports what it re-queued and refused. Requires an operator.",
		func(ctx context.Context, client api.Client, in slicesCreateRetryInput) (routeWrite, error) {
			if err := validLoopName(in.Source); err != nil {
				return routeWrite{}, err
			}
			path, err := workstreamWrite(ctx, client, in.Workstream, false)
			if err != nil {
				return routeWrite{}, err
			}
			return routeWrite{path: path + "/sources/" + escapePathSegment(in.Source) + "/retry-creates", body: api.SliceCreatesRetryRequest{Reason: in.Reason, Code: in.Code},
				message: fmt.Sprintf("Retry every %s slice create of source %q in workstream %q?", in.Code, in.Source, in.Workstream)}, nil
		})
	addRouteWrite(s, server, "adopt_source_items", "metronome source adopt WORKSTREAM NAME REF...", "After the person confirms, adopt named items the stored source reports into the workstream, or with dry_run report what would be adopted."+manage,
		func(ctx context.Context, client api.Client, in adoptSourceInput) (routeWrite, error) {
			if err := validLoopName(in.Name); err != nil {
				return routeWrite{}, err
			}
			if len(in.Refs) == 0 {
				return routeWrite{}, errors.New("refs are required")
			}
			path, err := workstreamWrite(ctx, client, in.Workstream, false)
			if err != nil {
				return routeWrite{}, err
			}
			return routeWrite{path: path + "/sources/" + escapePathSegment(in.Name) + "/adopt", body: api.SourceAdoptRequest{Refs: in.Refs, DryRun: in.DryRun}, noKey: true,
				message: fmt.Sprintf("Adopt %q from source %q into workstream %q (dry run: %t)?", in.Refs, in.Name, in.Workstream, in.DryRun)}, nil
		})
}

type sliceReasonInput struct {
	SliceID string `json:"slice_id"`
	Reason  string `json:"reason,omitempty"`
}

type sliceCreateRetryInput struct {
	SliceID string `json:"slice_id"`
	Reason  string `json:"reason,omitempty"`
	Code    string `json:"code,omitempty" jsonschema:"the terminal code the person expects: create_failed, create_config or retry_exhausted"`
}

type slicesCreateRetryInput struct {
	Workstream string `json:"workstream"`
	Source     string `json:"source" jsonschema:"stored source whose publisher rejected the creates"`
	Code       string `json:"code" jsonschema:"terminal code to retry: create_failed, create_config or retry_exhausted"`
	Reason     string `json:"reason,omitempty"`
}

type sliceRefInput struct {
	SliceID string `json:"slice_id"`
}

type itemReasonInput struct {
	ItemID string `json:"item_id"`
	Reason string `json:"reason,omitempty"`
}

type decidePlanInput struct {
	ItemID    string                  `json:"item_id"`
	Revision  int64                   `json:"revision" jsonschema:"the decision revision shown with the plan"`
	Decisions []flow.DecisionOverride `json:"decisions" jsonschema:"answers by 1-based decision number"`
}

type proposeItemPlanInput struct {
	ItemID    string         `json:"item_id"`
	Slices    []planSlice    `json:"slices" jsonschema:"the proposed slices in order"`
	Decisions []planDecision `json:"decisions,omitempty" jsonschema:"up to 10 open decisions with assumed answers"`
	Approver  string         `json:"approver,omitempty" jsonschema:"a named plan approver, if the plan needs one"`
}

type startRefineInput struct {
	ItemID     string `json:"item_id"`
	Workstream string `json:"workstream,omitempty"`
}

type confirmRankInput struct {
	ItemID string `json:"item_id"`
	Rank   *int   `json:"rank,omitempty" jsonschema:"a different rank to record instead of the proposed one"`
	Reason string `json:"reason,omitempty"`
}

type rankItemInput struct {
	ItemID   string   `json:"item_id"`
	Rank     int      `json:"rank"`
	Reason   string   `json:"reason"`
	Evidence []string `json:"evidence,omitempty" jsonschema:"links that support the rank"`
}

type findingReactionInput struct {
	ItemID    string                   `json:"item_id"`
	FindingID string                   `json:"finding_id"`
	Reaction  flow.FindingReactionKind `json:"reaction"`
}

type slackInput struct {
	Mode  string `json:"mode" jsonschema:"each, off or digest"`
	Every string `json:"every,omitempty" jsonschema:"digest interval: 1h, 4h or 24h"`
}

func sliceWrite(ctx context.Context, client api.Client, id string) (string, string, error) {
	escaped, err := requiredID("slice_id", id)
	if err != nil {
		return "", "", err
	}
	var board api.Board
	if err := client.Get(ctx, "/v1/board", &board); err != nil {
		return "", "", err
	}
	sl := inboxSlice(board, id)
	if sl == nil {
		return "", "", fmt.Errorf("unknown slice %s", id)
	}
	return "/v1/slices/" + escaped, fmt.Sprintf("slice %s: %q (%s)", sl.ID, sl.Title, sl.Status), nil
}

func itemWrite(ctx context.Context, client api.Client, id string) (string, string, error) {
	_, item, err := itemForConfirmation(ctx, client, id)
	if err != nil {
		return "", "", err
	}
	return "/v1/items/" + url.PathEscape(item.ID), "item " + itemDescription(item), nil
}

func addSliceWrite[Input any](s *mcpSession, server *mcp.Server, name, cli, description, verb string, id func(Input) string, body func(Input) any) {
	addRouteWrite(s, server, name, cli, description, func(ctx context.Context, client api.Client, in Input) (routeWrite, error) {
		path, describe, err := sliceWrite(ctx, client, id(in))
		if err != nil {
			return routeWrite{}, err
		}
		return routeWrite{path: path + verb, body: body(in), message: fmt.Sprintf("%s on %s?", name, describe)}, nil
	})
}

func addItemWrite[Input any](s *mcpSession, server *mcp.Server, name, cli, description, verb string, id func(Input) string, body func(Input) (any, error)) {
	addRouteWrite(s, server, name, cli, description, func(ctx context.Context, client api.Client, in Input) (routeWrite, error) {
		payload, err := body(in)
		if err != nil {
			return routeWrite{}, err
		}
		path, describe, err := itemWrite(ctx, client, id(in))
		if err != nil {
			return routeWrite{}, err
		}
		return routeWrite{path: path + verb, body: payload, message: fmt.Sprintf("%s on %s?", name, describe)}, nil
	})
}

func (s *mcpSession) registerItemRouteWrites(server *mcp.Server) {
	sliceID := func(in sliceReasonInput) string { return in.SliceID }
	sliceRef := func(in sliceRefInput) string { return in.SliceID }
	addSliceWrite(s, server, "retry_slice", "metronome slice retry SLICE_ID --reason TEXT", "After the person confirms, lift a timed-out answer ask's hold on a parked slice, with a reason. Requires the item owner or an operator.", "/retry",
		sliceID, func(in sliceReasonInput) any { return api.SliceRetryRequest{Reason: in.Reason} })
	addSliceWrite(s, server, "retry_slice_create", "metronome slice retry-create SLICE_ID --reason TEXT [--code CODE]", "After the person confirms, ask the publisher to create a slice's rejected ADO child again, with a reason and optionally the terminal code (create_failed, create_config or retry_exhausted) the person expects. The publisher refuses a slice that is not a terminally rejected create. Requires the item owner or an operator.", "/retry-create",
		func(in sliceCreateRetryInput) string { return in.SliceID }, func(in sliceCreateRetryInput) any {
			return api.SliceCreateRetryRequest{Reason: in.Reason, Code: in.Code}
		})
	addSliceWrite(s, server, "veto_auto_merge", "metronome merge veto SLICE --reason TEXT", "After the person confirms, stop Metronome from merging a slice's PR automatically, with a reason. The tracker decides who may.", "/auto-merge/veto",
		sliceID, func(in sliceReasonInput) any { return api.AutoMergeVetoRequest{Reason: in.Reason} })
	addSliceWrite(s, server, "clear_auto_merge_veto", "metronome merge veto --clear SLICE", "After the person confirms, clear a slice's automatic-merge veto. The tracker decides who may.", "/auto-merge/veto/clear",
		sliceRef, func(sliceRefInput) any { return struct{}{} })
	addSliceWrite(s, server, "release_merge_hold", "metronome merge-hold release SLICE_ID", "After the person confirms, release the merge hold on a slice's current PR head. Requires a workstream owner or operator.", "/merge-hold/release",
		sliceRef, func(sliceRefInput) any { return struct{}{} })

	itemReason := func(in itemReasonInput) string { return in.ItemID }
	itemRef := func(in itemInput) string { return in.ItemID }
	addItemWrite(s, server, "lift_plan_hold", "metronome plan lift ITEM", "After the person confirms, lift a held planning item without guidance. The tracker decides who may (the item owner or an operator).", "/plan/lift",
		itemRef, func(itemInput) (any, error) { return struct{}{}, nil })
	addItemWrite(s, server, "decide_plan", "metronome plan decide ITEM --revision N --decide K=TEXT", "After the person confirms, answer a plan's open decisions at the shown decision revision. Requires the item owner.", "/plan/decide",
		func(in decidePlanInput) string { return in.ItemID }, func(in decidePlanInput) (any, error) {
			if in.Revision <= 0 || len(in.Decisions) == 0 {
				return nil, errors.New("a positive revision and at least one decision are required")
			}
			return api.DecideRequest{Revision: &in.Revision, Decisions: in.Decisions}, nil
		})
	addItemWrite(s, server, "propose_item_plan", "metronome plan propose ITEM --slices FILE", "After the person confirms, propose slices for an item as a person, without a planning run. The workstream's plan gate decides whether a person approves it.", "/plan/propose",
		func(in proposeItemPlanInput) string { return in.ItemID }, func(in proposeItemPlanInput) (any, error) {
			if len(in.Slices) == 0 {
				return nil, errors.New("a plan needs at least one slice")
			}
			req := api.ProposeRequest{Approver: in.Approver}
			for _, sl := range in.Slices {
				req.Slices = append(req.Slices, flow.SliceSpec{Replaces: sl.Replaces, Title: sl.Title, Repo: sl.Repo, Criteria: sl.Criteria, Approvers: sl.Approvers, Notes: sl.Notes, After: sl.After, AfterItems: sl.AfterItems, Release: sl.Release})
			}
			for _, decision := range in.Decisions {
				req.Decisions = append(req.Decisions, flow.PlanDecision(decision))
			}
			return req, nil
		})
	addItemWrite(s, server, "accept_refine", "metronome refine accept ITEM", "After the person confirms, agree to a refine outcome that waits for a person above the workstream's tier.", "/refine-accept",
		itemRef, func(itemInput) (any, error) { return struct{}{}, nil })
	addItemWrite(s, server, "send_back_refine", "metronome refine send-back ITEM --reason TEXT", "After the person confirms, send a refine outcome back for another refine, with a reason.", "/refine-send-back",
		itemReason, func(in itemReasonInput) (any, error) { return api.RefineSendBackRequest{Reason: in.Reason}, nil })
	addItemWrite(s, server, "drop_refine", "metronome refine drop ITEM", "After the person confirms, drop an item at refine, with an optional reason.", "/refine-drop",
		itemReason, func(in itemReasonInput) (any, error) { return api.RefineDropRequest{Reason: in.Reason}, nil })
	addItemWrite(s, server, "confirm_rank", "metronome backlog confirm-rank ITEM", "After the person confirms, confirm a prioritizer's rank that waits for a person, or record a different rank, with an optional reason.", "/rank/confirm",
		func(in confirmRankInput) string { return in.ItemID }, func(in confirmRankInput) (any, error) {
			return api.RankConfirmRequest{Rank: in.Rank, Reason: in.Reason}, nil
		})
	addItemWrite(s, server, "rank_item", "metronome backlog rank ITEM --rank N --reason TEXT", "After the person confirms, record your own rank for a backlog item, with a reason and optional evidence links.", "/rank",
		func(in rankItemInput) string { return in.ItemID }, func(in rankItemInput) (any, error) {
			return api.RankRequest{By: flow.RankByPerson, RankResult: flow.RankResult{AdapterResult: flow.AdapterResult{Verdict: flow.VerdictDone, Evidence: in.Evidence, Reason: in.Reason}, Rank: in.Rank}}, nil
		})
	addRouteWrite(s, server, "react_to_finding", "metronome backlog react ITEM FINDING useful|not_useful|mute", "After the person confirms, record your reaction (useful, not_useful or mute) to a finding a watcher source reported on an item.",
		func(ctx context.Context, client api.Client, in findingReactionInput) (routeWrite, error) {
			finding, err := requiredID("finding_id", in.FindingID)
			if err != nil {
				return routeWrite{}, err
			}
			path, describe, err := itemWrite(ctx, client, in.ItemID)
			if err != nil {
				return routeWrite{}, err
			}
			return routeWrite{path: path + "/findings/" + finding + "/reaction", body: api.FindingReactionRequest{Reaction: in.Reaction}, message: fmt.Sprintf("React %q to finding %s on %s?", in.Reaction, in.FindingID, describe)}, nil
		})
	addRouteWrite(s, server, "start_refine", "metronome refine start ITEM", "After the person confirms, start refining an explicit backlog item without claiming a run.",
		func(ctx context.Context, client api.Client, in startRefineInput) (routeWrite, error) {
			_, describe, err := itemWrite(ctx, client, in.ItemID)
			if err != nil {
				return routeWrite{}, err
			}
			if in.Workstream != "" && !flow.ValidWorkstreamName(in.Workstream) {
				return routeWrite{}, errors.New("invalid workstream name")
			}
			return routeWrite{path: "/v1/refine/starts", body: api.RefineStartRequest{Workstream: in.Workstream, ItemID: in.ItemID}, message: fmt.Sprintf("Start refining %s?", describe)}, nil
		})
	addRouteWrite(s, server, "record_criterion_evidence", "metronome criteria evidence ITEM --criterion TEXT --evidence TEXT --source SOURCE", "After the person confirms, record evidence that an item's acceptance criterion is met; source is test, ci, builder or reviewer. Requires the item owner, a distinct recorded approver or an operator.",
		func(ctx context.Context, client api.Client, in flow.CriterionEvidenceRequest) (routeWrite, error) {
			_, describe, err := itemWrite(ctx, client, in.ItemID)
			if err != nil {
				return routeWrite{}, err
			}
			return routeWrite{path: "/v1/criteria/evidence", body: in, message: fmt.Sprintf("Record evidence for criterion %q of %s?\nEvidence: %q", in.Criterion, describe, in.Evidence)}, nil
		})
	addRouteWrite(s, server, "set_slack_notifications", "metronome settings slack off|each | slack digest --every 1h|4h|24h", "After the person confirms, set how Metronome notifies you in Slack: each, off, or a digest every 1h, 4h or 24h. Needs a verified sign-in and changes only your own settings.",
		func(_ context.Context, _ api.Client, in slackInput) (routeWrite, error) {
			return routeWrite{path: "/v1/me/settings/notify-slack", body: flow.SlackPreference(in), message: fmt.Sprintf("Set your Slack notifications to %q (every %q)?", in.Mode, in.Every)}, nil
		})
}
