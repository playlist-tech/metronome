package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

type finishedFixture struct {
	t       *testing.T
	eng     *flow.Engine
	storage *store.Memory
	now     time.Time
	ok      func(flow.Result, error)
}

func newFinishedFixture(t *testing.T) *finishedFixture {
	t.Helper()
	f := &finishedFixture{t: t, storage: store.NewMemory(), now: time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)}
	eng, err := flow.NewEngine(t.Context(), operatedConfig(), f.storage, func() time.Time { return f.now })
	if err != nil {
		t.Fatal(err)
	}
	f.eng, f.ok = eng, boardRequireResult(t)
	return f
}

func (f *finishedFixture) tick() { f.now = f.now.Add(time.Minute) }

func (f *finishedFixture) approved(id string, number int) string {
	f.t.Helper()
	ctx := f.t.Context()
	f.ok(f.eng.StartPlan(ctx, "pat", "", "", id))
	f.ok(f.eng.ApprovePlan(ctx, "pat", "", id, nil))
	claim, found := flow.ClaimFrom(f.must(f.eng.Claim(ctx, "runner", "", "runner", "", id+".1")))
	if !found {
		f.t.Fatal("missing slice claim")
	}
	f.ok(f.eng.Submit(ctx, "runner", "", claim.RunID, "branch-"+id))
	f.ok(f.eng.PROpened(ctx, "github", "", claim.SliceID, "acme/app", number, "head"))
	f.ok(f.eng.ChecksCompleted(ctx, "github", "", claim.SliceID, "head", true))
	f.ok(f.eng.ReadyForReview(ctx, "github", "", claim.SliceID))
	f.ok(f.eng.PRApproved(ctx, "github", "", claim.SliceID, "head", "rev"))
	return claim.SliceID
}

func (f *finishedFixture) must(result flow.Result, err error) flow.Result {
	f.t.Helper()
	if err != nil {
		f.t.Fatal(err)
	}
	return result
}

func (f *finishedFixture) releaseRun(id string) string {
	f.t.Helper()
	claim, found := flow.ReleaseClaimFrom(f.must(f.eng.ClaimRelease(f.t.Context(), "releaser", "", flow.ReleaseClaimRequest{Runner: "deploy", Item: id})))
	if !found {
		f.t.Fatal("missing release claim")
	}
	return claim.RunID
}

func (f *finishedFixture) signoff(id string) string {
	var flag string
	f.eng.View(func(state *flow.State) { flag = state.Items[id].ReleaseSignoff })
	if flag == "" {
		f.t.Fatalf("item %s has no sign-off ask", id)
	}
	return flag
}

func (f *finishedFixture) failure(id string) string {
	var flag string
	f.eng.View(func(state *flow.State) { flag = state.Items[id].ReleaseFailure })
	if flag == "" {
		f.t.Fatalf("item %s has no release failure ask", id)
	}
	return flag
}

func getFinished(t *testing.T, handler http.Handler, query url.Values, header http.Header) (int, api.FinishedPage, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/v1/board/finished?"+query.Encode(), nil)
	for key, values := range header {
		req.Header[key] = values
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	var page api.FinishedPage
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
	}
	return rec.Code, page, rec.Body.String()
}

func finishedService(f *finishedFixture, options ...api.AuthOptions) *api.Service {
	svc := api.NewService(options...)
	svc.Ready(f.eng, f.storage)
	return svc
}

