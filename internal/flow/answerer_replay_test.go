package flow

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

func replayAnswererFixture(t *testing.T, name string) *State {
	t.Helper()
	file, err := os.Open("testdata/" + name + ".jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	state := NewState()
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		if bytes.Contains(scanner.Bytes(), []byte(`"answerer"`)) {
			t.Fatalf("fixture already records an answerer: %s", scanner.Bytes())
		}
		var event Event
		if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
			t.Fatal(err)
		}
		if err := state.Apply(event); err != nil {
			t.Fatal(err)
		}
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	got, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("testdata/" + name + ".golden.json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(append(got, '\n'), want) {
		t.Fatalf("old log replayed to a different state:\n%s", got)
	}
	return state
}

func TestPreAnswererLogReplaysUnchangedAndKeepsItsAnswerers(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Operators = []string{"operator"}
	for _, tc := range []struct {
		fixture           string
		flagID            string
		want              Answerer
		admitted, refused []string
	}{
		{"pre_ask_answerer_signoff", "F2", AnswererItemOwner, []string{"pat", "operator"}, []string{"sam", "approver"}},
		{"pre_ask_answerer_rollout", "F2", AnswererItemOwner, []string{"pat", "operator"}, []string{"owner", "grace"}},
		{"pre_ask_answerer_rollout", "F3", AnswererReleaseOwner, []string{"grace", "owner", "operator"}, []string{"pat", "sam"}},
		{"pre_ask_answerer_cleanup", "F2", AnswererItemOwner, []string{"pat", "operator"}, []string{"owner", "sam"}},
	} {
		t.Run(tc.fixture+"/"+tc.flagID, func(t *testing.T) {
			state := replayAnswererFixture(t, tc.fixture)
			f := state.Flags[tc.flagID]
			if f == nil || f.Answerer != "" {
				t.Fatalf("flag %s = %+v, want an ask with no recorded answerer", tc.flagID, f)
			}
			if got := state.effectiveAnswerer(f); got != tc.want {
				t.Fatalf("effective answerer of %s = %q, want %q", f.ID, got, tc.want)
			}
			for _, actor := range tc.admitted {
				if err := state.checkAnswerer(cfg, f, actor); err != nil {
					t.Errorf("%s answering %s: %v", actor, f.ID, err)
				}
			}
			for _, actor := range tc.refused {
				if err := state.checkAnswerer(cfg, f, actor); CodeOf(err) != CodeForbidden || !strings.Contains(err.Error(), "it stays open") {
					t.Errorf("%s answering %s: %v, want forbidden", actor, f.ID, err)
				}
			}
		})
	}
}
