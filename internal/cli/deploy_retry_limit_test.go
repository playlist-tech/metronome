package cli_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
)

func repeatedlyFailedDeployEnv(t *testing.T) (*env, string) {
	t.Helper()
	e, eng, flag := failedDeployEnv(t)
	check := func(result flow.Result, err error) { t.Helper(); clienv.MustWrite(t, result, err) }
	check(eng.ResolveFlag(t.Context(), "pat", "", flag, "try again"))
	claim, err := eng.ClaimDeploy(t.Context(), "watcher", "", flow.DeployClaimRequest{Runner: "watcher", Item: "I1"})
	check(claim, err)
	run, _, _ := flow.DeployClaimFrom(claim)
	check(eng.ReportDeploy(t.Context(), "watcher", "", run.RunID, flow.DeployResult{Verdict: flow.VerdictFailed, Summary: "Schema publish failed"}, false))
	flag = deployBoardItem(e, "I1").DeployFailure
	if flag == "" {
		t.Fatal("no failed-deploy ask on the board")
	}
	return e, flag
}

func TestAnswerOnARepeatedlyFailedDeployRefusesRunAgain(t *testing.T) {
	e, flag := repeatedlyFailedDeployEnv(t)
	if it := deployBoardItem(e, "I1"); !slices.Equal(it.DeployChoices, []string{flow.DeployChoiceFixForward, flow.DeployChoiceRevert, flow.DeployChoiceDeployDone, flow.DeployChoiceDrop}) {
		t.Fatal(it.DeployChoices)
	}
	for _, args := range [][]string{{flag, "try again"}, {flag, "--choice", flow.DeployChoiceRunAgain, "try again"}} {
		if text, code := e.Run("pat", append([]string{"answer"}, args...)...); code == 0 || !strings.Contains(text, "run-again is withdrawn") {
			t.Fatalf("%v = %d %s", args, code, text)
		}
	}
	e.OK("pat", "answer", "--choice", flow.DeployChoiceDeployDone, flag, "ran it by hand")
	if it := deployBoardItem(e, "I1"); it.Status != flow.ItemDone {
		t.Fatal(it.Status)
	}
}

func TestMCPAnswerAskRefusesAWithdrawnRunAgain(t *testing.T) {
	for _, args := range []map[string]any{{"answer": "try again"}, {"answer": "try again", "choice": flow.DeployChoiceRunAgain}} {
		e, flag := repeatedlyFailedDeployEnv(t)
		args["ask_id"] = flag
		clienv.RunItemWrite(t, e, "", clienv.ItemWriteTest{Tool: "answer_ask", Args: args, NoForm: true, Conflict: true})
		if it := deployBoardItem(e, "I1"); it.Status != flow.ItemDeploying || it.DeployFailure != flag {
			t.Fatalf("item = %s", it.Status)
		}
	}
}

func TestWorkstreamSetDeployRetryLimit(t *testing.T) {
	e := clienv.NewEnv(t)
	limit := func() (int, string) {
		t.Helper()
		var views []flow.WorkstreamView
		if err := json.Unmarshal([]byte(e.OK("operator", "workstream", "list", "--json")), &views); err != nil || len(views) != 1 {
			t.Fatal(err, views)
		}
		return views[0].Release.DeployRetryLimit, views[0].Sources["release.deploy_retry_limit"]
	}
	if got, source := limit(); got != flow.DefaultDeployRetryLimit || source != flow.SettingSourceBuiltIn {
		t.Fatal(got, source)
	}
	e.OK("operator", "workstream", "set", "default", "--release-deploy-retry-limit", "3")
	if got, source := limit(); got != 3 || source != flow.SettingSourceWorkstream {
		t.Fatal(got, source)
	}
	e.OK("operator", "workstream", "set", "default", "--release-deploy-retry-limit", "0")
	if got, _ := limit(); got != 0 {
		t.Fatal(got)
	}
	for _, args := range [][]string{{"--release-deploy-retry-limit", "-1"}, {"--release-deploy-retry-limit", "many"}, {"--release-deploy-retry-limit", "3", "--execute", "2"}} {
		if text, code := e.Run("operator", append([]string{"workstream", "set", "default"}, args...)...); code == 0 {
			t.Fatalf("%v accepted: %s", args, text)
		}
	}
	e.OK("operator", "workstream", "set", "default", "--inherit", "release.deploy_retry_limit")
	if got, source := limit(); got != flow.DefaultDeployRetryLimit || source != flow.SettingSourceBuiltIn {
		t.Fatal(got, source)
	}
	if text := e.OK("pat", "help"); !strings.Contains(text, "--release-deploy-retry-limit N") {
		t.Fatal(text)
	}
}