func TestFinishedEachWayOfFinishing(t *testing.T) {
	f := newFinishedFixture(t)
	ctx := t.Context()
	one, two := 1, 2
	f.ok(f.eng.SyncBacklog(ctx, "pat", "", "default", []flow.BacklogItem{
		{Ref: "ACME-1", Title: "Deployed work", Owner: "pat", PredictedTier: &one, Slices: []flow.SliceSpec{{Title: "API", Repo: "acme/app"}}},
		{Ref: "ACME-2", Title: "Released work", Owner: "pat", PredictedTier: &two, Slices: []flow.SliceSpec{{Title: "API", Repo: "acme/app"}}},
		{Ref: "ACME-3", Title: "Dropped slice work", Owner: "pat", PredictedTier: &one, Slices: []flow.SliceSpec{{Title: "API", Repo: "acme/app"}}},
		{Ref: "ACME-4", Title: "Dropped plan work", Owner: "pat"},
		{Ref: "ACME-5", Title: "Failed release work", Owner: "pat", PredictedTier: &two, Slices: []flow.SliceSpec{{Title: "API", Repo: "acme/app"}}},
		{Ref: "ACME-6", Title: "Released by hand", Owner: "pat", PredictedTier: &two, Slices: []flow.SliceSpec{{Title: "API", Repo: "acme/app"}}},
		{Ref: "ACME-7", Title: "Still open", Owner: "pat"},
	}))

	f.ok(f.eng.PRMerged(ctx, "github", "", f.approved("I1", 1), "rev"))
	deployedAt := f.now
	f.tick()

	f.ok(f.eng.PRMerged(ctx, "github", "", f.approved("I2", 2), "rev"))
	run := f.releaseRun("I2")
	f.ok(f.eng.ReportRelease(ctx, "releaser", "", run, flow.ReleaseReport{Outcome: "released", Summary: "Deployment verified", Evidence: "https://example.com/deployments/2"}))
	f.tick()
	f.ok(f.eng.ResolveFlag(ctx, "pat", "", f.signoff("I2"), flow.SignoffAnswer))
	releasedAt := f.now
	f.tick()

	f.approved("I3", 3)
	f.ok(f.eng.DropSlice(ctx, "pat", "", "I3.1", "covered by ACME-1"))
	f.tick()

	f.ok(f.eng.StartPlan(ctx, "pat", "", "", "I4"))
	f.ok(f.eng.DropPlan(ctx, "operator", "", "I4"))
	f.tick()

	f.ok(f.eng.PRMerged(ctx, "github", "", f.approved("I5", 5), "rev"))
	f.ok(f.eng.ReportRelease(ctx, "releaser", "", f.releaseRun("I5"), flow.ReleaseReport{Outcome: "failed", Reason: "Health check failed"}))
	f.ok(f.eng.ResolveReleaseFailure(ctx, "pat", "", f.failure("I5"), flow.ReleaseChoiceDrop, "  not worth another attempt "))
	f.tick()

	f.ok(f.eng.PRMerged(ctx, "github", "", f.approved("I6", 6), "rev"))
	f.ok(f.eng.ReleaseDone(ctx, "operator", "", "I6"))

	svc := finishedService(f)
	code, page, body := getFinished(t, svc, url.Values{"workstream": {"default"}}, nil)
	if code != http.StatusOK {
		t.Fatalf("%d %s", code, body)
	}
	if page.Total != 6 || page.Matching != 6 || page.Next != "" || len(page.Finished) != 6 {
		t.Fatalf("page: %s", body)
	}
	var order []string
	for _, entry := range page.Finished {
		order = append(order, entry.Item.ID)
	}
	if fmt.Sprint(order) != "[I6 I5 I4 I3 I2 I1]" {
		t.Fatalf("not newest first: %v", order)
	}
	byID := map[string]api.FinishedEntry{}
	for _, entry := range page.Finished {
		byID[entry.Item.ID] = entry
	}
	if e := byID["I1"]; e.How != "merged" || e.Basis != flow.BasisMergedOnly || !e.At.Equal(deployedAt) || e.Item.Ref != "ACME-1" || e.Item.Status != flow.ItemDone || e.Released != nil || e.Dropped != nil {
		t.Fatalf("deployed entry: %+v", e)
	}
	if e := byID["I2"]; e.How != "released" || e.Basis != flow.BasisVerifiedByRunner || !e.At.Equal(releasedAt) || e.Released == nil || e.Released.Run != run || e.Released.SignedOffBy != "pat" || e.Dropped != nil {
		t.Fatalf("released entry: %+v", e)
	}
	if e := byID["I6"]; e.How != "released" || e.Basis != flow.BasisConfirmedByPerson || e.Released == nil || e.Released.Run != "" || e.Released.SignedOffBy != "operator" {
		t.Fatalf("released by hand entry: %+v", e)
	}
	if e := byID["I3"]; e.How != "dropped" || e.Basis != "" || e.Item.Status != flow.ItemDropped || e.Dropped == nil || e.Dropped.By != "pat" || e.Dropped.Reason != "covered by ACME-1" || e.Released != nil {
		t.Fatalf("dropped slice entry: %+v", e)
	}
	if e := byID["I4"]; e.How != "dropped" || e.Dropped == nil || e.Dropped.By != "operator" || e.Dropped.Reason != "" {
		t.Fatalf("dropped plan entry: %+v", e)
	}
	if e := byID["I5"]; e.How != "dropped" || e.Dropped == nil || e.Dropped.By != "pat" || e.Dropped.Reason != "not worth another attempt" {
		t.Fatalf("dropped release entry: %+v", e)
	}

	for how, want := range map[string]string{"merged": "[I1]", "deployed": "[]", "released": "[I6 I2]", "dropped": "[I5 I4 I3]", "all": "[I6 I5 I4 I3 I2 I1]"} {
		_, filtered, _ := getFinished(t, svc, url.Values{"workstream": {"default"}, "how": {how}}, nil)
		var ids []string
		for _, entry := range filtered.Finished {
			ids = append(ids, entry.Item.ID)
		}
		if fmt.Sprint(ids) != want || filtered.Total != 6 || filtered.Matching != len(ids) {
			t.Fatalf("how=%s: %v total %d matching %d", how, ids, filtered.Total, filtered.Matching)
		}
	}
	for basis, want := range map[string]string{flow.BasisMergedOnly: "[I1]", flow.BasisConfirmedByPerson: "[I6]", flow.BasisVerifiedByRunner: "[I2]", "all": "[I6 I5 I4 I3 I2 I1]"} {
		_, filtered, _ := getFinished(t, svc, url.Values{"workstream": {"default"}, "basis": {basis}}, nil)
		var ids []string
		for _, entry := range filtered.Finished {
			ids = append(ids, entry.Item.ID)
		}
		if fmt.Sprint(ids) != want || filtered.Total != 6 || filtered.Matching != len(ids) {
			t.Fatalf("basis=%s: %v total %d matching %d", basis, ids, filtered.Total, filtered.Matching)
		}
	}
	wantBasisParity(t, svc, page)
	if _, searched, _ := getFinished(t, svc, url.Values{"workstream": {"default"}, "q": {"COVERED by"}}, nil); searched.Matching != 1 || searched.Finished[0].Item.ID != "I3" {
		t.Fatalf("search by drop reason: %+v", searched)
	}

	replayed, err := flow.NewEngine(ctx, operatedConfig(), f.storage, func() time.Time { return f.now })
	if err != nil {
		t.Fatal(err)
	}
	replay := api.NewService()
	replay.Ready(replayed, f.storage)
	_, again, _ := getFinished(t, replay, url.Values{"workstream": {"default"}}, nil)
	first, _ := json.Marshal(page)
	second, _ := json.Marshal(again)
	if string(first) != string(second) {
		t.Fatalf("replay changed the read:\n%s\n%s", first, second)
	}
}

