package api_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

type medianLog struct {
	t       *testing.T
	now     time.Time
	storage flow.Store
	eng     *flow.Engine
	client  api.Client
	merged  []time.Time
	runs    int
}

func newMedianLog(t *testing.T) *medianLog {
	t.Helper()
	l := &medianLog{t: t, now: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC), storage: store.NewMemory()}
	l.serve()
	return l
}

func (l *medianLog) serve() {
	l.t.Helper()
	cfg := operatedConfig()
	cfg.Lease = 24 * time.Hour
	eng, err := flow.NewEngine(l.t.Context(), cfg, l.storage, func() time.Time { return l.now })
	if err != nil {
		l.t.Fatal(err)
	}
	server := httptest.NewServer(api.Handler(eng))
	l.t.Cleanup(server.Close)
	l.eng = eng
	l.client = api.Client{BaseURL: server.URL, HTTP: server.Client(), Actor: "github"}
}

func (l *medianLog) post(path string, body any) {
	l.t.Helper()
	var result flow.Result
	if err := l.client.Post(l.t.Context(), path, "", body, &result); err != nil {
		l.t.Fatal(path, err)
	}
}

func (l *medianLog) as(actor string, path string, body any) {
	l.t.Helper()
	previous := l.client.Actor
	l.client.Actor = actor
	defer func() { l.client.Actor = previous }()
	l.post(path, body)
}

func (l *medianLog) get(query string) (int, string) {
	l.t.Helper()
	res, err := l.client.HTTP.Get(l.client.BaseURL + "/v1/board/cycle-times" + query)
	if err != nil {
		l.t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		l.t.Fatal(err)
	}
	return res.StatusCode, string(body)
}

func (l *medianLog) report(query string) api.CycleTimesReport {
	l.t.Helper()
	var report api.CycleTimesReport
	if err := l.client.Get(l.t.Context(), "/v1/board/cycle-times"+query, &report); err != nil {
		l.t.Fatal(err)
	}
	return report
}

type mergedPR struct {
	ci, review, merge time.Duration
	unreadable        bool
}

func (l *medianLog) open(id string, number int) api.GitHubRequest {
	l.t.Helper()
	l.post("/v1/claims", api.ClaimRequest{RunnerID: "runner", SliceID: id})
	l.runs++
	l.post("/v1/runs/R"+strconv.Itoa(l.runs)+"/submit", api.SubmitRequest{Branch: "branch-" + id})
	pr := api.GitHubRequest{SliceID: id, Repo: "acme/app", Number: number, HeadSHA: "head-" + id}
	l.post("/v1/github/pr-opened", pr)
	return pr
}

func (l *medianLog) mergePR(id string, number int, spec mergedPR) {
	l.t.Helper()
	pr := l.open(id, number)
	if spec.unreadable {
		pr.Detail = "base result unreadable"
		l.post("/v1/github/checks-incomplete", pr)
		pr.Detail, pr.Reason = "", "complete report read"
		l.post("/v1/github/checks-complete", pr)
		pr.Reason = ""
	}
	l.now = l.now.Add(spec.ci)
	pr.Success, pr.Ready = true, true
	l.post("/v1/github/checks", pr)
	l.post("/v1/github/ready-for-review", pr)
	l.now = l.now.Add(spec.review)
	pr.By = "merger"
	l.post("/v1/github/approved", pr)
	l.now = l.now.Add(spec.merge)
	l.post("/v1/github/merged", pr)
	l.merged = append(l.merged, l.now)
	l.now = l.now.Add(time.Hour)
}

