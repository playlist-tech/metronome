package clienv

import (
	"net/http"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

type CycleTimeLog struct {
	*Env
	Engine *flow.Engine
	Merged []time.Time
	count  int
}

type MergedPR struct {
	CI, Review, Merge time.Duration
	Unreadable        bool
}

func NewCycleTimeLog(t *testing.T) *CycleTimeLog {
	t.Helper()
	clock := NewRunClockAt(time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC))
	cfg := OperatedConfig()
	cfg.Lease = 24 * time.Hour
	eng, err := flow.NewEngine(t.Context(), cfg, store.NewMemory(), clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	env := &Env{T: t, HTTP: &http.Client{Transport: HandlerTransport{Handler: api.Handler(eng)}}, Dir: t.TempDir(), Clock: clock}
	return &CycleTimeLog{Env: env, Engine: eng}
}

func (l *CycleTimeLog) ok(_ flow.Result, err error) {
	l.T.Helper()
	if err != nil {
		l.T.Fatal(err)
	}
}

func (l *CycleTimeLog) Client() api.Client {
	return api.Client{BaseURL: l.ServerURL(), HTTP: l.HTTP, Actor: "operator"}
}

func (l *CycleTimeLog) open(workstream string, number int) string {
	l.T.Helper()
	ctx := l.T.Context()
	l.count++
	ref := "ACME-" + string(rune('0'+l.count))
	id := "I" + string(rune('0'+l.count))
	one := 1
	l.ok(l.Engine.SyncBacklog(ctx, "pat", "", workstream, []flow.BacklogItem{{Ref: ref, Title: "Export " + ref, Owner: "pat", PredictedTier: &one, Slices: []flow.SliceSpec{{Title: "API", Repo: "acme/app"}}}}))
	l.ok(l.Engine.StartPlan(ctx, "pat", "", workstream, id))
	l.ok(l.Engine.ApprovePlan(ctx, "pat", "", id, nil))
	result, err := l.Engine.Claim(ctx, "runner", "", "runner", workstream, id+".1")
	if err != nil {
		l.T.Fatal(err)
	}
	claim, found := flow.ClaimFrom(result)
	if !found {
		l.T.Fatal("missing slice claim")
	}
	l.ok(l.Engine.Submit(ctx, "runner", "", claim.RunID, "branch-"+id))
	l.ok(l.Engine.PROpened(ctx, "github", "", claim.SliceID, "acme/app", number, "head"))
	return claim.SliceID
}

func (l *CycleTimeLog) MergePR(workstream string, number int, spec MergedPR) {
	l.T.Helper()
	ctx := l.T.Context()
	id := l.open(workstream, number)
	if spec.Unreadable {
		l.ok(l.Engine.ChecksReportIncomplete(ctx, "github", "", flow.ChecksIncompleteRequest{SliceID: id, HeadSHA: "head", Detail: "base result unreadable"}))
		l.ok(l.Engine.ChecksReportComplete(ctx, "github", "", id, "head", "complete report read"))
	}
	l.Clock.Advance(spec.CI)
	l.ok(l.Engine.ChecksCompletedWith(ctx, "github", "", id, "head", true, true))
	l.ok(l.Engine.ReadyForReview(ctx, "github", "", id))
	l.Clock.Advance(spec.Review)
	l.ok(l.Engine.PRApproved(ctx, "github", "", id, "head", "rev"))
	l.Clock.Advance(spec.Merge)
	l.ok(l.Engine.PRMerged(ctx, "github", "", id, "rev"))
	l.Merged = append(l.Merged, l.Clock.Now())
	l.Clock.Advance(time.Hour)
}

func (l *CycleTimeLog) MergeAdoptedPR(workstream string, number int) {
	l.T.Helper()
	ctx := l.T.Context()
	l.ok(l.Engine.AdoptPR(ctx, "github", "", flow.Adoption{Workstream: workstream, Repo: "acme/app", Number: number, HeadRepo: "acme/app", Branch: "feature-adopted", HeadSHA: "abc", Author: "pat", Title: "Adopted"}))
	var id string
	l.Engine.View(func(s *flow.State) {
		for _, sl := range s.Slices {
			if sl.PR != nil && sl.PR.Number == number {
				id = sl.ID
			}
		}
	})
	if id == "" {
		l.T.Fatal("adopted slice not found")
	}
	l.ok(l.Engine.ChecksCompletedWith(ctx, "github", "", id, "abc", true, true))
	l.ok(l.Engine.PRMerged(ctx, "github", "", id, "pat"))
	l.Merged = append(l.Merged, l.Clock.Now())
}

func SeedCycleTimeLog(t *testing.T) *CycleTimeLog {
	t.Helper()
	l := NewCycleTimeLog(t)
	l.ok(l.Engine.CreateWorkstream(t.Context(), "operator", "", "acme", flow.PartialLimits{}))
	l.MergePR("", 11, MergedPR{CI: 2 * time.Minute, Review: 10 * time.Minute, Merge: time.Minute})
	l.MergePR("", 12, MergedPR{CI: 6 * time.Minute, Review: 30 * time.Minute, Merge: 5 * time.Minute})
	l.MergePR("", 13, MergedPR{CI: 4 * time.Minute, Review: 20 * time.Minute, Merge: 3 * time.Minute})
	l.MergePR("", 14, MergedPR{CI: time.Minute, Review: time.Minute, Merge: time.Minute, Unreadable: true})
	l.Clock.Advance(90 * time.Minute)
	l.MergeAdoptedPR("acme", 21)
	return l
}
