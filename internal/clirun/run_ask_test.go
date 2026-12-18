package clirun_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/cli"
	"github.com/jystringfellow/metronome/internal/clitest"
	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
)

type askStage struct {
	name, actor, runID, outputVerb, output, outputVar string
	args                                              []string
	setup                                             func(*testing.T) *env
}

func askStages() []askStage {
	return []askStage{
		{name: "execute", actor: "laptop", runID: "R1", args: []string{"run", "--runner", "laptop"}, setup: clienv.NewBriefEnv,
			outputVerb: "branch", output: "example/branch", outputVar: "$METRONOME_BRANCH_FILE"},
		{name: "plan", actor: "planner", runID: "R1", args: []string{"run", "--stage", "plan", "--runner", "laptop"},
			setup:      func(t *testing.T) *env { e := clienv.NewEnv(t); clienv.SeedPlanning(e); return e },
			outputVerb: "plan", output: `[{"title":"Export","repo":"acme/app"}]`, outputVar: "$METRONOME_PLAN_FILE"},
		{name: "refine", actor: "refiner", runID: "R1", args: []string{"run", "--stage", "refine", "--runner", "laptop", "--item", "I1"},
			setup: func(t *testing.T) *env {
				return clienv.RefineEnv(t, flow.BacklogItem{Ref: "ACME-1", Title: "Export", Owner: "pat", Intent: "Save records", PredictedTier: clienv.Intp(1)})
			},
			outputVerb: "refine-decision", output: `{"outcome":"go","criteria":["Works"],"owner":"pat","tier":1}`, outputVar: "$METRONOME_REFINE_FILE"},
		{name: "release", actor: "releaser", runID: "R2", args: []string{"run", "--stage", "release", "--runner", "laptop"},
			setup:      func(t *testing.T) *env { e := clienv.NewEnv(t); clienv.SeedRelease(e); return e },
			outputVerb: "release-report", output: `{"outcome":"released","summary":"Deployment verified","evidence":"https://example.com/deployments/42"}`, outputVar: "$METRONOME_RELEASE_FILE"},
	}
}

func runOnServer(e *env, actor string, args ...string) (string, int) {
	e.T.Helper()
	server := httptest.NewServer(e.HTTP.Transport.(clienv.HandlerTransport).Handler)
	defer server.Close()
	var out bytes.Buffer
	code := cli.RunWithHTTP(e.T.Context(), append([]string{"--server", server.URL, "--as", actor}, args...), &out, &out, server.Client())
	return out.String(), code
}

func (stage askStage) command(t *testing.T, verbs ...string) []string {
	return append(append(append([]string{}, stage.args...), "--"), clitest.Helper(t, verbs...)...)
}

const askQuestion = "Which format?"

func askFlags(e *env) (open, raised int) {
	e.T.Helper()
	for _, flag := range e.Board().Flags {
		if flag.Question == askQuestion {
			open++
		}
	}
	for _, line := range strings.Split(e.OK("pat", "events"), "\n") {
		if strings.Contains(line, "\t"+flow.EvFlagRaised+"\t") && strings.Contains(line, askQuestion) {
			raised++
		}
	}
	return open, raised
}

func TestRunAskFileRaisesTheAskAsDirectAskDoes(t *testing.T) {
	const question = askQuestion
	for _, stage := range askStages() {
		t.Run(stage.name, func(t *testing.T) {
			direct := stage.setup(t)
			runOnServer(direct, stage.actor, stage.command(t, "ask", question)...)

			t.Setenv("METRONOME_ASK_FILE", "stale")
			file := stage.setup(t)
			envPath := filepath.Join(file.Dir, "ask-env.json")
			out, code := runOnServer(file, stage.actor, stage.command(t, "env", envPath, "ask-file", `{"ask":"answer","question":"`+question+`"}`)...)
			if code != 0 || !strings.Contains(out, "raised answer ask on "+stage.runID) {
				t.Fatalf("ask file exited %d: %s", code, out)
			}
			data, err := os.ReadFile(envPath)
			if err != nil {
				t.Fatal(err)
			}
			var seen clitest.HelperEnvironment
			if err := json.Unmarshal(data, &seen); err != nil {
				t.Fatal(err)
			}
			if want := filepath.Join(filepath.Dir(seen.Vars["METRONOME_BRIEF"]), "ask.json"); seen.Vars["METRONOME_ASK_FILE"] != want {
				t.Fatalf("METRONOME_ASK_FILE = %q, want %q", seen.Vars["METRONOME_ASK_FILE"], want)
			}

			want, got := direct.Board().Flags, file.Board().Flags
			if len(want) != 1 || len(got) != 1 {
				t.Fatalf("flags: direct %+v, file %+v", want, got)
			}
			if got[0].Subject != want[0].Subject || got[0].Ask != want[0].Ask || got[0].Question != want[0].Question || got[0].Owner != want[0].Owner {
				t.Fatalf("file ask %+v differs from direct ask %+v", got[0], want[0])
			}
			for _, e := range []*env{direct, file} {
				if run := clienv.RunRecord(e, stage.runID); !run.Closed || run.ClosedReason != flow.CloseFlagged {
					t.Fatalf("run = %+v", run)
				}
			}
		})
	}
}

