package clienv

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/cli"
	"github.com/jystringfellow/metronome/internal/clitest"
	"github.com/jystringfellow/metronome/internal/flow"
)

type RunningCommand struct {
	Out, ErrOut RunOutputBuffer
	Code        int
	Done        chan struct{}
	Cancel      context.CancelFunc
}

func StartRun(e *Env, args ...string) *RunningCommand {
	e.T.Helper()
	return StartRunWithTerminal(e, false, args...)
}

func (cmd *RunningCommand) ExpectExit(t *testing.T, code int) {
	t.Helper()
	select {
	case <-cmd.Done:
		if cmd.Code != code {
			t.Fatalf("run exited %d, want %d: %s%s", cmd.Code, code, cmd.Out.String(), cmd.ErrOut.String())
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("run did not finish: %s", cmd.ErrOut.String())
	}
}

func AssertRunClosed(e *Env, reason, branch string) {
	e.T.Helper()
	var closed bool
	for _, event := range RunEvents(e) {
		if closed && (event.Kind == flow.EvHeartbeat || event.Kind == flow.EvRunClosed) {
			e.T.Fatalf("unexpected event after run closed: %+v", event)
		}
		if event.Kind == flow.EvRunClosed {
			closed = true
			if event.Data.Reason != reason || event.Data.Branch != branch {
				e.T.Fatalf("closed: %+v, want %s on %q", event.Data, reason, branch)
			}
		}
	}
	if !closed {
		e.T.Fatal("run was not closed")
	}
	if len(e.Board().Runs) != 0 {
		e.T.Fatal("run still open")
	}
}

func IsCloseRequest(req *http.Request) bool {
	return req.URL.Path == "/v1/runs/R1/submit" || req.URL.Path == "/v1/runs/R1/release"
}

func WriteRemote(e *Env, name, data string) {
	e.T.Helper()
	path := filepath.Join(e.Dir, name)
	if err := os.WriteFile(path+".tmp", []byte(data), 0600); err != nil {
		e.T.Fatal(err)
	}
	if err := os.Rename(path+".tmp", path); err != nil {
		e.T.Fatal(err)
	}
}

func RemoteArgs(e *Env, submit ...string) []string {
	e.T.Helper()
	if len(submit) == 0 {
		submit = []string{"remote-submit", e.Dir}
	}
	return append([]string{"run", "--runner", "example", "--remote", "--every", "20ms", "--poll", "10ms", "--"}, clitest.Helper(e.T, submit...)...)
}

func RequirePlanProposalAudit(t *testing.T, events []flow.Event, runID, runner, claimant string, identity flow.EventAuth, scoped bool) {
	t.Helper()
	var claim, proposal *flow.Event
	var auditID string
	for _, event := range events {
		if event.Type != flow.EvPlanClaimed && event.Type != flow.EvPlanProposed {
			continue
		}
		var data struct {
			RunID     string `json:"run_id"`
			RunnerID  string `json:"runner_id"`
			TokenHash string `json:"token_hash"`
			Source    string `json:"source"`
		}
		if err := json.Unmarshal(event.Data, &data); err != nil {
			t.Fatal(err)
		}
		if data.RunID != runID {
			continue
		}
		if event.Actor != claimant {
			t.Fatalf("event %s does not name claimant %s", event.Type, claimant)
		}
		if event.Type == flow.EvPlanClaimed {
			if claim != nil || data.RunnerID != runner || len(data.TokenHash) != 64 {
				t.Fatal("claim missing runner or token hash, or repeated")
			}
			claim, auditID = &event, data.TokenHash[:16]
		} else {
			if proposal != nil {
				t.Fatal("proposal was repeated")
			}
			if scoped && (data.Source != "run" || data.RunnerID != runner) || !scoped && (data.Source != "claimant" || data.RunnerID != "") {
				t.Fatal("proposal has incorrect source or runner attribution")
			}
			proposal = &event
		}
	}
	if claim == nil || proposal == nil || claim.Seq >= proposal.Seq {
		t.Fatal("missing matching claim and proposal events")
	}
	if identity == (flow.EventAuth{}) {
		if claim.Auth != nil {
			t.Fatal("unsigned claim had auth metadata")
		}
	} else if claim.Auth == nil || *claim.Auth != identity {
		t.Fatal("claim did not use the person's sign-in")
	}
	if scoped {
		identity.RunToken = auditID
		if proposal.Auth == nil || *proposal.Auth != identity {
			t.Fatal("proposal did not use the fresh claim token and its identity")
		}
	} else if proposal.Auth != nil {
		t.Fatal("proposal on non-loopback HTTP used a bearer")
	}
}

func StartRunWithTerminal(e *Env, terminal bool, args ...string) *RunningCommand {
	e.T.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	command := &RunningCommand{Done: make(chan struct{}), Cancel: cancel}
	e.T.Cleanup(func() {
		cancel()
		<-command.Done
	})
	go func() {
		defer close(command.Done)
		deps := e.Deps()
		deps.Terminal = func() bool { return terminal }
		command.Code = cli.RunWithDeps(ctx, append([]string{"--server", "http://metronome.test", "--as", "laptop"}, args...), &command.Out, &command.ErrOut, deps)
	}()
	return command
}

func RunEvents(e *Env) []RunEvent {
	e.T.Helper()
	var events []RunEvent
	for _, line := range strings.Split(strings.TrimSpace(e.OK("pat", "events")), "\n") {
		if line == "" || strings.HasPrefix(line, "  decision on ") {
			continue
		}
		parts := strings.SplitN(line, "\t", 5)
		if len(parts) != 5 {
			e.T.Fatalf("invalid event line: %q", line)
		}
		event := RunEvent{Kind: parts[3]}
		if err := json.Unmarshal([]byte(parts[4]), &event.Data); err != nil {
			e.T.Fatal(err)
		}
		if event.Data.RunID == "R1" {
			events = append(events, event)
		}
	}
	return events
}

type RunEvent struct {
	Kind string
	Data struct {
		RunID      string    `json:"run_id"`
		Reason     string    `json:"reason"`
		Branch     string    `json:"branch"`
		LeaseUntil time.Time `json:"lease_until"`
	}
}

func RaiseCLIHold(e *Env, sliceID, owner string) string {
	e.T.Helper()
	out := e.OK("pat", "ask", "--slice", sliceID, "--type", "decide", "--question", "Wait for ACME-7?", "--owner", owner)
	for _, line := range strings.Split(out, "\n") {
		fields := strings.SplitN(line, "\t", 3)
		if len(fields) == 3 && fields[1] == flow.EvFlagRaised {
			var payload struct {
				FlagID string `json:"flag_id"`
			}
			if err := json.Unmarshal([]byte(fields[2]), &payload); err != nil || payload.FlagID == "" {
				e.T.Fatal(line, err)
			}
			return payload.FlagID
		}
	}
	e.T.Fatalf("missing flag_raised: %s", out)
	return ""
}
