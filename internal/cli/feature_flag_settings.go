package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/jystringfellow/metronome/internal/flow"
)

// featureFlagField is one resolved feature_flag setting and where its value comes from.
type featureFlagField struct {
	Field  string `json:"field"`
	Value  any    `json:"value"`
	Source string `json:"source"`
}

// featureFlagFields lists every feature_flag setting of a workstream view with its resolved value and source, in the
// order `workstream set --inherit` names them: each action's enabled, at, environments, confirm and dependents_wait,
// then exposure_wait.
func featureFlagFields(view flow.WorkstreamView) []featureFlagField {
	var fields []featureFlagField
	add := func(name string, value any) {
		fields = append(fields, featureFlagField{Field: name, Value: value, Source: view.Sources[name]})
	}
	for _, action := range flow.FeatureFlagActions {
		settings := map[flow.FeatureFlagAction]flow.FeatureFlagActionSettings{
			flow.FeatureFlagCreate: view.FeatureFlag.Create, flow.FeatureFlagRead: view.FeatureFlag.Read,
			flow.FeatureFlagChange: view.FeatureFlag.Change, flow.FeatureFlagArchive: view.FeatureFlag.Archive,
		}[action]
		prefix := "feature_flag." + string(action) + "."
		environments := settings.Environments
		if environments == nil {
			environments = []string{}
		}
		add(prefix+"enabled", settings.Enabled)
		add(prefix+"at", settings.At)
		add(prefix+"environments", environments)
		add(prefix+"confirm", settings.Confirm)
		add(prefix+"dependents_wait", settings.DependentsWait)
	}
	add("feature_flag.exposure_wait", view.FeatureFlag.ExposureWait)
	return fields
}

func featureFlagValueText(value any) string {
	switch v := value.(type) {
	case bool:
		return strconv.FormatBool(v)
	case string:
		return dash(v)
	case []string:
		return dash(strings.Join(v, ", "))
	}
	return fmt.Sprint(value)
}

func writeFeatureFlagFields(w io.Writer, view flow.WorkstreamView) {
	for _, field := range featureFlagFields(view) {
		fmt.Fprintf(w, "%s: %s (%s)\n", field.Field, featureFlagValueText(field.Value), field.Source)
	}
}

func fetchWorkstream(ctx context.Context, client interface {
	Get(context.Context, string, any) error
}, name string) (flow.WorkstreamView, error) {
	var views []flow.WorkstreamView
	if err := client.Get(ctx, "/v1/workstreams?archived=true", &views); err != nil {
		return flow.WorkstreamView{}, err
	}
	for _, view := range views {
		if view.Name == name {
			return view, nil
		}
	}
	return flow.WorkstreamView{}, &flow.Error{Code: flow.CodeNotFound, Message: fmt.Sprintf("unknown workstream %q", name)}
}

// setFeatureFlag posts a feature_flag settings file to the server, which owns every check on it, and then prints what the
// workstream resolves to. The file is read from stdin when path is "-".
func (a *app) setFeatureFlag(ctx context.Context, workstream, path string) error {
	var data []byte
	var err error
	if path == "-" {
		data, err = io.ReadAll(a.stdin)
	} else {
		data, err = os.ReadFile(path)
	}
	if err != nil {
		return err
	}
	var settings flow.PartialFeatureFlagSettings
	if err := json.Unmarshal(data, &settings); err != nil {
		return usagef("--feature-flag %s is not a feature_flag settings object: %s", path, err)
	}
	// The server decodes the body strictly, so send the file as written and let it name unknown fields.
	if err := a.post(ctx, workstreamPath(workstream)+"/feature_flag", json.RawMessage(data)); err != nil {
		return err
	}
	view, err := fetchWorkstream(ctx, a.client, workstream)
	if err != nil {
		fmt.Fprintf(a.errOut, "note resolved feature_flag settings unavailable: %s\n", a.redact(err.Error()))
		return nil
	}
	fmt.Fprintf(a.out, "feature_flag settings of workstream %s:\n", workstream)
	writeFeatureFlagFields(a.out, view)
	return nil
}