func TestRunAskFileFollowsTheServerAskRules(t *testing.T) {
	t.Run("owner", func(t *testing.T) {
		e := clienv.NewBriefEnv(t)
		stage := askStages()[0]
		if out, code := e.Run(stage.actor, stage.command(t, "ask-file", `{"ask":"decide","question":"Which store?","owner":"sam"}`)...); code != 0 {
			t.Fatal(code, out)
		}
		if flags := e.Board().Flags; len(flags) != 1 || flags[0].Owner != "sam" || flags[0].Ask != flow.AskDecide {
			t.Fatalf("flags = %+v", flags)
		}
	})
	for name, ask := range map[string]string{
		"unknown kind":   `{"ask":"guess","question":"Which store?"}`,
		"empty question": `{"ask":"answer","question":""}`,
	} {
		t.Run(name, func(t *testing.T) {
			e := clienv.NewBriefEnv(t)
			stage := askStages()[0]
			out, code := e.Run(stage.actor, stage.command(t, "ask-file", ask)...)
			if code == 0 || !strings.Contains(out, "dropped R1 (invalid ask") || len(e.Board().Flags) != 0 {
				t.Fatal(code, out)
			}
			clienv.AssertRunClosed(e, flow.CloseReleased, "")
		})
	}
	t.Run("plan approval", func(t *testing.T) {
		stage := askStages()[1]
		e := stage.setup(t)
		out, code := e.Run(stage.actor, stage.command(t, "ask-file", `{"ask":"approve","question":"Approve this?"}`)...)
		if code == 0 || !strings.Contains(out, "planning approval is requested by proposing a plan") || len(e.Board().Flags) != 0 {
			t.Fatal(code, out)
		}
		if run := clienv.RunRecord(e, "R1"); !run.Closed || run.ClosedReason == flow.CloseFlagged {
			t.Fatalf("run = %+v", run)
		}
	})
}

func TestRunAskFileRefusesBadFiles(t *testing.T) {
	credential := "ghp_" + strings.Repeat("x", 36)
	for _, tc := range []struct{ name, data, reason, message string }{
		{"malformed", `{"ask":`, "invalid ask in $METRONOME_ASK_FILE", "ask file must contain one JSON object with known fields"},
		{"unknown field", `{"ask":"answer","question":"Which?","choices":["a","b"]}`, "invalid ask in $METRONOME_ASK_FILE", "ask file must contain one JSON object with known fields"},
		{"array", `[{"ask":"answer","question":"Which?"}]`, "invalid ask in $METRONOME_ASK_FILE", "ask file must contain one JSON object with known fields"},
		{"two objects", `{"ask":"answer","question":"Which?"} {"ask":"answer","question":"Which?"}`, "invalid ask in $METRONOME_ASK_FILE", "ask file must contain one JSON object with known fields"},
		{"null", `null`, "invalid ask in $METRONOME_ASK_FILE", "ask file must contain one JSON object with known fields"},
		{"subject", `{"subject":{"kind":"item","id":"I1"},"ask":"answer","question":"Which?"}`, "invalid ask in $METRONOME_ASK_FILE", "ask file must not name a subject"},
		{"oversized", `{"ask":"answer","question":"` + strings.Repeat("x", 70*1024) + `"}`, "invalid ask in $METRONOME_ASK_FILE", "ask file must be at most 64 KiB"},
		{"invalid utf-8", "{\"ask\":\"answer\",\"question\":\"\xff\"}", "invalid ask in $METRONOME_ASK_FILE", "ask file must be valid UTF-8"},
		{"credential", `{"ask":"answer","question":"Use ` + credential + `"}`, "ask file contained a credential", "$METRONOME_ASK_FILE contains a credential"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := clienv.NewBriefEnv(t)
			stage := askStages()[0]
			out, code := e.Run(stage.actor, stage.command(t, "ask-file", tc.data)...)
			if code != 1 || !strings.Contains(out, tc.message) || !strings.Contains(out, "dropped R1 ("+tc.reason+")") {
				t.Fatalf("exit %d: %s", code, out)
			}
			if strings.Contains(out, credential) || strings.Contains(e.OK("pat", "events"), credential) {
				t.Fatal("the credential appeared in output or the event log")
			}
			if len(e.Board().Flags) != 0 {
				t.Fatal("a refused ask file raised an ask")
			}
			clienv.AssertRunClosed(e, flow.CloseReleased, "")
		})
	}
}