func wantBasisParity(t *testing.T, handler http.Handler, page api.FinishedPage) {
	t.Helper()
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/board?workstream=default", nil))
	var board api.Board
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &board) != nil {
		t.Fatalf("board: %d %s", rec.Code, rec.Body)
	}
	items := map[string]flow.Item{}
	for _, it := range board.Items {
		items[it.ID] = it
	}
	for _, entry := range page.Finished {
		if it, found := items[entry.Item.ID]; !found || it.FinishBasis != entry.Basis || entry.Item.FinishBasis != entry.Basis {
			t.Fatalf("%s basis: finished %q, finished item %q, board %q", entry.Item.ID, entry.Basis, entry.Item.FinishBasis, it.FinishBasis)
		}
	}
}

func TestFinishedBasisFromDeploys(t *testing.T) {
	f := newFinishedFixture(t)
	ctx := t.Context()
	one := 1
	var backlog []flow.BacklogItem
	for n := 1; n <= 5; n++ {
		backlog = append(backlog, flow.BacklogItem{Ref: fmt.Sprintf("ACME-%d", n), Title: "Deployed work", Owner: "pat", PredictedTier: &one, Slices: []flow.SliceSpec{{Title: "API", Repo: "acme/app"}}})
	}
	f.ok(f.eng.SyncBacklog(ctx, "pat", "", "default", backlog))
	f.ok(f.eng.PRMerged(ctx, "github", "", f.approved("I1", 1), "rev"))
	f.tick()
	f.ok(f.eng.SetReleaseSettings(ctx, "operator", "", flow.DefaultWorkstream, flow.PartialReleaseSettings{Deploy: new(true)}))
	for n := 2; n <= 5; n++ {
		f.ok(f.eng.PRMerged(ctx, "github", "", f.approved(fmt.Sprintf("I%d", n), n), "rev"))
	}
	f.ok(f.eng.RecordDeploy(ctx, "pat", "", "I2", "https://example.com/deploys/2", ""))
	f.tick()
	f.ok(f.eng.RecordDeploy(ctx, "pat", "", "I3", "", "ran the script"))
	f.tick()
	claim := f.must(f.eng.ClaimDeploy(ctx, "pat", "", flow.DeployClaimRequest{Runner: "watcher"}))
	run, items, found := flow.DeployClaimFrom(claim)
	if !found || len(items) != 2 {
		t.Fatalf("deploy claim: %+v %v", run, items)
	}
	grant, err := f.eng.RunGrant(claim.RunToken)
	if err != nil {
		t.Fatal(err)
	}
	result := flow.DeployResult{Verdict: flow.VerdictDone, Summary: "Build 41 is healthy", Build: "41", Link: "https://example.com/pipelines/41", Evidence: []string{"https://example.com/pipelines/41/health"}}
	f.ok(f.eng.ReportDeploy(flow.WithRunGrant(ctx, grant), "pat", "", run.RunID, result, false))

	svc := finishedService(f)
	_, page, body := getFinished(t, svc, url.Values{"workstream": {"default"}}, nil)
	got := map[string]string{}
	for _, entry := range page.Finished {
		got[entry.Item.ID] = entry.How + "/" + entry.Basis
	}
	want := map[string]string{"I1": "merged/merged-only", "I2": "deployed/confirmed-by-person", "I3": "deployed/confirmed-by-person", "I4": "deployed/verified-by-runner", "I5": "deployed/verified-by-runner"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("finishes %v, want %v: %s", got, want, body)
	}
	wantBasisParity(t, svc, page)

	for _, test := range []struct {
		query url.Values
		want  string
	}{
		{url.Values{"how": {"deployed"}, "basis": {flow.BasisConfirmedByPerson}}, "[I3 I2]"},
		{url.Values{"how": {"deployed"}}, "[I4 I5 I3 I2]"},
		{url.Values{"basis": {flow.BasisVerifiedByRunner}}, "[I4 I5]"},
		{url.Values{"how": {"merged"}, "basis": {flow.BasisVerifiedByRunner}}, "[]"},
	} {
		test.query.Set("workstream", "default")
		test.query.Set("limit", "1")
		var ids []string
		matching := -1
		for {
			_, page, body := getFinished(t, svc, test.query, nil)
			if matching >= 0 && page.Matching != matching {
				t.Fatalf("%v: matching changed across pages: %s", test.query, body)
			}
			matching = page.Matching
			for _, entry := range page.Finished {
				ids = append(ids, entry.Item.ID)
			}
			if page.Next == "" {
				break
			}
			test.query.Set("cursor", page.Next)
		}
		if fmt.Sprint(ids) != test.want || matching != len(ids) {
			t.Errorf("%v: %v matching %d, want %s", test.query, ids, matching, test.want)
		}
	}

	replayed, err := flow.NewEngine(ctx, operatedConfig(), f.storage, func() time.Time { return f.now })
	if err != nil {
		t.Fatal(err)
	}
	replay := api.NewService()
	replay.Ready(replayed, f.storage)
	_, again, _ := getFinished(t, replay, url.Values{"workstream": {"default"}}, nil)
	first, _ := json.Marshal(page)
	second, _ := json.Marshal(again)
	if string(first) != string(second) {
		t.Fatalf("replay changed the read:\n%s\n%s", first, second)
	}
}

