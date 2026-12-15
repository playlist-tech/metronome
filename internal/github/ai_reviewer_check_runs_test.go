package github

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

func checkRunSettings(on bool) flow.ReviewSettings {
	settings := aliasSettings(true)
	settings.AIReviewerCheckRuns = on
	return settings
}

func checkRunSnapshot(runs ...CheckRunEvidence) *Snapshot {
	snap := aliasOpenSnapshot()
	snap.HeadCheckRuns = runs
	return snap
}

func headCheckRun(slug, status, conclusion string) CheckRunEvidence {
	return CheckRunEvidence{Commit: "head", AppSlug: slug, Status: status, Conclusion: conclusion, CompletedAt: t0.Add(7 * time.Minute)}
}

func TestAIReviewerCheckRuns(t *testing.T) {
	const waiting = "waiting for acme-reviewer to review the current head"
	evaluate := func(settings flow.ReviewSettings, snap *Snapshot, threads ...Thread) HumanReviewEvaluation {
		return EvaluateHumanReview(inReview("head"), settings, flow.DefaultMergeSettings(), snap, aliasRead(nil, threads...), t0.Add(time.Hour), func(string) (bool, error) { return false, nil })
	}
	older := headCheckRun("acme-reviewer", "COMPLETED", "SUCCESS")
	older.Commit = "older"
	for _, test := range []struct {
		name     string
		settings flow.ReviewSettings
		run      CheckRunEvidence
		ready    bool
	}{
		{"off_still_waiting", checkRunSettings(false), headCheckRun("acme-reviewer", "COMPLETED", "NEUTRAL"), false},
		{"on_matching_app_neutral", checkRunSettings(true), headCheckRun("acme-reviewer", "COMPLETED", "NEUTRAL"), true},
		{"on_matching_app_success", checkRunSettings(true), headCheckRun("acme-reviewer", "COMPLETED", "SUCCESS"), true},
		{"alias_app", checkRunSettings(true), headCheckRun("Reviewer-Bot[bot]", "COMPLETED", "SUCCESS"), true},
		{"wrong_app", checkRunSettings(true), headCheckRun("other-app", "COMPLETED", "SUCCESS"), false},
		{"github_actions_app", checkRunSettings(true), headCheckRun("github-actions", "COMPLETED", "SUCCESS"), false},
		{"pending", checkRunSettings(true), headCheckRun("acme-reviewer", "IN_PROGRESS", ""), false},
		{"failure", checkRunSettings(true), headCheckRun("acme-reviewer", "COMPLETED", "FAILURE"), false},
		{"older_head", checkRunSettings(true), older, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := evaluate(test.settings, checkRunSnapshot(test.run))
			if test.ready && (got.Readiness != ReadinessReady || got.Err != nil) {
				t.Fatalf("want ready: %+v", got)
			}
			if !test.ready && (got.Readiness != ReadinessNotReady || got.Reason != waiting) {
				t.Fatalf("want %q: %+v", waiting, got)
			}
		})
	}

	t.Run("github_actions_app_configured_as_reviewer", func(t *testing.T) {
		settings := checkRunSettings(true)
		settings.RequiredAIReviewers, settings.AIReviewerAliases = []string{"github-actions"}, nil
		got := evaluate(settings, checkRunSnapshot(headCheckRun("github-actions[bot]", "COMPLETED", "SUCCESS")))
		if got.Readiness != ReadinessNotReady || got.Reason != "waiting for github-actions to review the current head" {
			t.Fatalf("github-actions check run counted: %+v", got)
		}
	})

	t.Run("wrong_app_without_slug", func(t *testing.T) {
		if got := evaluate(checkRunSettings(true), checkRunSnapshot(headCheckRun("", "COMPLETED", "SUCCESS"))); got.Readiness != ReadinessNotReady || got.Reason != waiting {
			t.Fatalf("check run without app slug counted: %+v", got)
		}
	})

	t.Run("reach_uses_completed_at", func(t *testing.T) {
		run := headCheckRun("acme-reviewer", "COMPLETED", "NEUTRAL")
		run.CompletedAt = t0.Add(30 * time.Minute)
		comment := Comment{ID: "C1", Author: Author{Login: "pat", Person: true}, Body: "Looks fine.", CreatedAt: t0.Add(10 * time.Minute)}
		thread := Thread{ID: "T1", Resolved: true, Comments: []Comment{comment}}
		got := evaluate(checkRunSettings(true), checkRunSnapshot(run), thread)
		reach := humanReviewReach(checkRunSettings(true), checkRunSnapshot(run), aliasRead(nil, thread).Activity)
		if got.Readiness != ReadinessReady || !got.ReachAt.Equal(run.CompletedAt) || !reach.Equal(run.CompletedAt) {
			t.Fatalf("reach %v / %+v, want %v", reach, got, run.CompletedAt)
		}
		run.CompletedAt = time.Time{}
		if reach := humanReviewReach(checkRunSettings(true), checkRunSnapshot(run), aliasRead(nil).Activity); !reach.IsZero() {
			t.Fatalf("undated check run gave reach %v", reach)
		}
		if reach := humanReviewReach(checkRunSettings(false), checkRunSnapshot(headCheckRun("acme-reviewer", "COMPLETED", "NEUTRAL")), aliasRead(nil).Activity); !reach.Equal(t0) {
			t.Fatalf("off reach %v, want %v", reach, t0)
		}
	})

	t.Run("approval_still_required", func(t *testing.T) {
		got := evaluate(checkRunSettings(true), checkRunSnapshot(headCheckRun("acme-reviewer", "COMPLETED", "SUCCESS")))
		if got.Readiness != ReadinessReady || got.Verdict != nil || got.Approvals != nil {
			t.Fatalf("check run approved: %+v", got)
		}
		opener := Comment{ID: "C1", Author: Author{Login: "reviewer-bot"}, Body: "Consider a guard here.", CreatedAt: t0}
		thread := Thread{ID: "T1", Path: "main.go", Line: 3, Comments: []Comment{opener}}
		if got := evaluate(checkRunSettings(true), checkRunSnapshot(headCheckRun("acme-reviewer", "COMPLETED", "SUCCESS")), thread); got.Readiness != ReadinessNotReady || got.Reason != "a required reviewer's thread is unresolved" {
			t.Fatalf("unresolved reviewer thread: %+v", got)
		}

		f := newAliasFixture(t, true, false, nil)
		on := true
		if _, err := f.eng.SetReviewSettings(t.Context(), "operator", "", "default", flow.PartialReviewSettings{AIReviewerCheckRuns: &on}); err != nil {
			t.Fatal(err)
		}
		f.snap.HeadCheckRuns = []CheckRunEvidence{{Commit: "abc", AppSlug: "acme-reviewer", Status: "COMPLETED", Conclusion: "SUCCESS", CompletedAt: f.now.Add(-time.Second)}}
		f.arrive(t)
		sl, _ := f.slice()
		if approved := f.events(flow.EvPRApproved, 0); len(approved) != 0 || sl.Status == flow.SliceApproved || sl.PR.ApprovedBy != "" {
			t.Fatalf("check run recorded an approval: %+v %s %+v", approved, sl.Status, sl.PR)
		}
	})

	t.Run("latest_run_wins", func(t *testing.T) {
		run := func(slug, status, conclusion string, started time.Time) checkObs {
			return checkObs{typename: "CheckRun", name: "review", appSlug: slug, commit: "head", status: status, conclusion: conclusion, started: started, completed: started.Add(time.Minute)}
		}
		passed := run("acme-reviewer", "COMPLETED", "SUCCESS", t0.Add(time.Minute))
		queued := run("acme-reviewer", "QUEUED", "", time.Time{})
		queued.completed = time.Time{}
		for _, test := range []struct {
			name  string
			obs   []checkObs
			ready bool
		}{
			{"passed_alone", []checkObs{passed}, true},
			{"rerun_in_progress", []checkObs{passed, run("acme-reviewer", "IN_PROGRESS", "", t0.Add(5*time.Minute))}, false},
			{"rerun_queued", []checkObs{passed, queued}, false},
			{"rerun_failed", []checkObs{passed, run("acme-reviewer", "COMPLETED", "FAILURE", t0.Add(5*time.Minute))}, false},
			{"rerun_failed_listed_first", []checkObs{run("acme-reviewer", "COMPLETED", "FAILURE", t0.Add(5*time.Minute)), passed}, false},
			{"other_app_same_name_failed", []checkObs{passed, run("other-app", "COMPLETED", "FAILURE", t0.Add(5*time.Minute))}, true},
		} {
			t.Run(test.name, func(t *testing.T) {
				applied := &Snapshot{HeadSHA: "head", CheckRunApps: true}
				applied.applyRequiredChecks(test.obs)
				got := evaluate(checkRunSettings(true), checkRunSnapshot(applied.HeadCheckRuns...))
				if test.ready && (got.Readiness != ReadinessReady || got.Err != nil) {
					t.Fatalf("want ready: %+v (runs %+v)", got, applied.HeadCheckRuns)
				}
				if !test.ready && (got.Readiness != ReadinessNotReady || got.Reason != waiting) {
					t.Fatalf("want %q: %+v (runs %+v)", waiting, got, applied.HeadCheckRuns)
				}
			})
		}
	})

	t.Run("parse", func(t *testing.T) {
		node := `{"__typename":"CheckRun","name":"review","status":"COMPLETED","conclusion":"NEUTRAL","startedAt":"2026-12-01T09:00:00Z","completedAt":"2026-12-01T09:05:00Z","isRequired":false,"checkSuite":{"app":{"slug":"acme-reviewer"},"workflowRun":null}}`
		for _, on := range []bool{false, true} {
			query := requiredChecksQuery
			if on {
				query = appChecksQuery
			}
			gh, done := exchanges(t, []ghExchange{{args: []string{"api", "graphql", "--paginate", "-f", "query=" + query,
				"-f", "owner=acme", "-f", "name=app", "-F", "number=7"}, response: checkPage("aaa", false, node)}})
			snap := open("aaa", ChecksPending)
			snap.CheckRunApps = on
			if err := gh.RequiredChecks(t.Context(), snap); err != nil {
				t.Fatal(err)
			}
			done()
			want := CheckRunEvidence{Commit: "aaa", AppSlug: "acme-reviewer", Name: "review", Status: "COMPLETED", Conclusion: "NEUTRAL", StartedAt: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC), CompletedAt: time.Date(2026, 12, 1, 9, 5, 0, 0, time.UTC)}
			if on && (len(snap.HeadCheckRuns) != 1 || snap.HeadCheckRuns[0] != want) {
				t.Fatalf("evidence %+v, want %+v", snap.HeadCheckRuns, want)
			}
			if !on && snap.HeadCheckRuns != nil {
				t.Fatalf("off kept evidence %+v", snap.HeadCheckRuns)
			}
		}
		if !strings.Contains(appChecksQuery, "checkSuite{app{slug} workflowRun") || !strings.Contains(mergeAppChecksQuery, "app{databaseId slug}") ||
			checksQuery(false, false) != requiredChecksQuery || checksQuery(true, false) != mergeChecksQuery {
			t.Fatal("check-run app queries")
		}
	})
}

