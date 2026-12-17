package clitest

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"strings"
)

func runWithClaimToken(mode string) (int, error) {
	token := os.Getenv("METRONOME_RUN_TOKEN")
	run := os.Getenv("METRONOME_RUN_ID")
	if !strings.HasPrefix(token, "mrt_"+run+"_") || os.Getenv("METRONOME_TOKEN") != "" || os.Getenv("METRONOME_CREDENTIALS") != "none" {
		return 0, fmt.Errorf("wrong runner credentials")
	}
	brief, err := os.ReadFile(os.Getenv("METRONOME_BRIEF"))
	if err != nil {
		return 0, err
	}
	if bytes.Contains(brief, []byte(token)) {
		return 0, fmt.Errorf("brief contains a run token")
	}
	if err := os.Setenv("METRONOME_TOKEN", "invalid-bearer"); err != nil {
		return 0, err
	}
	code := cliRun(context.Background(), []string{"report", run, "--note", mode}, os.Stderr, os.Stderr)
	if err := os.Unsetenv("METRONOME_TOKEN"); err != nil {
		return 0, err
	}
	if code != 0 {
		return code, nil
	}
	fmt.Fprintln(os.Stderr, token)
	switch mode {
	case "branch-token", "dispatch-branch-token":
		return 0, os.WriteFile(os.Getenv("METRONOME_BRANCH_FILE"), []byte(token+"\n"), 0600)
	case "remote", "remote-failure", "remote-branch-token", "plan-remote":
		_, err := fmt.Fprintf(os.Stdout, `{"task":"T1","status":[%q,"run-token",%q]}`+"\n", os.Args[0], mode+"-status")
		return 0, err
	case "remote-malformed":
		_, err := fmt.Fprintln(os.Stdout, "not a task")
		return 0, err
	case "plan", "plan-remote-status":
		if err := os.WriteFile(os.Getenv("METRONOME_PLAN_FILE"), []byte(`[{"title":"Build","repo":"acme/app"}]`), 0600); err != nil {
			return 0, err
		}
		if mode == "plan-remote-status" {
			_, err := fmt.Fprintln(os.Stdout, "succeeded")
			return 0, err
		}
		return 0, nil
	case "remote-status", "remote-failure-status", "remote-branch-token-status":
		if os.Getenv("METRONOME_TASK") != "T1" {
			return 0, fmt.Errorf("missing task reference")
		}
		if mode == "remote-failure-status" {
			_, err := fmt.Fprintln(os.Stdout, "failed example failure")
			return 0, err
		}
		branch := "example/remote"
		if mode == "remote-branch-token-status" {
			branch = token
		}
		if err := os.WriteFile(os.Getenv("METRONOME_BRANCH_FILE"), []byte(branch+"\n"), 0600); err != nil {
			return 0, err
		}
		_, err := fmt.Fprintln(os.Stdout, "succeeded")
		return 0, err
	case "auth-off":
		if err := os.Unsetenv("METRONOME_RUN_TOKEN"); err != nil {
			return 0, err
		}
		if code := cliRun(context.Background(), []string{"report", run, "--note", "tokenless"}, os.Stdout, os.Stderr); code != 0 {
			return code, nil
		}
		return 0, os.WriteFile(os.Getenv("METRONOME_BRANCH_FILE"), []byte("example/local\n"), 0600)
	}
	var terminal []string
	switch mode {
	case "local", "dispatch":
		var output bytes.Buffer
		if code := cliRun(context.Background(), []string{"board"}, &output, &output); code != 1 || !strings.Contains(output.String(), "sign-in required") {
			return 0, fmt.Errorf("non-run command should ignore the run credential")
		}
		if mode == "dispatch" {
			peer := "R1"
			if run == "R1" {
				peer = "R2"
			}
			output.Reset()
			if code := cliRun(context.Background(), []string{"report", peer}, &output, &output); code != 1 || !strings.Contains(output.String(), "cannot act on another run") {
				return 0, fmt.Errorf("dispatcher child must not report on its peer's run")
			}
		}
		replies := os.Getenv("METRONOME_REPLIES_FILE")
		if err := os.WriteFile(replies, []byte("[]\n"), 0600); err != nil {
			return 0, err
		}
		terminal = []string{"submit", run, "--branch", "example/local", "--replies", replies}
	case "ask":
		terminal = []string{"ask", "--run", run, "--type", "answer", "--question", "CSV or JSON?"}
	case "drop":
		terminal = []string{"drop", run}
	default:
		return 0, fmt.Errorf("unknown runner mode %q", mode)
	}
	if code := cliRun(context.Background(), terminal, os.Stdout, os.Stderr); code != 0 {
		return code, nil
	}
	var output bytes.Buffer
	if code := cliRun(context.Background(), []string{"report", run}, &output, &output); code != 1 || !strings.Contains(output.String(), "is closed") {
		return 0, fmt.Errorf("new reports must fail after the child closes the run")
	}
	return 0, nil
}