func TestFinishedRunReportWithoutSignoff(t *testing.T) {
	f := newFinishedFixture(t)
	ctx := t.Context()
	one := 1
	f.ok(f.eng.SyncBacklog(ctx, "pat", "", "default", []flow.BacklogItem{
		{Ref: "ACME-1", Title: "Released by its run", Owner: "pat", PredictedTier: &one, Slices: []flow.SliceSpec{{Title: "API", Repo: "acme/app"}}},
	}))
	f.ok(f.eng.SetReleaseSettings(ctx, "operator", "", flow.DefaultWorkstream, flow.PartialReleaseSettings{ClaimTiers: new("all")}))
	f.ok(f.eng.PRMerged(ctx, "github", "", f.approved("I1", 1), "rev"))
	run := f.releaseRun("I1")
	f.ok(f.eng.ReportRelease(ctx, "releaser", "", run, flow.ReleaseReport{Outcome: "released", Summary: "Deployment verified", Evidence: "https://example.com/deployments/1"}))

	svc := finishedService(f)
	code, page, body := getFinished(t, svc, url.Values{"workstream": {"default"}}, nil)
	if code != http.StatusOK || len(page.Finished) != 1 {
		t.Fatalf("%d %s", code, body)
	}
	if e := page.Finished[0]; e.How != "released" || e.Basis != flow.BasisVerifiedByRunner || e.Released == nil || e.Released.Run != run || e.Released.SignedOffBy != "" || e.By != "releaser" {
		t.Fatalf("run-finished entry claims a sign-off: %s", body)
	}
}

