package cli_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

func TestFinishedCLIPrintsTheServedBasis(t *testing.T) {
	ctx := t.Context()
	eng, err := flow.NewEngine(ctx, clienv.OperatedConfig(), store.NewMemory(), nil)
	if err != nil {
		t.Fatal(err)
	}
	e := &env{T: t, HTTP: &http.Client{Transport: clienv.HandlerTransport{Handler: api.Handler(eng)}}, Dir: t.TempDir()}
	ok := func(_ flow.Result, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	merge := func(id string, number int) {
		t.Helper()
		ok(eng.StartPlan(ctx, "pat", "", "", id))
		ok(eng.ApprovePlan(ctx, "pat", "", id, nil))
		result, err := eng.Claim(ctx, "runner", "", "runner", "", id+".1")
		if err != nil {
			t.Fatal(err)
		}
		claim, found := flow.ClaimFrom(result)
		if !found {
			t.Fatal("missing slice claim")
		}
		ok(eng.Submit(ctx, "runner", "", claim.RunID, "branch-"+id))
		ok(eng.PROpened(ctx, "github", "", claim.SliceID, "acme/app", number, "head"))
		ok(eng.ChecksCompleted(ctx, "github", "", claim.SliceID, "head", true))
		ok(eng.ReadyForReview(ctx, "github", "", claim.SliceID))
		ok(eng.PRApproved(ctx, "github", "", claim.SliceID, "head", "rev"))
		ok(eng.PRMerged(ctx, "github", "", claim.SliceID, "rev"))
	}
	one, two := 1, 2
	ok(eng.SyncBacklog(ctx, "pat", "", "default", []flow.BacklogItem{
		{Ref: "ACME-1", Title: "Merged work", Owner: "pat", PredictedTier: &one, Slices: []flow.SliceSpec{{Title: "API", Repo: "acme/app"}}},
		{Ref: "ACME-2", Title: "Released by hand", Owner: "pat", PredictedTier: &two, Slices: []flow.SliceSpec{{Title: "API", Repo: "acme/app"}}},
		{Ref: "ACME-3", Title: "Deployed by hand", Owner: "pat", PredictedTier: &one, Slices: []flow.SliceSpec{{Title: "API", Repo: "acme/app"}}},
		{Ref: "ACME-4", Title: "Dropped work", Owner: "pat"},
	}))
	merge("I1", 1)
	merge("I2", 2)
	ok(eng.ReleaseDone(ctx, "operator", "", "I2"))
	ok(eng.SetReleaseSettings(ctx, "operator", "", flow.DefaultWorkstream, flow.PartialReleaseSettings{Deploy: new(true)}))
	merge("I3", 3)
	ok(eng.RecordDeploy(ctx, "pat", "", "I3", "", "ran the script"))
	ok(eng.StartPlan(ctx, "pat", "", "", "I4"))
	ok(eng.DropPlan(ctx, "pat", "", "I4"))

	var page api.FinishedPage
	if err := json.Unmarshal([]byte(e.OK("operator", "finished", "--workstream", "default", "--json")), &page); err != nil {
		t.Fatal(err)
	}
	var board api.Board
	if err := json.Unmarshal([]byte(e.OK("operator", "board", "--workstream", "default", "--json")), &board); err != nil {
		t.Fatal(err)
	}
	detail := map[string]string{}
	for _, it := range board.Items {
		detail[it.ID] = it.FinishBasis
	}
	served := map[string]string{}
	eng.View(func(s *flow.State) {
		for id := range s.Items {
			view := s.ItemView(id)
			served[id] = s.FinishBasis(&view)
		}
	})
	want := map[string]string{"I1": "merged/merged-only", "I2": "released/confirmed-by-person", "I3": "deployed/confirmed-by-person", "I4": "dropped/"}
	got := map[string]string{}
	for _, entry := range page.Finished {
		got[entry.Item.ID] = entry.How + "/" + entry.Basis
		if detail[entry.Item.ID] != entry.Basis || served[entry.Item.ID] != entry.Basis {
			t.Errorf("%s basis: CLI %q, item detail %q, flow %q", entry.Item.ID, entry.Basis, detail[entry.Item.ID], served[entry.Item.ID])
		}
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("finished %v, want %v", got, want)
	}

	text := e.OK("operator", "finished", "--workstream", "default")
	lines := strings.Split(strings.TrimSpace(text), "\n")
	if len(lines) != 5 || strings.Join(strings.Fields(lines[0]), " ") != "FINISHED ITEM REF HOW BASIS BY TITLE" {
		t.Fatalf("text output:\n%s", text)
	}
	printed := map[string]string{}
	for _, line := range lines[1:] {
		fields := strings.Fields(line)
		printed[fields[1]] = fields[3] + "/" + strings.TrimPrefix(fields[4], "-")
	}
	if fmt.Sprint(printed) != fmt.Sprint(want) {
		t.Fatalf("printed %v, want %v:\n%s", printed, want, text)
	}

	filtered := e.OK("operator", "finished", "--workstream", "default", "--basis", flow.BasisConfirmedByPerson, "--how", "deployed")
	if lines := strings.Split(strings.TrimSpace(filtered), "\n"); len(lines) != 2 || !strings.Contains(lines[1], "I3") {
		t.Fatalf("filtered output:\n%s", filtered)
	}
	if out, code := e.Run("operator", "finished", "--basis", "deployed"); code == 0 || !strings.Contains(out, "basis must be") {
		t.Fatalf("invalid basis: %d %s", code, out)
	}
}
