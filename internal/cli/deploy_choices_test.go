package cli_test

import (
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
)

func failedDeployEnv(t *testing.T) (*env, *flow.Engine, string) {
	t.Helper()
	e, eng := clienv.NewWriteEnv(t)
	check := func(result flow.Result, err error) { t.Helper(); clienv.MustWrite(t, result, err) }
	check(eng.SetReleaseSettings(t.Context(), "operator", "", flow.DefaultWorkstream, flow.PartialReleaseSettings{Deploy: new(true)}))
	clienv.SeedRelease(e)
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
			e.OK("pat", args...)
			if it := deployBoardItem(e, "I1"); it.Status != c.want || it.DeployFailure != "" {
				t.Fatalf("item = %s, failure ask %q", it.Status, it.DeployFailure)
			}
		})
	}
	t.Run("revert moves the item back to Executing", func(t *testing.T) {
		e, _, flag := failedDeployEnv(t)
		e.OK("pat", "answer", flag, "--choice", flow.DeployChoiceRevert, "roll back")
		it := deployBoardItem(e, "I1")
		if it.Status != flow.ItemExecuting || it.DeployFailure != "" || !it.AmendPending() || !strings.Contains(it.Amend.Patch[0].Notes, "Revert pull request: ") {
			t.Fatalf("item = %s, failure ask %q", it.Status, it.DeployFailure)
		}
	})
	t.Run("fix-forward moves the item back to Executing", func(t *testing.T) {
		e, _, flag := failedDeployEnv(t)
		e.OK("pat", "answer", flag, "--choice", flow.DeployChoiceFixForward, "patch it")
		if it := deployBoardItem(e, "I1"); it.Status != flow.ItemExecuting || it.DeployFailure != "" || !it.AmendPending() {
			t.Fatalf("item = %s, failure ask %q", it.Status, it.DeployFailure)
		}
	})
}

func TestAnswerHelpNamesTheDeployChoices(t *testing.T) {
	text := clienv.NewEnv(t).OK("pat", "help")
	if !strings.Contains(text, "CHOICE (failed-deploy asks): run-again, fix-forward, revert, deploy-done, drop") || len(flow.DeployChoices) != 5 {
		t.Fatal(text)
	}
	if !strings.Contains(text, "deploy fix ITEM --reason TEXT [--revert]") {
		t.Fatal(text)
	}
}

func TestDeployFixCommand(t *testing.T) {
	for _, c := range []struct {
		args  []string
		event string
	}{
		{[]string{"deploy", "fix", "I1", "--reason", "patch it"}, flow.EvDeployFixForward},
		{[]string{"deploy", "fix", "--revert", "I1", "--reason", "roll back"}, flow.EvDeployRevert},
	} {
		t.Run(strings.Join(c.args, " "), func(t *testing.T) {
			e, eng, flag := failedDeployEnv(t)
			out := e.OK("pat", append([]string{"--request-id", "fix-1"}, c.args...)...)
			if !strings.Contains(out, c.event) {
				t.Fatal(out)
			}
			it := deployBoardItem(e, "I1")
			if it.Status != flow.ItemExecuting || it.DeployFailure != "" || !it.AmendPending() {
				t.Fatalf("item = %s, failure ask %q", it.Status, it.DeployFailure)
			}
			before := eng.LastSeq()
			if again := e.OK("pat", append([]string{"--request-id", "fix-1"}, c.args...)...); !strings.Contains(again, "already recorded") || eng.LastSeq() != before {
				t.Fatal(again)
			}
			if text, code := e.Run("pat", append([]string{"--request-id", "fix-2"}, c.args...)...); code == 0 || eng.LastSeq() != before {
				t.Fatal(code, text)
			}
			var open bool
			eng.View(func(st *flow.State) { open = !st.Flags[flag].Closed })
			if open {
				t.Fatal("the failed-deploy ask stayed open")
			}
		})
	}
	t.Run("a reason is required", func(t *testing.T) {
		e, eng, _ := failedDeployEnv(t)
		before := eng.LastSeq()
		if text, code := e.Run("pat", "deploy", "fix", "--revert", "I1"); code == 0 || !strings.Contains(text, "usage: deploy fix") || eng.LastSeq() != before {
			t.Fatal(code, text)
		}
	})
}