func TestFinishedPaging(t *testing.T) {
	f := newFinishedFixture(t)
	ctx := t.Context()
	var backlog []flow.BacklogItem
	for n := 1; n <= 45; n++ {
		title := "Plain work"
		if n%10 == 0 {
			title = "Needle work"
		}
		backlog = append(backlog, flow.BacklogItem{Ref: fmt.Sprintf("ACME-%d", n), Title: title, Owner: "pat"})
	}
	ready := 50
	f.ok(f.eng.SetWorkstreamLimits(ctx, "operator", "", "default", flow.PartialLimits{Ready: &ready}))
	f.ok(f.eng.SyncBacklog(ctx, "pat", "", "default", backlog))
	for n := 1; n <= 45; n++ {
		id := fmt.Sprintf("I%d", n)
		f.ok(f.eng.StartPlan(ctx, "pat", "", "", id))
		f.ok(f.eng.DropPlan(ctx, "pat", "", id))
		f.tick()
	}
	svc := finishedService(f)

	var seen []string
	cursor := ""
	var sizes []int
	for {
		query := url.Values{"workstream": {"default"}}
		if cursor != "" {
			query.Set("cursor", cursor)
		}
		code, page, body := getFinished(t, svc, query, nil)
		if code != http.StatusOK || page.Total != 45 || page.Matching != 45 {
			t.Fatalf("%d %s", code, body)
		}
		sizes = append(sizes, len(page.Finished))
		for _, entry := range page.Finished {
			seen = append(seen, entry.Item.ID)
		}
		if page.Next == "" {
			break
		}
		cursor = page.Next
	}
	if fmt.Sprint(sizes) != "[20 20 5]" || len(seen) != 45 || seen[0] != "I45" || seen[44] != "I1" {
		t.Fatalf("pages %v, seen %v", sizes, seen)
	}
	unique := map[string]bool{}
	for _, id := range seen {
		unique[id] = true
	}
	if len(unique) != 45 {
		t.Fatal("pages repeat entries")
	}

	_, small, _ := getFinished(t, svc, url.Values{"workstream": {"default"}, "limit": {"7"}}, nil)
	if len(small.Finished) != 7 || small.Next == "" {
		t.Fatalf("limit: %+v", small)
	}
	_, searched, _ := getFinished(t, svc, url.Values{"workstream": {"default"}, "q": {"needle"}, "limit": {"2"}}, nil)
	_, rest, _ := getFinished(t, svc, url.Values{"workstream": {"default"}, "q": {"needle"}, "limit": {"2"}, "cursor": {searched.Next}}, nil)
	var needles []string
	for _, entry := range append(searched.Finished, rest.Finished...) {
		needles = append(needles, entry.Item.ID)
	}
	if fmt.Sprint(needles) != "[I40 I30 I20 I10]" || searched.Matching != 4 || rest.Matching != 4 || rest.Next != "" {
		t.Fatalf("search across pages: %v", needles)
	}

	for _, query := range []url.Values{{"limit": {"0"}}, {"limit": {"101"}}, {"limit": {"x"}}, {"cursor": {"not-a-cursor"}}, {"how": {"shipped"}}, {"how": {"merged-only"}}, {"basis": {"merged"}}, {"basis": {"deployed"}}} {
		if code, _, body := getFinished(t, svc, query, nil); code != http.StatusBadRequest {
			t.Errorf("%v: %d %s", query, code, body)
		}
	}

	f.now = f.now.Add(30*24*time.Hour - 10*time.Minute)
	if _, recent, _ := getFinished(t, svc, url.Values{"workstream": {"default"}}, nil); recent.Total != 10 || recent.Finished[9].Item.ID != "I36" {
		t.Fatalf("thirty-day window: total %d", recent.Total)
	}
}

