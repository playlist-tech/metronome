package cli_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

func TestBoardAndListWorkShowTheBlockerChain(t *testing.T) {
	ctx := t.Context()
	clock := clienv.NewRunClock()
	eng, err := flow.NewEngine(ctx, clienv.OperatedConfig(), store.NewMemory(), clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	check := func(result flow.Result, err error) { t.Helper(); clienv.MustWrite(t, result, err) }
	spec := func(after []int, afterItems ...string) flow.SliceSpec {
		return flow.SliceSpec{Title: "slice", Repo: "acme/app", Approvers: []string{"rev"}, After: after, AfterItems: afterItems}
	}
	check(eng.SyncBacklog(ctx, "pat", "", "", []flow.BacklogItem{
		{Ref: "ACME-1", Title: "chain", Owner: "pat", Slices: []flow.SliceSpec{spec(nil), spec([]int{1}), spec([]int{2})}},
		{Ref: "ACME-2", Title: "first", Owner: "kim"},
		{Ref: "ACME-3", Title: "second", Owner: "lee", After: []string{"ACME-2"}},
		{Ref: "ACME-4", Title: "mixed", Owner: "pat", Slices: []flow.SliceSpec{spec(nil, "ACME-3"), spec([]int{1})}},
	}))
	for _, id := range []string{"I1", "I4"} {
		check(eng.StartPlan(ctx, "pat", "", "", id))
		check(eng.ApprovePlan(ctx, "pat", "", id, nil))
	}
	clock.Advance(time.Hour)
	check(eng.Claim(ctx, "runner", "", "runner", "", "I1.1"))
	clock.Advance(2 * time.Hour)

	e := &env{T: t, HTTP: &http.Client{Transport: clienv.HandlerTransport{Handler: api.Handler(eng)}}, Dir: t.TempDir(), Clock: clock}
	board := e.Board()
	if len(board.Blockers) != 4 {
		t.Fatalf("blockers = %+v", board.Blockers)
	}
	text := e.OK("pat", "board")
	for _, line := range []string{
		"I1.2: blocked by slice I1.1 waiting for its run to finish, owner pat, last moved 2h0m0s ago, 2 slices waiting behind it",
		"I1.3: blocked by slice I1.1 waiting for its run to finish, owner pat, last moved 2h0m0s ago, 2 slices waiting behind it",
		"I4.1: blocked by item I2 (ACME-2) waiting for someone to start it, owner kim, last moved 3h0m0s ago, 2 slices waiting behind it",
		"I4.2: blocked by item I2 (ACME-2) waiting for someone to start it, owner kim, last moved 3h0m0s ago, 2 slices waiting behind it",
	} {
		if !strings.Contains(text, line+"\n") {
			t.Fatalf("board output lacks %q:\n%s", line, text)
		}
	}

	p := clienv.StartMCP(t, e.Deps(), clienv.MCPArgs("pat")...)
	var work struct {
		Slices []struct {
			ID      string             `json:"id"`
			Blocker *flow.SliceBlocker `json:"blocker"`
		} `json:"slices"`
	}
	p.OK("list_work", nil, &work)
	got := map[string]*flow.SliceBlocker{}
	for _, sl := range work.Slices {
		got[sl.ID] = sl.Blocker
	}
	if got["I1.1"] != nil {
		t.Fatalf("running slice has a blocker: %+v", got["I1.1"])
	}
	mixed := got["I4.2"]
	if mixed == nil || mixed.Kind != flow.BlockerItem || mixed.ID != "I2" || mixed.Owner != "kim" || mixed.WaitingFor != "someone to start it" ||
		mixed.Behind != 2 || strings.Join(mixed.Chain, ",") != "I4.1,I3,I2" || !mixed.LastMoved.Equal(clock.Now().Add(-3*time.Hour)) {
		t.Fatalf("mixed chain blocker = %+v", mixed)
	}
	if b := got["I4.1"]; b == nil || strings.Join(b.Chain, ",") != "I3,I2" {
		t.Fatalf("item chain blocker = %+v", b)
	}
	if b := got["I1.3"]; b == nil || b.ID != "I1.1" || b.Owner != "pat" || b.Behind != 2 || !b.LastMoved.Equal(clock.Now().Add(-2*time.Hour)) {
		t.Fatalf("slice chain blocker = %+v", b)
	}
}