func TestRunAskFileWithAnotherOutputIsRefused(t *testing.T) {
	for _, stage := range askStages() {
		t.Run(stage.name, func(t *testing.T) {
			e := stage.setup(t)
			out, code := e.Run(stage.actor, stage.command(t, stage.outputVerb, stage.output, "ask-file", `{"ask":"answer","question":"`+askQuestion+`"}`)...)
			both := "both $METRONOME_ASK_FILE and " + stage.outputVar + " were written"
			if code != 1 || !strings.Contains(out, "refused the ask: "+both) || !strings.Contains(out, "dropped "+stage.runID+" ("+both+")") {
				t.Fatalf("exit %d: %s", code, out)
			}
			if len(e.Board().Flags) != 0 {
				t.Fatal("refused ask was raised")
			}
			if run := clienv.RunRecord(e, stage.runID); !run.Closed || run.ClosedReason != flow.CloseReleased {
				t.Fatalf("run = %+v", run)
			}
		})
	}
}

type askTransport struct {
	next   http.RoundTripper
	before func()
	replay bool
	flags  int
}

func (transport *askTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method != http.MethodPost || !strings.HasSuffix(req.URL.Path, "/flag") {
		return transport.next.RoundTrip(req)
	}
	transport.flags++
	if transport.before != nil {
		transport.before()
	}
	if transport.replay {
		body, err := req.GetBody()
		if err != nil {
			return nil, err
		}
		first := req.Clone(req.Context())
		first.Body = body
		response, err := transport.next.RoundTrip(first)
		if err != nil {
			return nil, err
		}
		response.Body.Close()
	}
	return transport.next.RoundTrip(req)
}

func TestRunAskFileOnClosedRunRecordsNothing(t *testing.T) {
	e := clienv.NewBriefEnv(t)
	real := e.HTTP
	transport := &askTransport{next: real.Transport}
	transport.before = func() {
		e.HTTP = real
		e.OK("laptop", "drop", "R1")
	}
	stage := askStages()[0]
	e.HTTP = &http.Client{Transport: transport}
	out, code := e.Run(stage.actor, stage.command(t, "ask-file", `{"ask":"answer","question":"`+askQuestion+`"}`)...)
	e.HTTP = real
	if code != 0 || transport.flags != 1 || !strings.Contains(out, "run R1 was already closed (wanted to raise an ask)") {
		t.Fatalf("exit %d, flag posts %d: %s", code, transport.flags, out)
	}
	if open, raised := askFlags(e); open != 0 || raised != 0 {
		t.Fatal("an ask was recorded for a closed run")
	}
	if run := clienv.RunRecord(e, "R1"); run.ClosedReason != flow.CloseReleased {
		t.Fatalf("run = %+v", run)
	}
}

func TestRunAskFileReplayRaisesOneAsk(t *testing.T) {
	e := clienv.NewBriefEnv(t)
	transport := &askTransport{next: e.HTTP.Transport, replay: true}
	real := e.HTTP
	e.HTTP = &http.Client{Transport: transport}
	stage := askStages()[0]
	out, code := e.Run(stage.actor, stage.command(t, "ask-file", `{"ask":"answer","question":"`+askQuestion+`"}`)...)
	e.HTTP = real
	if code != 0 || transport.flags != 1 || !strings.Contains(out, "raised answer ask on R1") {
		t.Fatalf("exit %d: %s", code, out)
	}
	if open, raised := askFlags(e); open != 1 || raised != 1 {
		t.Fatalf("replayed ask: %d open, %d raised", open, raised)
	}
	if run := clienv.RunRecord(e, "R1"); run.ClosedReason != flow.CloseFlagged {
		t.Fatalf("run = %+v", run)
	}
}

func TestRunWithoutAskFileKeepsItsOutput(t *testing.T) {
	for _, stage := range askStages() {
		t.Run(stage.name, func(t *testing.T) {
			e := stage.setup(t)
			out, code := e.Run(stage.actor, stage.command(t, stage.outputVerb, stage.output)...)
			if code != 0 || strings.Contains(out, "METRONOME_ASK_FILE") {
				t.Fatalf("exit %d: %s", code, out)
			}
			if run := clienv.RunRecord(e, stage.runID); !run.Closed || run.ClosedReason == flow.CloseFlagged || run.ClosedReason == flow.CloseReleased {
				t.Fatalf("run = %+v", run)
			}
		})
	}
}
