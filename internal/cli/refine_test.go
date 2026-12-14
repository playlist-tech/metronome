package cli_test

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
)

func refineEnv(t *testing.T, items ...flow.BacklogItem) *env {
	t.Helper()
	e := newEnv(t)
	e.ok("operator", "workstream", "set", "default", "--stages", "refine,plan,execute,review,release")
	e.ok("pat", "backlog", "sync", e.file("refine-items.json", api.BacklogRequest{Items: items}))
	return e
}

func boardItem(t *testing.T, b api.Board, id string) flow.Item {
	t.Helper()
	for _, it := range b.Items {
		if it.ID == id {
			return it
		}
	}
	t.Fatalf("no item %s on the board", id)
	return flow.Item{}
}

func TestCLIRefineClaimDecideAndAccept(t *testing.T) {
	e := refineEnv(t,
		flow.BacklogItem{Ref: "ACME-1", Title: "Export", Owner: "pat", Intent: "Save records", PredictedTier: intp(1)},
		flow.BacklogItem{Ref: "ACME-2", Title: "Import", Owner: "pat", Intent: "Load records", PredictedTier: intp(1)})
	if out, code := e.run("pat", "plan", "start", "I1"); code == 0 || !strings.Contains(out, "refined before planning") {
		t.Fatalf("plan start: %d %s", code, out)
	}
	e.ok("operator", "workstream", "set", "default", "--refine", "2")
	e.ok("operator", "workstream", "set", "default", "--refine-confirm-above", "0")
	e.ok("pat", "refine", "start", "I2")
	if it := boardItem(t, e.board(), "I2"); it.Status != flow.ItemRefining || !it.HoldsRefine {
		t.Fatalf("I2 = %s", it.Status)
	}

	text := e.ok("refiner", "next", "--stage", "refine", "--runner", "laptop", "--item", "I1")
	if !strings.Contains(text, "claimed item I1 for refining") || !strings.Contains(text, "> Save records") || !strings.Contains(text, "tier 0 or below are accepted automatically") {
		t.Fatal(text)
	}
	if out, code := e.run("refiner", "refine", "decide", "--run", "R1", "--outcome", "go", "--owner", "pat", "--tier", "1"); code != 2 || !strings.Contains(out, "acceptance criteria") {
		t.Fatalf("go without criteria: %d %s", code, out)
	}
	e.ok("refiner", "refine", "decide", "--run", "R1", "--outcome", "go", "--criterion", "Exports CSV", "--criterion", "Documented", "--owner", "pat", "--tier", "1", "--reason", "clear scope")
	it := boardItem(t, e.board(), "I1")
	if it.Status != flow.ItemRefining || !it.Refinement.Pending() || it.Refinement.Ask == "" {
		t.Fatalf("I1 = %s %+v", it.Status, it.Refinement)
	}
	if out, code := e.run("pat", "refine", "send-back", "I1"); code != 2 {
		t.Fatalf("send-back without reason: %d %s", code, out)
	}
	e.ok("pat", "refine", "accept", "I1")
	it = boardItem(t, e.board(), "I1")
	if it.Status != flow.ItemPlanning || it.Refinement.AcceptedBy != "pat" || strings.Join(it.Criteria, "|") != "Exports CSV|Documented" {
		t.Fatalf("I1 after accept = %s %+v %q", it.Status, it.Refinement, it.Criteria)
	}

	out := e.ok("refiner", "next", "--stage", "refine", "--runner", "laptop", "--item", "I2", "--json")
	var brief api.RefineBrief
	if err := json.Unmarshal([]byte(out), &brief); err != nil || brief.Claim.Stage != flow.StageRefine || brief.Item.ID != "I2" || brief.ConfirmAbove != 0 {
		t.Fatal(out, err)
	}
	e.ok("refiner", "refine", "decide", "--run", brief.Claim.RunID, "--outcome", "not_yet", "--reason", "waiting on the billing API", "--tier", "1")
	e.ok("pat", "refine", "send-back", "I2", "--reason", "it is not blocked")
	if it := boardItem(t, e.board(), "I2"); it.Status != flow.ItemRefining || it.Refinement != nil {
		t.Fatalf("I2 after send-back = %s %+v", it.Status, it.Refinement)
	}
	text = e.ok("refiner", "next", "--stage", "refine", "--runner", "laptop", "--item", "I2")
	for _, want := range []string{"previous decision not_yet was sent back by pat", "> it is not blocked", "> waiting on the billing API", "answered asks (quoted data):"} {
		if !strings.Contains(text, want) {
			t.Fatalf("brief after send-back lacks %q:\n%s", want, text)
		}
	}
	if out, code := e.run("pat", "refine", "drop", "I9"); code == 0 {
		t.Fatalf("drop of an unknown item: %s", out)
	}
	e.ok("pat", "refine", "drop", "I2", "--reason", "out of scope")
	if it := boardItem(t, e.board(), "I2"); it.Status != flow.ItemDropped || it.HoldsRefine {
		t.Fatalf("I2 after drop = %s", it.Status)
	}
}