func TestFinishedAccess(t *testing.T) {
	f := newFinishedFixture(t)
	ctx := t.Context()
	f.ok(f.eng.CreateWorkstream(ctx, "operator", "", "other", flow.PartialLimits{}))
	f.ok(f.eng.CreateWorkstream(ctx, "operator", "", "old", flow.PartialLimits{}))
	f.ok(f.eng.SyncBacklog(ctx, "pat", "", "default", []flow.BacklogItem{{Ref: "ACME-1", Title: "Mine", Owner: "pat", Labels: []string{"billing"}}, {Ref: "ACME-2", Title: "Unlabelled", Owner: "pat"}}))
	f.ok(f.eng.SyncBacklog(ctx, "pat", "", "other", []flow.BacklogItem{{Ref: "ACME-3", Title: "Theirs", Owner: "pat"}}))
	f.ok(f.eng.SyncBacklog(ctx, "pat", "", "old", []flow.BacklogItem{{Ref: "ACME-4", Title: "Archived", Owner: "pat"}}))
	for _, id := range []string{"I1", "I2", "I3"} {
		f.ok(f.eng.StartPlan(ctx, "pat", "", "", id))
		f.ok(f.eng.DropPlan(ctx, "pat", "", id))
		f.tick()
	}
	f.ok(f.eng.ArchiveWorkstream(ctx, "operator", "", "old"))

	ids := func(page api.FinishedPage) string {
		var out []string
		for _, entry := range page.Finished {
			out = append(out, entry.Item.ID)
		}
		return fmt.Sprint(out)
	}
	open := finishedService(f)
	for _, test := range []struct {
		query url.Values
		want  string
	}{
		{url.Values{"workstream": {"default"}}, "[I2 I1]"},
		{url.Values{"workstream": {"other"}}, "[I3]"},
		{url.Values{"workstream": {"default"}, "label": {"billing"}}, "[I1]"},
		{url.Values{}, "[I3 I2 I1]"},
		{url.Values{"workstream": {"old"}}, "[]"},
		{url.Values{"workstream": {"old"}, "archived": {"true"}}, "[I4]"},
	} {
		code, page, body := getFinished(t, open, test.query, nil)
		if code != http.StatusOK || ids(page) != test.want {
			t.Errorf("%v: %d %s, want %s", test.query, code, body, test.want)
		}
	}
	if code, _, _ := getFinished(t, open, url.Values{"workstream": {"missing"}}, nil); code != http.StatusNotFound {
		t.Fatalf("unknown workstream: %d", code)
	}

	for _, anonymous := range []bool{false, true} {
		svc := finishedService(f, api.AuthOptions{Authenticator: ruleAuthenticator{"reader": "lee"}, AnonymousReads: anonymous})
		want := http.StatusUnauthorized
		if anonymous {
			want = http.StatusOK
		}
		query := url.Values{"workstream": {"default"}}
		if code, _, body := getFinished(t, svc, query, nil); code != want {
			t.Errorf("anonymous=%t without credentials: %d %s", anonymous, code, body)
		}
		if code, _, body := getFinished(t, svc, query, http.Header{"Authorization": {"Bearer invalid"}}); code != http.StatusUnauthorized {
			t.Errorf("anonymous=%t invalid bearer: %d %s", anonymous, code, body)
		}
		code, page, body := getFinished(t, svc, query, http.Header{"Authorization": {"Bearer reader"}})
		if code != http.StatusOK || ids(page) != "[I2 I1]" {
			t.Errorf("anonymous=%t signed-in reader: %d %s", anonymous, code, body)
		}
		for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {
			req := httptest.NewRequest(method, "/v1/board/finished?workstream=default", nil)
			req.Header.Set("Authorization", "Bearer reader")
			rec := httptest.NewRecorder()
			svc.ServeHTTP(rec, req)
			if rec.Code != http.StatusMethodNotAllowed {
				t.Errorf("anonymous=%t %s: %d", anonymous, method, rec.Code)
			}
		}
	}
}