func seedMedianLog(t *testing.T) *medianLog {
	t.Helper()
	l := newMedianLog(t)
	l.as("operator", "/v1/workstreams", api.WorkstreamCreateRequest{Name: "acme"})
	l.post("/v1/backlog/sync", api.BacklogRequest{Items: []flow.BacklogItem{{Ref: "ACME-1", Title: "Export", Owner: "pat"}}})
	l.post("/v1/plan/start", api.PlanStartRequest{ItemID: "I1"})
	l.as("planner", "/v1/items/I1/plan/propose", api.ProposeRequest{Approver: "merger", Slices: []flow.SliceSpec{
		{Title: "One", Repo: "acme/app"}, {Title: "Two", Repo: "acme/app"}, {Title: "Three", Repo: "acme/app"},
		{Title: "Four", Repo: "acme/app"}, {Title: "Five", Repo: "acme/app"},
	}})
	l.post("/v1/items/I1/plan/approve", api.ApproveRequest{})
	l.mergePR("I1.1", 11, mergedPR{ci: 2 * time.Minute, review: 10 * time.Minute, merge: time.Minute})
	l.mergePR("I1.2", 12, mergedPR{ci: 6 * time.Minute, review: 30 * time.Minute, merge: 5 * time.Minute})
	l.mergePR("I1.3", 13, mergedPR{ci: 4 * time.Minute, review: 20 * time.Minute, merge: 3 * time.Minute})
	l.mergePR("I1.4", 14, mergedPR{ci: time.Minute, review: time.Minute, merge: time.Minute, unreadable: true})
	l.open("I1.5", 15)
	l.now = l.now.Add(90 * time.Minute)
	adopted := api.AdoptRequest{Workstream: "acme", Repo: "acme/app", Number: 21, HeadRepo: "acme/app", Branch: "feature-x", HeadSHA: "abc", Author: "pat", Title: "Adopted"}
	l.post("/v1/github/adopt", adopted)
	var board api.Board
	if err := l.client.Get(t.Context(), "/v1/board?workstream=acme", &board); err != nil || len(board.Slices) != 1 {
		t.Fatalf("adopted slice: %v %+v", err, board.Slices)
	}
	adoptedPR := api.GitHubRequest{SliceID: board.Slices[0].ID, Repo: "acme/app", Number: 21, HeadSHA: "abc", Success: true, Ready: true, By: "pat"}
	l.post("/v1/github/checks", adoptedPR)
	l.post("/v1/github/merged", adoptedPR)
	l.merged = append(l.merged, l.now)
	return l
}

func workstreamCycleTimes(t *testing.T, report api.CycleTimesReport, name string) api.WorkstreamCycleTimes {
	t.Helper()
	for _, ws := range report.Workstreams {
		if ws.Workstream == name {
			return ws
		}
	}
	t.Fatalf("workstream %s missing from %+v", name, report.Workstreams)
	return api.WorkstreamCycleTimes{}
}

func minutes(n int64) int64 { return n * 60 }

func TestCycleTimesReportsPerWorkstreamMediansOfEveryPart(t *testing.T) {
	l := seedMedianLog(t)
	report := l.report("")
	if len(report.Workstreams) != 2 || report.Workstreams[0].Workstream != "acme" || report.Workstreams[1].Workstream != "default" {
		t.Fatalf("workstreams = %+v", report.Workstreams)
	}
	def := workstreamCycleTimes(t, report, "default")
	if def.Counts.Measured != 3 || def.Counts.Excluded != 1 || def.Counts.Unreadable[flow.EvChecksCompleted] != 1 || len(def.Counts.Missing) != 0 {
		t.Fatalf("default counts must measure the three readable merges and exclude the unreadable one, never the open PR: %+v", def.Counts)
	}
	want := api.CycleTimeMedians{
		TotalSeconds:              minutes(27),
		WaitingOnCISeconds:        minutes(4),
		WaitingForReviewerSeconds: minutes(20),
		WaitingForMergeSeconds:    minutes(3),
	}
	if def.Medians == nil || *def.Medians != want {
		t.Fatalf("default medians = %+v, want %+v", def.Medians, want)
	}
	acme := workstreamCycleTimes(t, report, "acme")
	if acme.Medians != nil || acme.Counts.Measured != 0 || acme.Counts.Excluded != 1 || acme.Counts.Missing[flow.EvPROpened] != 1 {
		t.Fatalf("an adopted PR with no recorded open must be excluded, not measured as zero: %+v", acme)
	}

	only := l.report("?workstream=default")
	if len(only.Workstreams) != 1 || only.Workstreams[0].Workstream != "default" {
		t.Fatalf("workstream filter = %+v", only.Workstreams)
	}
	if status, body := l.get("?workstream=nope"); status != http.StatusNotFound {
		t.Fatalf("unknown workstream: %d %s", status, body)
	}
}