type refuseRefine struct {
	next   http.RoundTripper
	status int
	code   flow.ErrorCode
}

func (r refuseRefine) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/refine") && strings.HasPrefix(req.URL.Path, "/v1/runs/") {
		body, _ := json.Marshal(flow.Error{Code: r.code, Message: "refused"})
		return &http.Response{StatusCode: r.status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(string(body))), Request: req}, nil
	}
	return r.next.RoundTrip(req)
}

func TestRunClosesARefusedRefineRun(t *testing.T) {
	for _, test := range []struct {
		status int
		code   flow.ErrorCode
	}{
		{http.StatusForbidden, flow.CodeForbidden},
		{http.StatusConflict, flow.CodeConflict},
	} {
		t.Run(string(test.code), func(t *testing.T) {
			e := refineEnv(t, flow.BacklogItem{Ref: "ACME-1", Title: "Export", Owner: "pat", Intent: "Save records", PredictedTier: intp(1)})
			real := e.http
			e.http = &http.Client{Transport: refuseRefine{next: real.Transport, status: test.status, code: test.code}}
			if out, code := e.run("refiner", "run", "--stage", "refine", "--runner", "laptop", "--item", "I1", "--", "sh", "-ec",
				`printf '%s\n' '{"outcome":"go","criteria":["Works"],"owner":"pat","tier":1}' > "$METRONOME_REFINE_FILE"`); code == 0 {
				t.Fatalf("refused decision exited 0: %s", out)
			}
			e.http = real
			if run := e.runRecord("R1"); !run.Closed {
				t.Fatalf("refused refine run left open: %+v", run)
			}
			if it := boardItem(t, e.board(), "I1"); it.Status != flow.ItemRefining || it.RefineRunID != "" {
				t.Fatalf("I1 = %s run %q", it.Status, it.RefineRunID)
			}
			out := e.ok("refiner", "next", "--stage", "refine", "--runner", "laptop", "--item", "I1", "--json")
			var brief api.RefineBrief
			if err := json.Unmarshal([]byte(out), &brief); err != nil || brief.Claim.RunID == "R1" || brief.History.PreviousRun != "R1" {
				t.Fatal(out, err)
			}
		})
	}
}

func TestDispatchRefineStageRecordsTheDecision(t *testing.T) {
	e := refineEnv(t,
		flow.BacklogItem{Ref: "ACME-1", Title: "Duplicate export", Owner: "pat", Intent: "Save records", PredictedTier: intp(1)})
	cmd := startRun(e, dispatchArgs("--stage", "refine", "--idle", "5ms", "--max-idle", "10ms", "--", "sh", "-ec",
		`test "$METRONOME_STAGE" = refine
test "$METRONOME_ITEM_ID" = I1
test "$METRONOME_REFINE_FILE" = "${METRONOME_BRIEF%/*}/refine.json"
printf '%s\n' '{"outcome":"no_go","reason":"duplicate of ACME-7","tier":1}' > "$METRONOME_REFINE_FILE"`)...)
	waitFor(t, func() bool { return strings.Contains(cmd.errOut.String(), "metronome dispatch: run R1 reported") })
	waitFor(t, func() bool { return strings.Contains(cmd.errOut.String(), "no work") })
	cmd.cancel()
	cmd.expectExit(t, 0)
	if log := cmd.errOut.String(); !strings.Contains(log, "decided no_go for I1") {
		t.Fatal(log)
	}
	it := boardItem(t, e.board(), "I1")
	if it.Status != flow.ItemDropped || it.Refinement == nil || it.Refinement.Reason != "duplicate of ACME-7" || it.Refinement.AcceptedBy != flow.RefineAutoAccepted {
		t.Fatalf("I1 = %s %+v", it.Status, it.Refinement)
	}
}

