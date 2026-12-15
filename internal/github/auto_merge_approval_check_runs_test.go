package github

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

type approvalCheckRunSource struct {
	GH
	t        *testing.T
	activity *Activity
	writers  map[string]bool
	obs      []checkObs
	err      error
	reads    *int
	forbid   bool
}

func (s approvalCheckRunSource) Activity(context.Context, string, int) (*Activity, error) {
	activity := *s.activity
	return &activity, nil
}

func (s approvalCheckRunSource) CanWrite(_ context.Context, _ string, login string) (bool, error) {
	return s.writers[login], nil
}

func (s approvalCheckRunSource) RequiredChecks(_ context.Context, snap *Snapshot) error {
	*s.reads++
	if s.forbid {
		s.t.Fatal("required checks read with ai_reviewer_check_runs off")
	}
	if !snap.CheckRunApps || snap.HeadSHA != "head" || snap.Repo != "acme/app" || snap.Number != 7 {
		s.t.Fatalf("required checks read without app slugs for the PR head: %+v", snap)
	}
	if s.err != nil {
		return s.err
	}
	snap.applyRequiredChecks(s.obs)
	return nil
}

func TestVerifyApprovalAIReviewerCheckRuns(t *testing.T) {
	run := func(status, conclusion string, started time.Time) checkObs {
		obs := checkObs{typename: "CheckRun", name: "review", appSlug: "acme-reviewer", commit: "head", status: status, conclusion: conclusion, started: started}
		if status == "COMPLETED" {
			obs.completed = started.Add(time.Minute)
		}
		return obs
	}
	passed := run("COMPLETED", "SUCCESS", t0.Add(time.Minute))
	failed := run("COMPLETED", "FAILURE", t0.Add(5*time.Minute))
	otherApp := passed
	otherApp.appSlug = "other-app"
	tier := 1
	for _, path := range []struct {
		name, by string
		settled  bool
		kind     string
	}{
		{"require_settled", "rev", true, "human"},
		{"delegate", "lead", false, "delegate"},
	} {
		for _, test := range []struct {
			name    string
			on      bool
			obs     []checkObs
			readErr error
			want    error
		}{
			{"on_qualifying_run", true, []checkObs{passed}, nil, nil},
			{"on_no_qualifying_run", true, []checkObs{otherApp}, nil, flow.ErrApprovalDenied},
			{"on_newest_run_failed", true, []checkObs{passed, failed}, nil, flow.ErrApprovalDenied},
			{"on_read_failed", true, []checkObs{passed}, errors.New("graphql down"), ErrIncompleteActivity},
			{"off", false, []checkObs{passed}, nil, flow.ErrApprovalDenied},
		} {
			t.Run(path.name+"/"+test.name, func(t *testing.T) {
				settings := checkRunSettings(test.on)
				merge := flow.DefaultMergeSettings()
				merge.Approvers, merge.AutoTiers = []string{"lead"}, []int{1}
				body := ReviewBody{Comment: Comment{ID: "approval", Author: Author{Login: path.by, Person: true}, CreatedAt: t0}, State: ReviewApproved, CommitSHA: "head"}
				reads := 0
				source := approvalCheckRunSource{t: t, activity: &Activity{HeadSHA: "head", Viewer: "example[bot]", Visibility: "PRIVATE", ReviewBodies: []ReviewBody{body}},
					writers: map[string]bool{"rev": true}, obs: test.obs, err: test.readErr, reads: &reads, forbid: !test.on}
				scope := flow.ApprovalScope{By: path.by, Item: flow.Item{Owner: "pat", PlanConfirmedTier: true, ConfirmedTier: tier}, Slice: flow.Slice{ID: "I1.1", PR: &flow.PR{Repo: "acme/app", Number: 7, HeadSHA: "head"}},
					Merge: merge, Review: settings, RequireSettled: path.settled}
				got, err := (LiveReviews{Source: source}).VerifyApproval(t.Context(), scope)
				if test.want == nil {
					if err != nil || got.Kind != path.kind || got.ReviewID != "approval" {
						t.Fatalf("want %s approval, got %+v %v", path.kind, got, err)
					}
				} else if !errors.Is(err, test.want) {
					t.Fatalf("want %v, got %+v %v", test.want, got, err)
				}
				if wantReads := map[bool]int{true: 1, false: 0}[test.on]; reads != wantReads {
					t.Fatalf("required checks read %d times, want %d", reads, wantReads)
				}
			})
		}
	}
}