func TestCycleTimesFiltersByMergeTimeWithLowerMedianForEvenCounts(t *testing.T) {
	l := seedMedianLog(t)
	period := func(start, end time.Time) string {
		return "?" + url.Values{"start": {start.Format(time.RFC3339)}, "end": {end.Format(time.RFC3339)}}.Encode()
	}
	first := workstreamCycleTimes(t, l.report(period(l.merged[0], l.merged[1])), "default")
	if first.Counts.Measured != 1 || first.Medians == nil || first.Medians.TotalSeconds != minutes(13) {
		t.Fatalf("the period must include its start and exclude its end: %+v %+v", first.Counts, first.Medians)
	}
	pair := workstreamCycleTimes(t, l.report(period(l.merged[0], l.merged[2])), "default")
	want := api.CycleTimeMedians{TotalSeconds: minutes(13), WaitingOnCISeconds: minutes(2), WaitingForReviewerSeconds: minutes(10), WaitingForMergeSeconds: minutes(1)}
	if pair.Counts.Measured != 2 || pair.Medians == nil || *pair.Medians != want {
		t.Fatalf("an even count must take the lower middle value: %+v %+v", pair.Counts, pair.Medians)
	}
	late := l.report(period(l.merged[3], l.merged[4].Add(time.Second)))
	if def := workstreamCycleTimes(t, late, "default"); def.Medians != nil || def.Counts.Measured != 0 || def.Counts.Excluded != 1 {
		t.Fatalf("a period holding only the unreadable merge must report it excluded with no medians: %+v", def)
	}
	if acme := workstreamCycleTimes(t, late, "acme"); acme.Counts.Excluded != 1 {
		t.Fatalf("acme in late period = %+v", acme)
	}
	empty := workstreamCycleTimes(t, l.report(period(l.merged[4].Add(time.Second), l.merged[4].Add(time.Hour))), "default")
	if empty.Medians != nil || empty.Counts.Measured != 0 || empty.Counts.Excluded != 0 {
		t.Fatalf("a period with no merge must report nothing: %+v", empty)
	}
	for _, query := range []string{"?start=yesterday", "?end=2026-12-01", "?start=2026-12-01T10:00:00Z&end=2026-12-01T10:00:00Z", "?start=2026-12-01T10:00:00Z&start=2026-12-01T11:00:00Z"} {
		if status, body := l.get(query); status != http.StatusBadRequest {
			t.Fatalf("%s: %d %s", query, status, body)
		}
	}
}

func TestCycleTimesDoNotDependOnTheCurrentTimeAndReplayByteIdentical(t *testing.T) {
	l := seedMedianLog(t)
	queries := []string{"", "?workstream=default", "?start=" + url.QueryEscape(l.merged[0].Format(time.RFC3339)) + "&end=" + url.QueryEscape(l.merged[2].Format(time.RFC3339))}
	before := map[string]string{}
	seq := l.eng.LastSeq()
	for _, query := range queries {
		status, body := l.get(query)
		if status != http.StatusOK {
			t.Fatalf("%s: %d %s", query, status, body)
		}
		before[query] = body
	}
	if l.eng.LastSeq() != seq {
		t.Fatal("the read appended to the event log")
	}
	l.now = l.now.Add(400 * 24 * time.Hour)
	for _, query := range queries {
		if _, body := l.get(query); body != before[query] {
			t.Fatalf("%s changed with the current time:\n%s\n%s", query, before[query], body)
		}
	}
	l.now = l.now.Add(30 * 24 * time.Hour)
	l.serve()
	for _, query := range queries {
		if _, body := l.get(query); body != before[query] {
			t.Fatalf("%s changed on replay:\n%s\n%s", query, before[query], body)
		}
	}
	if !strings.Contains(before[""], `"review_rounds":0`) || !strings.Contains(before[""], `"rework_runs_seconds":0`) {
		t.Fatalf("medians JSON must carry every part: %s", before[""])
	}
}

func TestCycleTimesRefuseARunToken(t *testing.T) {
	ctx := t.Context()
	storage := store.NewMemory()
	eng, err := flow.NewEngine(ctx, operatedConfig(), storage, time.Now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.SyncBacklog(ctx, "github", "", "default", []flow.BacklogItem{{Ref: "ACME-1", Title: "Example", Owner: "owner"}}); err != nil {
		t.Fatal(err)
	}
	claim, err := eng.ClaimPlan(ctx, "owner", "", "runner", "default", "I1")
	if err != nil {
		t.Fatal(err)
	}
	service := api.NewService(api.AuthOptions{Authenticator: ruleAuthenticator{"reader-login": "reader"}})
	service.Ready(eng, storage)
	request := func(token string, want int) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/v1/board/cycle-times", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		res := httptest.NewRecorder()
		service.ServeHTTP(res, req)
		if res.Code != want {
			t.Fatalf("GET as %s: got %d, want %d: %s", token, res.Code, want, res.Body)
		}
		return res.Body.String()
	}
	if body := request(claim.RunToken, http.StatusForbidden); !strings.Contains(body, "a run token can only") {
		t.Fatal(body)
	}
	request("reader-login", http.StatusOK)
}
