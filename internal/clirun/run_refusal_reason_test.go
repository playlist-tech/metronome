package clirun_test

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
)

type refuseAt struct {
	next    http.RoundTripper
	suffix  string
	status  int
	code    flow.ErrorCode
	message string
}

func (r refuseAt) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodPost && strings.HasPrefix(req.URL.Path, "/v1/runs/") && strings.HasSuffix(req.URL.Path, r.suffix) {
		body, _ := json.Marshal(flow.Error{Code: r.code, Message: r.message})
		return &http.Response{StatusCode: r.status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(string(body))), Request: req}, nil
	}
	return r.next.RoundTrip(req)
}

type refusalCase struct {
	name, suffix, prefix string
	stage                int
	code                 flow.ErrorCode
	status               int
	verb, output         string
}

func refusalCases() []refusalCase {
	return []refusalCase{
		{name: "refine forbidden", suffix: "/refine", prefix: "refused refine decision", stage: 2, code: flow.CodeForbidden, status: http.StatusForbidden},
		{name: "refine invalid", suffix: "/refine", prefix: "invalid refine decision", stage: 2, code: flow.CodeInvalid, status: http.StatusBadRequest},
		{name: "plan invalid", suffix: "/propose", prefix: "invalid plan", stage: 1, code: flow.CodeInvalid, status: http.StatusBadRequest},
		{name: "release report invalid", suffix: "/release-report", prefix: "invalid release report", stage: 3, code: flow.CodeInvalid, status: http.StatusBadRequest},
		{name: "ask invalid", suffix: "/flag", prefix: "invalid ask", stage: 0, code: flow.CodeInvalid, status: http.StatusBadRequest, verb: "ask-file", output: `{"ask":"answer","question":"Which format?"}`},
	}
}

func (c refusalCase) run(t *testing.T, message string) (*env, flow.Run) {
	t.Helper()
	stage := askStages()[c.stage]
	e := stage.setup(t)
	real := e.HTTP
	e.HTTP = &http.Client{Transport: refuseAt{next: real.Transport, suffix: c.suffix, status: c.status, code: c.code, message: message}}
	verb, output := stage.outputVerb, stage.output
	if c.verb != "" {
		verb, output = c.verb, c.output
	}
	if out, code := e.Run(stage.actor, stage.command(t, verb, output)...); code == 0 {
		t.Fatalf("refused close exited 0: %s", out)
	}
	e.HTTP = real
	run := clienv.RunRecord(e, stage.runID)
	if !run.Closed {
		t.Fatalf("refused run left open: %+v", run)
	}
	return e, run
}

func TestRefusedCloseRecordsTheServiceMessage(t *testing.T) {
	for _, c := range refusalCases() {
		t.Run(c.name, func(t *testing.T) {
			_, run := c.run(t, "the service said no because of reasons")
			if want := c.prefix + ": the service said no because of reasons"; run.GiveUpReason != want || run.ActNext != flow.ActNextRunner {
				t.Fatalf("give-up reason = %q, want %q", run.GiveUpReason, want)
			}
		})
	}
}

func TestRefusedCloseReasonIsOneLineWithinTheLimitAndKeepsItsPrefix(t *testing.T) {
	for _, c := range refusalCases() {
		t.Run(c.name, func(t *testing.T) {
			_, run := c.run(t, "first line\nsecond line "+strings.Repeat("é", 600))
			if len(run.GiveUpReason) > flow.GiveUpReasonLimit || strings.ContainsAny(run.GiveUpReason, "\n\r") || !strings.HasPrefix(run.GiveUpReason, c.prefix+": first line second line ") {
				t.Fatalf("give-up reason = %q", run.GiveUpReason)
			}
		})
	}
}

func TestRefusedCloseReasonNeverHoldsACredential(t *testing.T) {
	githubToken := "ghp_" + strings.Repeat("A", 36)
	runToken := "mrt_abc_" + strings.Repeat("B", 43)
	for _, c := range refusalCases() {
		t.Run(c.name, func(t *testing.T) {
			e, run := c.run(t, `new item owner "`+githubToken+`" requires a role; token `+runToken)
			if !strings.HasPrefix(run.GiveUpReason, c.prefix+": ") || !strings.Contains(run.GiveUpReason, "requires a role") {
				t.Fatalf("give-up reason = %q", run.GiveUpReason)
			}
			seen := []string{run.GiveUpReason, e.OK("pat", "events")}
			if c.stage == 2 {
				seen = append(seen, e.OK("refiner", "next", "--stage", "refine", "--runner", "laptop", "--item", "I1", "--json"))
			}
			for _, text := range seen {
				if strings.Contains(text, githubToken) || strings.Contains(text, runToken) {
					t.Fatalf("a credential leaked: %s", text)
				}
			}
		})
	}
}

func TestNextRefineBriefCarriesThePreviousRefusal(t *testing.T) {
	const message = `new item owner "stranger" requires a workstream collaborator, owner or operator role`
	c := refusalCases()[0]
	e, _ := c.run(t, message)
	out := e.OK("refiner", "next", "--stage", "refine", "--runner", "laptop", "--item", "I1", "--json")
	var brief api.RefineBrief
	if err := json.Unmarshal([]byte(out), &brief); err != nil || brief.History.PreviousRun != "R1" || brief.History.GiveUpReason != "refused refine decision: "+message {
		t.Fatal(out, err)
	}
	for _, want := range []string{"keep the owner as it is", "workstream role (collaborator, owner or operator)", "same form as item.owner"} {
		if !strings.Contains(brief.OwnerRule, want) {
			t.Fatalf("owner_rule %q lacks %q", brief.OwnerRule, want)
		}
	}
}

func TestRefineTextBriefStatesTheOwnerRule(t *testing.T) {
	e := clienv.RefineEnv(t, flow.BacklogItem{Ref: "ACME-1", Title: "Export", Owner: "pat", Intent: "Save records", PredictedTier: clienv.Intp(1)})
	text := e.OK("refiner", "next", "--stage", "refine", "--runner", "laptop", "--item", "I1")
	for _, want := range []string{"owner: pat\n", "owner rule: keep the owner as it is unless there is a reason to change it", "workstream role (collaborator, owner or operator)", "same form as the owner line above"} {
		if !strings.Contains(text, want) {
			t.Fatalf("text brief lacks %q:\n%s", want, text)
		}
	}
}
