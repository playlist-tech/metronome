package cli_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
)

func TestDeployWatchAcceptsARecommendedRunAgainOncePerBuild(t *testing.T) {
	e := clienv.NewEnv(t)
	e.OK("operator", "workstream", "set", "default", "--release-deploy", "true")
	e.OK("operator", "workstream", "set", "default", "--release-deploy-auto-run-again", "true")
	clienv.SeedRelease(e)
	script := `printf '%s' '{"verdict":"failed","summary":"Schema publish failed","build":"41","recommend":"run-again","recommend_reason":"the registry timed out"}' > "$METRONOME_DEPLOY_FILE"`
	e.OK("watcher", "deploy", "watch", "--runner", "watcher", "--", "sh", "-ec", script)
	it := deployBoardItem(e, "I1")
	if it.Status != flow.ItemDeploying || it.DeployFailure != "" || it.DeployStatus == nil || it.DeployStatus.State != flow.StageQueued || !strings.HasPrefix(it.DeployStatus.Line, "Queued again automatically on the recommendation of deploy run R") {
		t.Fatalf("item = %s %q %+v", it.Status, it.DeployFailure, it.DeployStatus)
	}
	e.OK("watcher", "deploy", "watch", "--runner", "watcher", "--", "sh", "-ec", script)
	it = deployBoardItem(e, "I1")
	if it.DeployFailure == "" || it.DeployStatus.State != flow.StageFailed || it.DeployStatus.Line != "Schema publish failed" {
		t.Fatalf("second failure of the build = %q %+v", it.DeployFailure, it.DeployStatus)
	}
}

func TestDeployWatchRefusesAnUnknownRecommendField(t *testing.T) {
	e := clienv.NewEnv(t)
	e.OK("operator", "workstream", "set", "default", "--release-deploy", "true")
	clienv.SeedRelease(e)
	script := `printf '%s' '{"verdict":"failed","summary":"Schema publish failed","recommendation":"run-again"}' > "$METRONOME_DEPLOY_FILE"`
	if text, code := e.Run("watcher", "deploy", "watch", "--runner", "watcher", "--", "sh", "-ec", script); code == 0 || !strings.Contains(text, "known fields") {
		t.Fatalf("unknown field = %d %s", code, text)
	}
	if it := deployBoardItem(e, "I1"); it.Status != flow.ItemDeploying || it.DeployFailure != "" {
		t.Fatalf("item = %s %q", it.Status, it.DeployFailure)
	}
}

func TestWorkstreamSetDeployAutoRunAgain(t *testing.T) {
	e := clienv.NewEnv(t)
	setting := func() (bool, string) {
		t.Helper()
		var views []flow.WorkstreamView
		if err := json.Unmarshal([]byte(e.OK("operator", "workstream", "list", "--json")), &views); err != nil || len(views) != 1 {
			t.Fatal(err, views)
		}
		return views[0].Release.DeployAutoRunAgain, views[0].Sources["release.deploy_auto_run_again"]
	}
	if on, source := setting(); on || source != flow.SettingSourceBuiltIn {
		t.Fatal(on, source)
	}
	e.OK("operator", "workstream", "set", "default", "--release-deploy-auto-run-again", "true")
	if on, source := setting(); !on || source != flow.SettingSourceWorkstream {
		t.Fatal(on, source)
	}
	for _, args := range [][]string{{"--release-deploy-auto-run-again", "yes"}, {"--release-deploy-auto-run-again", "true", "--execute", "2"}} {
		if text, code := e.Run("operator", append([]string{"workstream", "set", "default"}, args...)...); code == 0 {
			t.Fatalf("%v accepted: %s", args, text)
		}
	}
	e.OK("operator", "workstream", "set", "default", "--inherit", "release.deploy_auto_run_again")
	if on, source := setting(); on || source != flow.SettingSourceBuiltIn {
		t.Fatal(on, source)
	}
	if text := e.OK("pat", "help"); !strings.Contains(text, "--release-deploy-auto-run-again true|false") {
		t.Fatal(text)
	}
}