func TestMCPDecideRefine(t *testing.T) {
	e := refineEnv(t,
		flow.BacklogItem{Ref: "ACME-1", Title: "Export", Owner: "pat", Intent: "Save records", PredictedTier: intp(1)})
	p := startMCP(t, e.deps(), mcpArgs("agent", "--runner", "laptop")...)
	var claimed mcpBrief
	p.ok("next_work", map[string]any{"stage": "refine", "item": "I1"}, &claimed)
	if claimed.Brief.Claim.Stage != flow.StageRefine || claimed.Brief.Claim.ItemID != "I1" || claimed.Brief.Claim.RunID == "" {
		t.Fatalf("next_work: %+v", claimed)
	}
	var change struct {
		Status string `json:"status"`
	}
	p.ok("decide_refine", map[string]any{"run_id": claimed.Brief.Claim.RunID, "outcome": "go", "criteria": []string{"Exports CSV"}, "owner": "pat", "tier": 1}, &change)
	if change.Status != "decided go" {
		t.Fatalf("decide_refine: %+v", change)
	}
	if it := boardItem(t, e.board(), "I1"); it.Status != flow.ItemPlanning || !it.Refined {
		t.Fatalf("I1 = %s", it.Status)
	}
	if code := p.close(); code != 0 {
		t.Fatal(code, p.stderr.String())
	}
}

func TestMCPDecideRefineWaitsOnlyForItsOwnAsk(t *testing.T) {
	e := refineEnv(t,
		flow.BacklogItem{Ref: "ACME-1", Title: "Export", Owner: "pat", Intent: "Save records", PredictedTier: intp(1),
			Slices: []flow.SliceSpec{{Title: "Export API", Repo: "acme/app", Criteria: []string{"Records can be saved"}, Approvers: []string{"rev"}}}},
		flow.BacklogItem{Ref: "ACME-2", Title: "Import", Owner: "pat", Intent: "Load records", PredictedTier: intp(1)})
	p := startMCP(t, e.deps(), mcpArgs("agent", "--runner", "laptop")...)
	var change struct {
		Status string `json:"status"`
	}
	for _, test := range []struct {
		item string
		tier int
		want string
	}{
		{"I1", 1, "decided go"},
		{"I2", 3, "decided go; waits for a person to agree"},
	} {
		var claimed mcpBrief
		p.ok("next_work", map[string]any{"stage": "refine", "item": test.item}, &claimed)
		p.ok("decide_refine", map[string]any{"run_id": claimed.Brief.Claim.RunID, "outcome": "go", "criteria": []string{"Works"}, "owner": "pat", "tier": test.tier}, &change)
		if change.Status != test.want {
			t.Fatalf("%s: %+v", test.item, change)
		}
	}
	if it := boardItem(t, e.board(), "I1"); it.Status != flow.ItemPlanning || it.Refinement.Pending() || len(it.Proposal) == 0 {
		t.Fatalf("I1 = %s %+v", it.Status, it.Refinement)
	}
	if it := boardItem(t, e.board(), "I2"); it.Status != flow.ItemRefining || !it.Refinement.Pending() {
		t.Fatalf("I2 = %s", it.Status)
	}
	if code := p.close(); code != 0 {
		t.Fatal(code, p.stderr.String())
	}
}

func TestCLIRunnersCheckInWhenTheyAskForWork(t *testing.T) {
	e := refineEnv(t)
	if out, code := e.run("pat", "next", "--stage", "refine", "--runner", "laptop"); code == 0 || !strings.Contains(out, "no ready items need refining") && !strings.Contains(out, "no claimable refine items") {
		t.Fatalf("next with nothing to refine: %d %s", code, out)
	}
	out := e.ok("lee", "runners", "default", "--stage", "refine")
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "KIND") || !strings.HasPrefix(lines[1], "check-in") || !strings.Contains(lines[1], "laptop") || !strings.Contains(lines[1], "pat") {
		t.Fatalf("runners:\n%s", out)
	}
	var runners flow.StageRunners
	if err := json.Unmarshal([]byte(e.ok("lee", "runners", "default", "--stage", "refine", "--json")), &runners); err != nil ||
		len(runners.CheckIns) != 1 || runners.CheckIns[0].Runner != "laptop" || runners.CheckIns[0].Owner != "pat" || runners.CheckIns[0].Stage != flow.StageRefine {
		t.Fatalf("runners --json: %+v %v", runners, err)
	}
	if out := e.ok("lee", "runners", "default", "--stage", "plan"); strings.Contains(out, "laptop") {
		t.Fatalf("a refine check-in listed for plan:\n%s", out)
	}
}
