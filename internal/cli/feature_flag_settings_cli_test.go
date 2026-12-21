package cli_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/cli"
	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
)

func featureFlagView(t *testing.T, e *clienv.Env) flow.WorkstreamView {
	t.Helper()
	var views []flow.WorkstreamView
	if err := json.Unmarshal([]byte(e.OK("operator", "workstream", "list", "--json")), &views); err != nil || len(views) != 1 {
		t.Fatal(views, err)
	}
	return views[0]
}

func writeFeatureFlagFile(t *testing.T, e *clienv.Env, body string) string {
	t.Helper()
	path := filepath.Join(e.Dir, "feature_flag.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

const readOnReleaseFinished = `{"read":{"enabled":true,"at":"release_finished","environments":["staging"]},"exposure_wait":false}`

func TestCLIWorkstreamSetFeatureFlagFile(t *testing.T) {
	e := clienv.NewEnv(t)
	out := e.OK("operator", "workstream", "set", "default", "--feature-flag", writeFeatureFlagFile(t, e, readOnReleaseFinished))
	for _, want := range []string{
		"feature_flag settings of workstream default:",
		"feature_flag.read.enabled: true (workstream)",
		"feature_flag.read.at: release_finished (workstream)",
		"feature_flag.read.environments: staging (workstream)",
		"feature_flag.change.enabled: false (built_in)",
		"feature_flag.exposure_wait: false (workstream)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	view := featureFlagView(t, e)
	if !view.FeatureFlag.Read.Enabled || view.FeatureFlag.Read.At != "release_finished" || view.Sources["feature_flag.read.at"] != flow.SettingSourceWorkstream {
		t.Fatalf("view = %+v %v", view.FeatureFlag, view.Sources)
	}
}

func TestCLIWorkstreamSetFeatureFlagStdin(t *testing.T) {
	e := clienv.NewEnv(t)
	deps := e.Deps()
	deps.Stdin = strings.NewReader(readOnReleaseFinished)
	var out, errOut bytes.Buffer
	args := []string{"--server", e.ServerURL(), "--as", "operator", "workstream", "set", "default", "--feature-flag", "-"}
	if code := cli.RunWithDeps(context.Background(), args, &out, &errOut, deps); code != 0 {
		t.Fatalf("exit %d: %s%s", code, out.String(), errOut.String())
	}
	if !strings.Contains(out.String(), "feature_flag.read.at: release_finished (workstream)") {
		t.Fatalf("output = %s", out.String())
	}
	if view := featureFlagView(t, e); !view.FeatureFlag.Read.Enabled {
		t.Fatalf("stdin settings not applied: %+v", view.FeatureFlag)
	}
}

func TestCLIWorkstreamSetFeatureFlagUsage(t *testing.T) {
	e := clienv.NewEnv(t)
	path := writeFeatureFlagFile(t, e, readOnReleaseFinished)
	if out, code := e.Run("operator", "workstream", "set", "default", "--feature-flag", path, "--ready", "3"); code != 2 || !strings.Contains(out, "--feature-flag cannot be combined with other settings") {
		t.Fatalf("combined: %d %s", code, out)
	}
	if out, code := e.Run("operator", "workstream", "set", "default", "--feature-flag", filepath.Join(e.Dir, "missing.json")); code == 0 || !strings.Contains(out, "missing.json") {
		t.Fatalf("missing file: %d %s", code, out)
	}
	if out, code := e.Run("operator", "workstream", "set", "default", "--feature-flag", writeFeatureFlagFile(t, e, `{"read":`)); code != 2 || !strings.Contains(out, "not a feature_flag settings object") {
		t.Fatalf("malformed file: %d %s", code, out)
	}
	if view := featureFlagView(t, e); view.FeatureFlag.Read.Enabled {
		t.Fatalf("a refused command changed settings: %+v", view.FeatureFlag)
	}
}

func TestCLIWorkstreamSetFeatureFlagShowsServerRefusalUnchanged(t *testing.T) {
	e := clienv.NewEnv(t)
	for name, test := range map[string]struct{ actor, body, want string }{
		"bad point":       {"operator", `{"read":{"at":"backlog"}}`, "metronome workstream: invalid: feature_flag read at must be one of "},
		"enabled no at":   {"operator", `{"archive":{"enabled":true}}`, "metronome workstream: invalid: feature_flag archive is on and needs at, the workflow point where it runs"},
		"unknown field":   {"operator", `{"read":{"enabld":true}}`, `metronome workstream: invalid: request body: json: unknown field "enabld"`},
		"not an owner":    {"stranger", readOnReleaseFinished, "metronome workstream: "},
		"exposure_wait":   {"operator", `{"exposure_wait":true}`, "metronome workstream: invalid: feature_flag exposure_wait needs read on at rollout_step"},
		"bad environment": {"operator", `{"change":{"environments":["*"]}}`, `metronome workstream: invalid: feature_flag change environment "*" must be`},
	} {
		t.Run(name, func(t *testing.T) {
			stdout, stderr, code := e.RunOutput(test.actor, "workstream", "set", "default", "--feature-flag", writeFeatureFlagFile(t, e, test.body))
			if code != 1 || stdout != "" || !strings.HasPrefix(stderr, test.want) {
				t.Fatalf("exit %d stdout %q stderr %q, want exit 1 and stderr starting %q", code, stdout, stderr, test.want)
			}
			if name == "not an owner" && !strings.Contains(stderr, "owner or operator") {
				t.Fatalf("stderr = %q", stderr)
			}
			if view := featureFlagView(t, e); !reflect.DeepEqual(view.FeatureFlag, flow.FeatureFlagSettings{}) {
				t.Fatalf("a refused body changed settings: %+v", view.FeatureFlag)
			}
		})
	}
}

func TestCLIWorkstreamInheritClearsFeatureFlagFields(t *testing.T) {
	e := clienv.NewEnv(t)
	e.OK("operator", "workstream", "set", "default", "--feature-flag", writeFeatureFlagFile(t, e, readOnReleaseFinished))
	e.OK("operator", "workstream", "set", "default", "--inherit", "feature_flag.read.environments")
	view := featureFlagView(t, e)
	if len(view.FeatureFlag.Read.Environments) != 0 || view.Sources["feature_flag.read.environments"] != flow.SettingSourceBuiltIn || view.Sources["feature_flag.read.at"] != flow.SettingSourceWorkstream {
		t.Fatalf("view = %+v %v", view.FeatureFlag, view.Sources)
	}
	// Clearing at while read stays enabled would leave an action on without a workflow point.
	out, code := e.Run("operator", "workstream", "set", "default", "--inherit", "feature_flag.read.at")
	if code != 1 || !strings.Contains(out, "feature_flag read is on and needs at") {
		t.Fatalf("clear at: %d %s", code, out)
	}
	if view := featureFlagView(t, e); view.FeatureFlag.Read.At != "release_finished" {
		t.Fatalf("a refused clear changed settings: %+v", view.FeatureFlag)
	}
	e.OK("operator", "workstream", "set", "default", "--inherit", "feature_flag.read.enabled,feature_flag.read.at,feature_flag.exposure_wait")
	if view := featureFlagView(t, e); view.FeatureFlag.Read.Enabled || view.FeatureFlag.Read.At != "" || view.Sources["feature_flag.read.at"] != flow.SettingSourceBuiltIn {
		t.Fatalf("view = %+v %v", view.FeatureFlag, view.Sources)
	}
}

func TestCLIWorkstreamInheritRefusesToBreakExposureWait(t *testing.T) {
	e := clienv.NewEnv(t)
	body := `{"read":{"enabled":true,"at":"rollout_step","environments":["staging"]},"exposure_wait":true}`
	e.OK("operator", "workstream", "set", "default", "--feature-flag", writeFeatureFlagFile(t, e, body))
	out, code := e.Run("operator", "workstream", "set", "default", "--inherit", "feature_flag.read.environments")
	if code != 1 || !strings.Contains(out, "feature_flag exposure_wait needs read on at rollout_step with at least one environment") {
		t.Fatalf("clear environments: %d %s", code, out)
	}
	if view := featureFlagView(t, e); len(view.FeatureFlag.Read.Environments) != 1 || !view.FeatureFlag.ExposureWait {
		t.Fatalf("a refused clear changed settings: %+v", view.FeatureFlag)
	}
}
