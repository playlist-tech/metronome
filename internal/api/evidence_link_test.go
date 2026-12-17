package api_test

import (
	"fmt"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

var malformedEvidenceLinks = []string{
	"/deployments/1",
	"example.com/deployments/1",
	"ftp://example.com/deployments/1",
	"https://pat:secret@example.com/deployments/1",
}

type evidenceLinkFixture struct {
	t       *testing.T
	eng     *flow.Engine
	storage *store.Memory
	svc     *api.Service
	client  api.Client
	sent    int
}

func newEvidenceLinkFixture(t *testing.T) *evidenceLinkFixture {
	t.Helper()
	f := &evidenceLinkFixture{t: t, storage: store.NewMemory()}
	eng, err := flow.NewEngine(t.Context(), operatedConfig(), f.storage, nil)
	if err != nil {
		t.Fatal(err)
	}
	f.eng = eng
	f.svc = api.NewService()
	f.svc.Ready(eng, f.storage)
	server := httptest.NewServer(f.svc)
	t.Cleanup(server.Close)
	f.client = api.Client{BaseURL: server.URL, HTTP: server.Client()}
	return f
}

func (f *evidenceLinkFixture) post(actor, path string, body any) error {
	f.t.Helper()
	f.sent++
	f.client.Actor = actor
	return f.client.Post(f.t.Context(), path, fmt.Sprintf("evidence-%d", f.sent), body, nil)
}

func (f *evidenceLinkFixture) wantRefused(actor, path string, body any) {
	f.t.Helper()
	before := f.eng.LastSeq()
	if err := f.post(actor, path, body); flow.CodeOf(err) != flow.CodeInvalid || f.eng.LastSeq() != before {
		f.t.Fatalf("%s %+v: %v, seq %d -> %d", path, body, err, before, f.eng.LastSeq())
	}
}

func (f *evidenceLinkFixture) finished(id string) (api.FinishedEntry, flow.Item) {
	f.t.Helper()
	code, page, body := getFinished(f.t, f.svc, url.Values{"workstream": {"default"}}, nil)
	if code != 200 {
		f.t.Fatalf("finished: %d %s", code, body)
	}
	wantBasisParity(f.t, f.svc, page)
	for _, entry := range page.Finished {
		if entry.Item.ID == id {
			var board flow.Item
			f.eng.View(func(s *flow.State) { board = s.ItemView(id) })
			return entry, board
		}
	}
	f.t.Fatalf("%s is not finished: %s", id, body)
	return api.FinishedEntry{}, flow.Item{}
}

func (f *evidenceLinkFixture) wantSignedOff(id, by, link, basis string) {
	f.t.Helper()
	entry, board := f.finished(id)
	if entry.How != flow.FinishReleased || entry.Basis != basis || entry.Released == nil || entry.Released.SignedOffBy != by || entry.Released.SignoffLink != link {
		f.t.Fatalf("finished entry = %+v released %+v, want signed off by %q with link %q on basis %q", entry, entry.Released, by, link, basis)
	}
	for _, it := range []flow.Item{entry.Item, board} {
		if it.FinishSignedOffBy != by || it.FinishSignoffLink != link || it.FinishBasis != basis {
			f.t.Fatalf("item %s signed off by %q link %q basis %q", it.ID, it.FinishSignedOffBy, it.FinishSignoffLink, it.FinishBasis)
		}
	}
}

func (f *evidenceLinkFixture) reportedRelease() string {
	f.t.Helper()
	ok, ctx := boardRequireResult(f.t), f.t.Context()
	two := 2
	ok(f.eng.SyncBacklog(ctx, "pat", "", "default", []flow.BacklogItem{
		{Ref: "ACME-1", Title: "Released work", Owner: "pat", PredictedTier: &two, Slices: []flow.SliceSpec{{Title: "API", Repo: "acme/app"}}},
	}))
	ok(f.eng.StartPlan(ctx, "pat", "", "", "I1"))
	ok(f.eng.ApprovePlan(ctx, "pat", "", "I1", nil))
	claimed, err := f.eng.Claim(ctx, "runner", "", "runner", "", "I1.1")
	if err != nil {
		f.t.Fatal(err)
	}
	claim, _ := flow.ClaimFrom(claimed)
	ok(f.eng.Submit(ctx, "runner", "", claim.RunID, "branch-I1"))
	ok(f.eng.PROpened(ctx, "github", "", "I1.1", "acme/app", 1, "head"))
	ok(f.eng.ChecksCompleted(ctx, "github", "", "I1.1", "head", true))
	ok(f.eng.ReadyForReview(ctx, "github", "", "I1.1"))
	ok(f.eng.PRApproved(ctx, "github", "", "I1.1", "head", "rev"))
	ok(f.eng.PRMerged(ctx, "github", "", "I1.1", "rev"))
	released, err := f.eng.ClaimRelease(ctx, "releaser", "", flow.ReleaseClaimRequest{Runner: "deploy", Item: "I1"})
	if err != nil {
		f.t.Fatal(err)
	}
	run, _ := flow.ReleaseClaimFrom(released)
	ok(f.eng.ReportRelease(ctx, "releaser", "", run.RunID, flow.ReleaseReport{Outcome: "released", Summary: "Deployment verified", Evidence: "https://example.com/deployments/1"}))
	var flag string
	f.eng.View(func(s *flow.State) { flag = s.Items["I1"].ReleaseSignoff })
	if flag == "" {
		f.t.Fatal("no sign-off ask")
	}
	return flag
}

func TestDeployDoneEvidenceLink(t *testing.T) {
	t.Run("present", func(t *testing.T) {
		f := newEvidenceLinkFixture(t)
		manualDeploy(t, f.eng, "default", "EX-1")
		if err := f.post("pat", "/v1/items/I1/deploy-done", api.DeployDoneRequest{Link: "https://example.com/deploys/7", Note: "ran it"}); err != nil {
			t.Fatal(err)
		}
		entry, _ := f.finished("I1")
		if entry.How != flow.FinishDeployed || entry.Basis != flow.BasisConfirmedByPerson || entry.Item.DeployStatus == nil || entry.Item.DeployStatus.Link != "https://example.com/deploys/7" {
			t.Fatalf("entry = %+v", entry)
		}
	})
	t.Run("omitted", func(t *testing.T) {
		f := newEvidenceLinkFixture(t)
		manualDeploy(t, f.eng, "default", "EX-1")
		if err := f.post("pat", "/v1/items/I1/deploy-done", api.DeployDoneRequest{}); err != nil {
			t.Fatal(err)
		}
		entry, _ := f.finished("I1")
		if entry.How != flow.FinishDeployed || entry.Basis != flow.BasisConfirmedByPerson || entry.Item.DeployStatus == nil || entry.Item.DeployStatus.Link != "" || entry.Released != nil {
			t.Fatalf("entry = %+v", entry)
		}
	})
	t.Run("malformed", func(t *testing.T) {
		f := newEvidenceLinkFixture(t)
		manualDeploy(t, f.eng, "default", "EX-1")
		for _, link := range malformedEvidenceLinks {
			f.wantRefused("pat", "/v1/items/I1/deploy-done", api.DeployDoneRequest{Link: link})
		}
	})
}

func TestFlagSignoffEvidenceLink(t *testing.T) {
	t.Run("present", func(t *testing.T) {
		f := newEvidenceLinkFixture(t)
		flag := f.reportedRelease()
		if err := f.post("pat", "/v1/flags/"+flag+"/resolve", api.AnswerRequest{Answer: flow.SignoffAnswer, Link: "https://example.com/checks/7"}); err != nil {
			t.Fatal(err)
		}
		f.wantSignedOff("I1", "pat", "https://example.com/checks/7", flow.BasisVerifiedByRunner)
	})
	t.Run("omitted", func(t *testing.T) {
		f := newEvidenceLinkFixture(t)
		flag := f.reportedRelease()
		if err := f.post("pat", "/v1/flags/"+flag+"/resolve", api.AnswerRequest{Answer: flow.SignoffAnswer}); err != nil {
			t.Fatal(err)
		}
		f.wantSignedOff("I1", "pat", "", flow.BasisVerifiedByRunner)
	})
	t.Run("malformed", func(t *testing.T) {
		f := newEvidenceLinkFixture(t)
		flag := f.reportedRelease()
		for _, link := range malformedEvidenceLinks {
			f.wantRefused("pat", "/v1/flags/"+flag+"/resolve", api.AnswerRequest{Answer: flow.SignoffAnswer, Link: link})
		}
		f.wantRefused("pat", "/v1/flags/"+flag+"/resolve", api.AnswerRequest{Answer: "checked", Choice: flow.ReleaseChoiceReleaseDone, Link: "https://example.com/checks/7"})
	})
}

func TestPlannedReleaseSignoffEvidenceLink(t *testing.T) {
	t.Run("present", func(t *testing.T) {
		f := newEvidenceLinkFixture(t)
		rolledOutRelease(t, f.eng, "default", "EX-1")
		if err := f.post("grace", "/v1/releases/REL1/signoff", api.ReleaseSignOffRequest{Note: "looks good", Link: "https://example.com/dashboards/checkout"}); err != nil {
			t.Fatal(err)
		}
		f.eng.View(func(s *flow.State) {
			if r := s.PlannedReleases["REL1"]; r.Status != flow.PlannedReleaseDone || r.SignoffLink != "https://example.com/dashboards/checkout" || r.SignoffNote != "looks good" {
				t.Fatalf("release = %+v", r)
			}
		})
		f.wantSignedOff("I1", "grace", "https://example.com/dashboards/checkout", flow.BasisConfirmedByPerson)
	})
	t.Run("omitted", func(t *testing.T) {
		f := newEvidenceLinkFixture(t)
		rolledOutRelease(t, f.eng, "default", "EX-1")
		if err := f.post("grace", "/v1/releases/REL1/signoff", api.ReleaseSignOffRequest{}); err != nil {
			t.Fatal(err)
		}
		f.wantSignedOff("I1", "grace", "", flow.BasisConfirmedByPerson)
	})
	t.Run("malformed", func(t *testing.T) {
		f := newEvidenceLinkFixture(t)
		rolledOutRelease(t, f.eng, "default", "EX-1")
		for _, link := range malformedEvidenceLinks {
			f.wantRefused("grace", "/v1/releases/REL1/signoff", api.ReleaseSignOffRequest{Link: link})
		}
	})
}
