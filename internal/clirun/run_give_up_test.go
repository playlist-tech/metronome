package clirun_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/clitest"
	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
)

func droppedRun(e *env) flow.Run {
	e.T.Helper()
	clienv.AssertRunClosed(e, flow.CloseReleased, "")
	client := api.Client{BaseURL: "http://example.com", HTTP: e.HTTP}
	var run flow.Run
	if err := client.Get(e.T.Context(), "/v1/runs/R1", &run); err != nil {
		e.T.Fatal(err)
	}
	if run.ActNext != flow.ActNextRunner || len(run.GiveUpReason) > flow.GiveUpReasonLimit || !utf8.ValidString(run.GiveUpReason) || strings.ContainsAny(run.GiveUpReason, "\n\r") {
		e.T.Fatalf("automatic give-up must be one line within the limit with act_next runner: %q %q", run.GiveUpReason, run.ActNext)
	}
	return run
}

func TestRunDropRecordsGiveUpReason(t *testing.T) {
	for _, tc := range []struct {
		name   string
		args   []string
		code   int
		reason string
	}{
		{"nonzero exit", []string{"branch", "metronome/I1.1", "exit", "3"}, 3, "command exited 3"},
		{"no branch", []string{"exit", "0"}, 0, "no branch in $METRONOME_BRANCH_FILE"},
		{"empty branch", []string{"branch", " \t"}, 0, "no branch in $METRONOME_BRANCH_FILE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := clienv.NewBriefEnv(t)
			_, errOut, code := e.RunOutput("laptop", append([]string{"run", "--runner", "laptop", "--"}, clitest.Helper(t, tc.args...)...)...)
			if code != tc.code {
				t.Fatalf("run exited %d: %s", code, errOut)
			}
			if run := droppedRun(e); run.GiveUpReason != tc.reason {
				t.Fatalf("give-up reason = %q, want %q", run.GiveUpReason, tc.reason)
			}
		})
	}
}

func TestRemoteDropRecordsGiveUpReason(t *testing.T) {
	githubToken := "ghp_" + strings.Repeat("A", 36)
	for _, tc := range []struct {
		name, status, prefix string
	}{
		{"failed", "failed out of memory", "remote task T1 failed: out of memory"},
		{"cancelled", "cancelled by operator", "remote task T1 cancelled: by operator"},
		{"over-long", "failed by platform " + strings.Repeat("é", 512), "remote task T1 failed: by platform éé"},
		{"credential", "failed push with " + githubToken + " refused", "remote task T1 failed: push with [redacted] refused"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := clienv.NewBriefEnv(t)
			clienv.WriteRemote(e, "state", tc.status)
			out, code := e.Run("pat", clienv.RemoteArgs(e)...)
			if code != 1 || !strings.Contains(out, "dropped R1") {
				t.Fatal(code, out)
			}
			run := droppedRun(e)
			if !strings.HasPrefix(run.GiveUpReason, tc.prefix) || strings.Contains(run.GiveUpReason, githubToken) {
				t.Fatalf("give-up reason = %q, want prefix %q", run.GiveUpReason, tc.prefix)
			}
		})
	}
}

func TestRunDropWithRefusedReasonStillCloses(t *testing.T) {
	e := clienv.NewBriefEnv(t)
	handler := e.HTTP.Transport.(clienv.HandlerTransport).Handler
	var sent []api.ReleaseRequest
	e.HTTP.Transport = clienv.HandlerTransport{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/runs/R1/release" {
			data, _ := io.ReadAll(r.Body)
			var body api.ReleaseRequest
			if err := json.Unmarshal(data, &body); err != nil {
				t.Error(err)
			}
			sent = append(sent, body)
			r.Body = io.NopCloser(bytes.NewReader(data))
			if body.GiveUpReason != flow.GiveUpReasonWithheld {
				http.Error(w, `{"code":"invalid","message":"give-up reason must be one UTF-8 line of at most 500 bytes without control characters or credentials"}`, http.StatusBadRequest)
				return
			}
		}
		handler.ServeHTTP(w, r)
	})}
	_, errOut, code := e.RunOutput("laptop", append([]string{"run", "--runner", "laptop", "--"}, clitest.Helper(t, "exit", "3")...)...)
	if code != 3 {
		t.Fatalf("run exited %d: %s", code, errOut)
	}
	if len(sent) != 2 || sent[0].GiveUpReason != "command exited 3" || sent[1].GiveUpReason != flow.GiveUpReasonWithheld || sent[1].ActNext != flow.ActNextRunner {
		t.Fatalf("release attempts = %+v", sent)
	}
	if run := droppedRun(e); run.GiveUpReason != flow.GiveUpReasonWithheld {
		t.Fatalf("give-up reason = %q, want the generic reason", run.GiveUpReason)
	}
}
