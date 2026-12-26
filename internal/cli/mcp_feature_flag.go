package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type getFeatureFlagInput struct {
	Workstream string `json:"workstream"`
}

type setFeatureFlagInput struct {
	Workstream   string                         `json:"workstream"`
	Create       *flow.PartialFeatureFlagAction `json:"create,omitempty" jsonschema:"create action: enabled, at (workflow point), environments, confirm, dependents_wait; omitted fields keep their values"`
	Read         *flow.PartialFeatureFlagAction `json:"read,omitempty" jsonschema:"read action; same fields as create"`
	Change       *flow.PartialFeatureFlagAction `json:"change,omitempty" jsonschema:"change action; same fields as create"`
	Archive      *flow.PartialFeatureFlagAction `json:"archive,omitempty" jsonschema:"archive action; same fields as create"`
	ExposureWait *bool                          `json:"exposure_wait,omitempty" jsonschema:"hold dependents until the flag is exposed"`
}

type featureFlagPin struct {
	Workstream string
	Settings   flow.PartialFeatureFlagSettings
}

const setFeatureFlagCLI = "metronome workstream set WORKSTREAM --feature-flag FILE"

func (i setFeatureFlagInput) settings() flow.PartialFeatureFlagSettings {
	settings := flow.PartialFeatureFlagSettings{ExposureWait: i.ExposureWait}
	for action, dest := range map[*flow.PartialFeatureFlagAction]*flow.PartialFeatureFlagAction{
		i.Create: &settings.Create, i.Read: &settings.Read, i.Change: &settings.Change, i.Archive: &settings.Archive,
	} {
		if action != nil {
			*dest = *action
		}
	}
	return settings
}

func (s *mcpSession) registerFeatureFlag(server *mcp.Server, readOnly *mcp.ToolAnnotations) {
	mcp.AddTool(server, &mcp.Tool{Name: "get_feature_flag", Annotations: readOnly,
		Description: "Read a workstream's resolved feature_flag settings (create, read, change and archive: enabled, at, environments, confirm, dependents_wait; and exposure_wait), each with its value and the source it comes from (built_in, defaults or workstream)."},
		func(ctx context.Context, _ *mcp.CallToolRequest, input getFeatureFlagInput) (*mcp.CallToolResult, any, error) {
			if !flow.ValidWorkstreamName(input.Workstream) {
				return s.fail(errors.New("invalid workstream name"))
			}
			view, err := fetchWorkstream(ctx, s.app.client, input.Workstream)
			if err != nil {
				return s.fail(err)
			}
			return s.reply(map[string]any{"workstream": view.Name, "fields": featureFlagFields(view)})
		})
	if !s.write {
		return
	}
	mcp.AddTool(server, confirmedWriteTool("set_feature_flag", "After the person confirms, set a workstream's feature_flag settings. Omitted fields keep their values; the same settings as `metronome workstream set --feature-flag`. Requires a workstream owner or operator."),
		confirmedToolWithCLI(s, "set_feature_flag", setFeatureFlagCLI, prepareSetFeatureFlag, commitSetFeatureFlag))
	mcp.AddTool(server, confirmedWriteTool("report_feature_flag_rolled_out", "After the person confirms, say that the flag Metronome created is fully rolled out, which starts the cleanup item's soak. Takes the cleanup item's ID. Requires the cleanup item's owner or an operator."),
		confirmedTool(s, "report_feature_flag_rolled_out", prepareFeatureFlagRolledOut, commitFeatureFlagRolledOut))
}

type featureFlagRolledOutPin struct {
	ItemID string
}

func prepareFeatureFlagRolledOut(ctx context.Context, client api.Client, _ string, input itemInput) (confirmation[featureFlagRolledOutPin], error) {
	_, item, err := itemForConfirmation(ctx, client, input.ItemID)
	if err != nil {
		return confirmation[featureFlagRolledOutPin]{}, err
	}
	message := fmt.Sprintf("Say the feature flag behind cleanup item %s is fully rolled out?\nThe rollout is recorded with your name. The tracker refuses an item that is not a flag cleanup item and a cleanup item already recorded as rolled out.", itemDescription(item))
	return confirmation[featureFlagRolledOutPin]{pin: featureFlagRolledOutPin{ItemID: item.ID}, message: message}, nil
}

func commitFeatureFlagRolledOut(ctx context.Context, client api.Client, _ string, pin featureFlagRolledOutPin, _, nonce string) (any, error) {
	return postInboxAction(ctx, client, "/v1/items/"+url.PathEscape(pin.ItemID)+"/feature-flag-rolled-out", nonce, struct{}{}, "")
}

func prepareSetFeatureFlag(ctx context.Context, client api.Client, _ string, input setFeatureFlagInput) (confirmation[featureFlagPin], error) {
	if !flow.ValidWorkstreamName(input.Workstream) {
		return confirmation[featureFlagPin]{}, &flow.Error{Code: flow.CodeInvalid, Message: "invalid workstream name"}
	}
	settings := input.settings()
	body, err := json.Marshal(settings)
	if err != nil {
		return confirmation[featureFlagPin]{}, err
	}
	if string(body) == "{}" {
		return confirmation[featureFlagPin]{}, &flow.Error{Code: flow.CodeInvalid, Message: "no feature_flag settings given"}
	}
	if _, err := settings.Check(); err != nil {
		return confirmation[featureFlagPin]{}, err
	}
	view, err := fetchWorkstream(ctx, &client, input.Workstream)
	if err != nil {
		return confirmation[featureFlagPin]{}, err
	}
	if view.Archived {
		return confirmation[featureFlagPin]{}, &flow.Error{Code: flow.CodeConflict, Message: "workstream is archived"}
	}
	// The same validation the server runs at commit, over the resolved settings the view carries. The workstream's own
	// exposure_wait is known from the source of the resolved value. What can only be checked at commit is the
	// caller's e.manage permission, and anything that changed between this read and the commit.
	var ownWait *bool
	if view.Sources["feature_flag.exposure_wait"] == "workstream" {
		ownWait = &view.FeatureFlag.ExposureWait
	}
	if _, err := view.FeatureFlag.ApplyPartial(settings, ownWait); err != nil {
		return confirmation[featureFlagPin]{}, err
	}
	var text strings.Builder
	fmt.Fprintf(&text, "set feature_flag settings in workstream %q?\nChange: %s\nCurrent values:\n", input.Workstream, body)
	writeFeatureFlagFields(&text, view)
	return confirmation[featureFlagPin]{pin: featureFlagPin{Workstream: input.Workstream, Settings: settings}, message: strings.TrimSuffix(text.String(), "\n")}, nil
}

func commitSetFeatureFlag(ctx context.Context, client api.Client, _ string, pin featureFlagPin, _, nonce string) (any, error) {
	var result flow.Result
	if err := client.Post(ctx, workstreamPath(pin.Workstream)+"/feature_flag", "mcp-confirm:"+nonce, pin.Settings, &result); err != nil {
		return nil, err
	}
	output := mcpCommitResult(result)
	if len(result.Events) != 0 {
		output["status"] = "updated"
	}
	// The write is committed: a failed read-back must not make it look failed, so the resolved values are just left out.
	if view, err := fetchWorkstream(ctx, &client, pin.Workstream); err == nil {
		output["feature_flag"] = featureFlagFields(view)
	}
	return output, nil
}
