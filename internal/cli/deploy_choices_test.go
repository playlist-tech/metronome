package cli_test

import (
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
)

func failedDeployEnv(t *testing.T) (*env, *flow.Engine, string) {
	t.Helper()
	e, eng := newWriteEnv(t)
	check := func(result flow.Result, err error) { t.Helper(); mustWrite(t, result, err) }
	check(eng.SetReleaseSettings(t.Context(), "operator", "", flow.DefaultWorkstream, flow.PartialReleaseSettings{Deploy: new(true)}))
	seedRelease(e)
	claim, err := eng.ClaimDeploy(t.Context(), "watcher", "", flow.DeployClaimRequest{Runner: "watcher", Item: "I1"})
	check(claim, err)
	run, _, _ := flow.DeployClaimFrom(claim)
	check(eng.ReportDeploy(t.Context(), "watcher", "", run.RunID, flow.DeployResult{Verdict: flow.VerdictFailed, Summary: "Schema publish failed"}, false))
	flag := deployBoardItem(e, "I1").DeployFailure
	if flag == "" {
		t.Fatal("no failed-deploy ask on the board")
	}
	return e, eng, flag
}

func TestAnswerChoiceOnAFailedDeploy(t *testing.T) {
	for _, c := range []struct {
		args []string
		want flow.ItemStatus
	}{
		{[]string{"--choice", flow.DeployChoiceDeployDone, "FLAG", "ran it by hand"}, flow.ItemDone},
		{[]string{"FLAG", "--choice", flow.DeployChoiceDeployDone, "ran it by hand"}, flow.ItemDone},
		{[]string{"FLAG", "--choice", flow.DeployChoiceDrop, "not needed"}, flow.ItemDropped},
		{[]string{"FLAG", "--choice", flow.DeployChoiceRunAgain, "try again"}, flow.ItemDeploying},
		{[]string{"FLAG", "try again"}, flow.ItemDeploying},
		{[]string{"FLAG", "-1 retry, then check the pipeline"}, flow.ItemDeploying},
		{[]string{"FLAG", "--choice=drop", "-x is the reason"}, flow.ItemDropped},
	} {
		t.Run(strings.Join(c.args, " "), func(t *testing.T) {
			e, _, flag := failedDeployEnv(t)
			args := []string{"answer"}
			for _, arg := range c.args {
				args = append(args, strings.Replace(arg, "FLAG", flag, 1))
			}
			e.ok("pat", args...)
			if it := deployBoardItem(e, "I1"); it.Status != c.want || it.DeployFailure != "" {
				t.Fatalf("item = %s, failure ask %q", it.Status, it.DeployFailure)
			}
		})
	}
	t.Run("fix-forward is refused and the ask stays open", func(t *testing.T) {
		e, _, flag := failedDeployEnv(t)
		if text, code := e.run("pat", "answer", flag, "--choice", flow.DeployChoiceFixForward, "patch it"); code == 0 || !strings.Contains(text, "fix-forward") {
			t.Fatalf("fix-forward = %d %s", code, text)
		}
		if it := deployBoardItem(e, "I1"); it.Status != flow.ItemDeploying || it.DeployFailure != flag {
			t.Fatalf("item = %s, failure ask %q", it.Status, it.DeployFailure)
		}
	})
}

func TestAnswerHelpNamesTheDeployChoices(t *testing.T) {
	text := newEnv(t).ok("pat", "help")
	if !strings.Contains(text, "CHOICE (failed-deploy asks): "+strings.Join(flow.DeployChoices, ", ")) {
		t.Fatal(text)
	}
}

func TestMCPAnswerAskChoiceOnAFailedDeploy(t *testing.T) {
	t.Run("deploy-done", func(t *testing.T) {
		e, _, flag := failedDeployEnv(t)
		runItemWrite(t, e, "", itemWriteTest{
			tool: "answer_ask", args: map[string]any{"ask_id": flag, "answer": "ran it by hand", "choice": flow.DeployChoiceDeployDone},
			shown: []string{"Answer ask " + flag + "?", "Choice: deploy-done", "deploy-done, drop"},
			path:  "/v1/flags/" + flag + "/resolve", body: `{"answer":"ran it by hand","choice":"deploy-done","owner":"pat"}`, status: "answered",
		})
		if it := deployBoardItem(e, "I1"); it.Status != flow.ItemDone {
			t.Fatalf("item = %s", it.Status)
		}
	})
	t.Run("run-again is a plain answer", func(t *testing.T) {
		e, _, flag := failedDeployEnv(t)
		runItemWrite(t, e, "", itemWriteTest{
			tool: "answer_ask", args: map[string]any{"ask_id": flag, "answer": "try again", "choice": flow.DeployChoiceRunAgain},
			shown: []string{"Choice: run-again"},
			path:  "/v1/flags/" + flag + "/resolve", body: `{"answer":"try again","owner":"pat"}`, status: "answered",
		})
		if it := deployBoardItem(e, "I1"); it.Status != flow.ItemDeploying || it.DeployFailure != "" {
			t.Fatalf("item = %s", it.Status)
		}
	})
	t.Run("a choice on another ask is refused before confirmation", func(t *testing.T) {
		e, eng := newWriteEnv(t)
		seedRelease(e)
		res, err := eng.RaiseFlag(t.Context(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskDecide, "Ship it?", "pat")
		mustWrite(t, res, err)
		var flag string
		eng.View(func(st *flow.State) {
			for _, f := range st.Flags {
				if !f.Closed && f.Question == "Ship it?" {
					flag = f.ID
				}
			}
		})
		runItemWrite(t, e, "", itemWriteTest{
			tool: "answer_ask", args: map[string]any{"ask_id": flag, "answer": "x", "choice": flow.DeployChoiceDrop},
			noForm: true, conflict: true,
		})
	})
}