func TestMCPAnswerAskChoiceOnAFailedDeploy(t *testing.T) {
	t.Run("deploy-done", func(t *testing.T) {
		e, _, flag := failedDeployEnv(t)
		clienv.RunItemWrite(t, e, "", clienv.ItemWriteTest{
			Tool: "answer_ask", Args: map[string]any{"ask_id": flag, "answer": "ran it by hand", "choice": flow.DeployChoiceDeployDone},
			Shown: []string{"Answer ask " + flag + "?", "Choice: deploy-done", "deploy-done, drop"},
			Path:  "/v1/flags/" + flag + "/resolve", Body: `{"answer":"ran it by hand","choice":"deploy-done","owner":"pat"}`, Status: "answered",
		})
		if it := deployBoardItem(e, "I1"); it.Status != flow.ItemDone {
			t.Fatalf("item = %s", it.Status)
		}
	})
	t.Run("run-again is a plain answer", func(t *testing.T) {
		e, _, flag := failedDeployEnv(t)
		clienv.RunItemWrite(t, e, "", clienv.ItemWriteTest{
			Tool: "answer_ask", Args: map[string]any{"ask_id": flag, "answer": "try again", "choice": flow.DeployChoiceRunAgain},
			Shown: []string{"Choice: run-again"},
			Path:  "/v1/flags/" + flag + "/resolve", Body: `{"answer":"try again","owner":"pat"}`, Status: "answered",
		})
		if it := deployBoardItem(e, "I1"); it.Status != flow.ItemDeploying || it.DeployFailure != "" {
			t.Fatalf("item = %s", it.Status)
		}
	})
	t.Run("revert", func(t *testing.T) {
		e, _, flag := failedDeployEnv(t)
		clienv.RunItemWrite(t, e, "", clienv.ItemWriteTest{
			Tool: "answer_ask", Args: map[string]any{"ask_id": flag, "answer": "roll back", "choice": flow.DeployChoiceRevert},
			Shown: []string{"Answer ask " + flag + "?", "Choice: revert", "run-again, fix-forward, revert, deploy-done, drop"},
			Path:  "/v1/flags/" + flag + "/resolve", Body: `{"answer":"roll back","choice":"revert","owner":"pat"}`, Status: "answered",
		})
		if it := deployBoardItem(e, "I1"); it.Status != flow.ItemExecuting || !it.AmendPending() {
			t.Fatalf("item = %s", it.Status)
		}
	})
	for _, c := range []struct {
		name   string
		args   map[string]any
		body   string
		status string
	}{
		{"fix_deploy fix-forward", map[string]any{"item_id": "I1", "reason": "patch it"}, `{"choice":"fix-forward","reason":"patch it"}`, "fix_forwarded"},
		{"fix_deploy revert", map[string]any{"item_id": "I1", "reason": "roll back", "revert": true}, `{"choice":"revert","reason":"roll back"}`, "revert_added"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e, _, _ := failedDeployEnv(t)
			clienv.RunItemWrite(t, e, "", clienv.ItemWriteTest{
				Tool: "fix_deploy", Args: c.args,
				Shown: []string{"the failed deploy of", "Reason: " + c.args["reason"].(string), "plan gate"},
				Path:  "/v1/items/I1/deploy-fix", Body: c.body, Status: c.status,
			})
			if it := deployBoardItem(e, "I1"); it.Status != flow.ItemExecuting || !it.AmendPending() || it.DeployFailure != "" {
				t.Fatalf("item = %s", it.Status)
			}
		})
	}
	t.Run("fix_deploy is refused before confirmation without a failed deploy", func(t *testing.T) {
		e, _ := clienv.NewWriteEnv(t)
		clienv.SeedRelease(e)
		clienv.RunItemWrite(t, e, "", clienv.ItemWriteTest{
			Tool: "fix_deploy", Args: map[string]any{"item_id": "I1", "reason": "roll back", "revert": true},
			NoForm: true, Conflict: true,
		})
	})
	t.Run("a choice on another ask is refused before confirmation", func(t *testing.T) {
		e, eng := clienv.NewWriteEnv(t)
		clienv.SeedRelease(e)
		res, err := eng.RaiseFlag(t.Context(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskDecide, "Ship it?", "pat")
		clienv.MustWrite(t, res, err)
		var flag string
		eng.View(func(st *flow.State) {
			for _, f := range st.Flags {
				if !f.Closed && f.Question == "Ship it?" {
					flag = f.ID
				}
			}
		})
		clienv.RunItemWrite(t, e, "", clienv.ItemWriteTest{
			Tool: "answer_ask", Args: map[string]any{"ask_id": flag, "answer": "x", "choice": flow.DeployChoiceDrop},
			NoForm: true, Conflict: true,
		})
	})
}