func TestFinishedRefusesRunTokens(t *testing.T) {
	f := newFinishedFixture(t)
	ctx := t.Context()
	f.ok(f.eng.SyncBacklog(ctx, "pat", "", "default", []flow.BacklogItem{{Ref: "ACME-1", Title: "Work", Owner: "pat", Slices: []flow.SliceSpec{{Title: "API", Repo: "acme/app"}}}}))
	f.ok(f.eng.StartPlan(ctx, "pat", "", "", "I1"))
	f.ok(f.eng.ApprovePlan(ctx, "pat", "", "I1", nil))
	claim := f.must(f.eng.Claim(ctx, "runner", "", "runner", "", "I1.1"))
	if claim.RunToken == "" {
		t.Fatal("missing run token")
	}
	for _, path := range []string{"/v1/board", "/v1/board/finished"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("Authorization", "Bearer "+claim.RunToken)
		rec := httptest.NewRecorder()
		finishedService(f).ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("%s with a run token: %d %s", path, rec.Code, rec.Body)
		}
	}
}

func TestFinishedWatcherItemCarriesAFindingsSummary(t *testing.T) {
	cfg := operatedConfig()
	cfg.Loops = managementTestPolicy{}
	storage := store.NewMemory()
	eng, err := flow.NewEngine(t.Context(), cfg, storage, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	watch := flow.WatchSpec{Component: "checkout", DedupeKey: "fingerprint", Window: "1h", Owner: "pat"}
	if _, err := eng.AddSource(ctx, "operator", "", "default", flow.SourceSpec{Name: "checkout-watch", Command: "watch", Watch: &watch}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.RecordFindings(ctx, "operator", "", "default", "checkout-watch", []flow.Finding{
		{Summary: "timeouts rose", Details: "stack frame", Attributes: map[string]string{"fingerprint": "E1", "region": "eu"}, Evidence: []string{"https://example.com/graphs/1"}},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.StartPlan(ctx, "pat", "", "", "I1"); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.DropPlan(ctx, "pat", "", "I1"); err != nil {
		t.Fatal(err)
	}
	svc := api.NewService()
	svc.Ready(eng, storage)
	code, page, body := getFinished(t, svc, url.Values{"workstream": {"default"}}, nil)
	if code != http.StatusOK || len(page.Finished) != 1 || page.Finished[0].Item.Watch == nil {
		t.Fatalf("%d %s", code, body)
	}
	w := page.Finished[0].Item.Watch
	if w.Count != 1 || len(w.Findings) != 1 || w.Findings[0].Summary != "timeouts rose" {
		t.Fatalf("finished watch summary = %+v", w)
	}
	if f := w.Findings[0]; f.Details != "" || len(f.Evidence) != 0 || len(f.Attributes) != 0 {
		t.Fatalf("finished entry carried finding evidence: %+v", f)
	}
	if strings.Contains(body, "example.com/graphs") || strings.Contains(body, `"region"`) {
		t.Fatalf("finished body carried finding evidence: %s", body)
	}
}