func checkRunMergeGH(t *testing.T, on bool) GH {
	return GH{Run: func(_ context.Context, args ...string) ([]byte, error) {
		joined, fixture := strings.Join(args, " "), "pr_view"
		for _, route := range [][2]string{{"isRequired", "graphql_required_checks"}, {"reviewThreads", "review_activity"}, {"mergeCommitAllowed", "graphql_merge_flags"}, {"/rules/branches/", "rules_branches"}, {"/branches/", "branches"}} {
			if args[0] != "pr" && fixture == "pr_view" && strings.Contains(joined, route[0]) {
				fixture = route[1]
			}
		}
		data, err := os.ReadFile(filepath.Join("testdata", "merge", fixture+".json"))
		if err != nil {
			t.Fatal(err)
		}
		if fixture == "graphql_required_checks" {
			if strings.Contains(joined, "slug") != on {
				t.Fatalf("check-run app slug requested %v, want %v", strings.Contains(joined, "slug"), on)
			}
			run := `{"__typename": "CheckRun", "name": "review", "status": "COMPLETED", "conclusion": "NEUTRAL", "startedAt": "2026-12-01T17:06:52Z", "completedAt": "2026-12-01T17:07:52Z", "isRequired": false, "checkSuite": {"app": {"slug": "acme-reviewer"}}},`
			build := `{"__typename": "CheckRun", "name": "Build"`
			data = []byte(strings.Replace(string(data), build, run+build, 1))
		}
		return data, nil
	}}
}

func TestAIReviewerCheckRunsMerge(t *testing.T) {
	for _, on := range []bool{true, false} {
		target := MergeTarget{Host: "github.com", Repo: "acme/app", Number: 7, Head: mergeFixtureHead, Approvers: []string{"rev"}, RequiredAI: []string{"acme-reviewer"}, AICheckRuns: on}
		_, err := checkRunMergeGH(t, on).MergePreview(t.Context(), target)
		if on && err != nil {
			t.Fatalf("on: %v", err)
		}
		if !on && (err == nil || err.Error() != "waiting for acme-reviewer to review the current head") {
			t.Fatalf("off: %v", err)
		}
	}
}
