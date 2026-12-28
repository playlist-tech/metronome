package cli

import (
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

func TestRouterEnvHoldsNoMetronomeCredential(t *testing.T) {
	base := []string{"PATH=/usr/bin", "METRONOME_TOKEN=secret", "METRONOME_URL=http://127.0.0.1:1", "METRONOME_BOARD_URL=http://board", "GITHUB_TOKEN=gh-secret", "GH_TOKEN=gh-secret"}
	env := routeEnv(base, []string{"METRONOME_PARAM_TEAM=data"}, "default", "owners")
	joined := strings.Join(env, "\n")
	for _, leaked := range []string{"secret", "METRONOME_URL", "METRONOME_BOARD_URL", "METRONOME_TOKEN", "GITHUB_TOKEN"} {
		if strings.Contains(joined, leaked) {
			t.Fatalf("router environment carries %q: %v", leaked, env)
		}
	}
	for _, kept := range []string{"PATH=/usr/bin", "METRONOME_PARAM_TEAM=data", "METRONOME_ROUTER=owners", "METRONOME_WORKSTREAM=default"} {
		if !strings.Contains(joined, kept) {
			t.Fatalf("router environment lost %q: %v", kept, env)
		}
	}
}

func TestRunRouterReadsTheBriefOnStdinOnly(t *testing.T) {
	batch := flow.RouteBatch{SchemaVersion: 1, Workstream: "default", Router: "owners", Asks: []flow.RouteBrief{{FlagID: "F1", HandoffID: "rh-1", Question: "Which database?"}}}
	script := `input=$(cat); case "$input" in *'"flag_id":"F1"'*) ;; *) exit 3;; esac; case "$*" in *Which*) exit 4;; esac; printf '{"answers":[{"flag_id":"F1","handoff_id":"rh-1","answer":"Postgres","answered_by":"lee","kind":"person","verification":"signed in"}]}'`
	reply, err := runRouter(t.Context(), []string{"/bin/sh", "-c", script, "router"}, []string{"PATH=/usr/bin:/bin"}, batch, 10*time.Second)
	if err != nil || len(reply.Answers) != 1 || reply.Answers[0].AnsweredBy != "lee" {
		t.Fatalf("reply = %+v, %v", reply, err)
	}
}

func TestRunRouterRejectsAnAnswerForAHandoffItNeverIssued(t *testing.T) {
	batch := flow.RouteBatch{SchemaVersion: 1, Asks: []flow.RouteBrief{{FlagID: "F1", HandoffID: "rh-1", Question: "q"}}}
	script := `cat >/dev/null; printf '{"answers":[{"flag_id":"F1","handoff_id":"rh-other","answer":"x","answered_by":"lee","kind":"person","verification":"v"}]}'`
	if _, err := runRouter(t.Context(), []string{"/bin/sh", "-c", script}, []string{"PATH=/usr/bin:/bin"}, batch, 10*time.Second); err == nil {
		t.Fatal("an answer with a handoff id the host never issued was accepted")
	}
}

func TestRunRouterTimesOut(t *testing.T) {
	batch := flow.RouteBatch{SchemaVersion: 1, Asks: []flow.RouteBrief{{FlagID: "F1", HandoffID: "rh-1"}}}
	if _, err := runRouter(t.Context(), []string{"/bin/sh", "-c", "sleep 30"}, []string{"PATH=/usr/bin:/bin"}, batch, 200*time.Millisecond); err != errRouteTimeout {
		t.Fatalf("err = %v, want the timeout", err)
	}
}
