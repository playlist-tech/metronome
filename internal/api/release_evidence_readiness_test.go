package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

func TestReleaseEvidenceMissingReadinessOnTheReadyRouteAndTheBoard(t *testing.T) {
	now := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	storage := store.NewMemory()
	eng, err := flow.NewEngine(t.Context(), operatedConfig(), storage, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	ok, ctx, tier := boardRequireResult(t), t.Context(), 2
	ok(eng.SyncBacklog(ctx, "operator", "", "", []flow.BacklogItem{{Ref: "ACME-1", Title: "item", Owner: "pat", PredictedTier: &tier, Criteria: []string{"Works offline"}}}))
	ok(eng.StartPlan(ctx, "operator", "", "", "I1"))
	ok(eng.ProposePlan(ctx, "operator", "", "I1", []flow.SliceSpec{{Title: "one", Repo: "acme/app", Approvers: []string{"rev"}}, {Title: "two", Repo: "acme/app", Approvers: []string{"rev"}}}, ""))
	ok(eng.ApprovePlan(ctx, "pat", "", "I1", &tier))
	ok(eng.RecordCriterionEvidence(ctx, "pat", "", flow.CriterionEvidenceRequest{ItemID: "I1", Criterion: "Works offline", Evidence: "https://ci.example.com/run/1", Source: "ci"}))
	result, err := eng.Claim(ctx, "runner", "", "runner", "", "I1.1")
	if err != nil {
		t.Fatal(err)
	}
	c, _ := flow.ClaimFrom(result)
	ok(eng.Submit(ctx, "runner", "", c.RunID, "metronome/I1.1"))
	ok(eng.PROpened(ctx, "github", "", "I1.1", "acme/app", 10, "sha-1"))
	ok(eng.ChecksCompleted(ctx, "github", "", "I1.1", "sha-1", true))
	ok(eng.ReadyForReview(ctx, "github", "", "I1.1"))
	ok(eng.PRApproved(ctx, "github", "", "I1.1", "sha-1", "rev"))
	revision := int64(0)
	eng.View(func(s *flow.State) { revision = s.Items["I1"].CriteriaRevision })
	ok(eng.ReviseCriteria(ctx, "pat", "", flow.ReviseCriteriaRequest{Target: flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, Revision: &revision, Criteria: []string{"Works offline", "Documented"}, Reason: "add a criterion"}))
	ok(eng.DropSlice(ctx, "pat", "", "I1.2", "not needed"))

	handler := api.Handler(eng)
	req := httptest.NewRequest(http.MethodGet, "/v1/workstreams/default/ready", nil)
	req.Header.Set(api.HeaderActor, "pat")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET ready: %d %s", rec.Code, rec.Body.String())
	}
	var report flow.Readiness
	if err := json.Unmarshal(rec.Body.Bytes(), &report); err != nil {
		t.Fatal(err)
	}
	var found *flow.ReadinessCase
	for i := range report.Cases {
		if report.Cases[i].Kind == flow.ReadinessReleaseEvidenceMissing {
			found = &report.Cases[i]
		}
	}
	if found == nil || found.ItemID != "I1" || found.Status != flow.ReadinessProblem ||
		found.Recovery != "metronome criteria evidence I1 --number 2 --evidence LINK --source test|ci|builder|reviewer" {
		t.Fatalf("ready report = %+v", report)
	}

	svc := api.NewService()
	svc.Ready(eng, storage)
	board := readBoard(t, svc)
	want := *found
	want.Summary = ""
	if got := boardCase(t, board, "I1"); got == nil || !reflect.DeepEqual(*got, want) {
		t.Fatalf("I1 card readiness = %+v, want %+v", got, want)
	}
}
