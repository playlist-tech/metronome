package clienv

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/cli"
	"github.com/jystringfellow/metronome/internal/clitest"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/github"
)

type AdoptionPRs map[int]*github.PullRequest

func (prs AdoptionPRs) Activity(_ context.Context, _ string, number int) (*github.Activity, error) {
	pr := prs[number]
	if pr == nil {
		return nil, nil
	}
	activity := FixtureActivity(&pr.Snapshot)
	for _, review := range pr.Reviews {
		activity.ReviewBodies = append(activity.ReviewBodies, github.ReviewBody{State: review.State, CommitSHA: review.CommitSHA,
			Comment: github.Comment{ID: review.ID, Author: github.Author{Login: review.Author, Person: true}, CreatedAt: review.SubmittedAt}})
	}
	return activity, nil
}

func (AdoptionPRs) CanWrite(context.Context, string, string) (bool, error) { return false, nil }

func (AdoptionPRs) ReplyToThread(context.Context, string, int, string, string) (string, error) {
	return "", nil
}

func (AdoptionPRs) ResolveThread(context.Context, string, string) error { return nil }

func (AdoptionPRs) CommentOnPR(context.Context, string, int, string) (string, error) {
	return "", nil
}

func (prs AdoptionPRs) PR(_ context.Context, _ string, number int) (*github.PullRequest, error) {
	return prs[number], nil
}

func (prs AdoptionPRs) LabelledPRs(_ context.Context, _, label string) ([]github.LabelledPR, error) {
	var result []github.LabelledPR
	for _, pr := range prs {
		for _, name := range pr.Labels {
			if name == label {
				result = append(result, github.LabelledPR{Number: pr.Number, CrossRepository: pr.CrossRepository, Labels: pr.Labels})
				break
			}
		}
	}
	return result, nil
}

func AdoptablePR() *github.PullRequest {
	return &github.PullRequest{Snapshot: github.Snapshot{Repo: "acme/app", Number: 12, HeadSHA: "abc", State: github.PROpen, HeadChecks: github.ChecksSuccess, ChecksRead: true}, Title: "Export", Author: "pat", HeadRef: "feature-x", HeadRepo: "acme/app", Labels: []string{"metronome:adopt"}}
}

func AppFixture(t *testing.T) *atomic.Int32 {
	t.Helper()
	key, err := clitest.AppKey()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("METRONOME_GITHUB_APP_ID", "1")
	t.Setenv("METRONOME_GITHUB_APP_INSTALLATION_ID", "2")
	t.Setenv("METRONOME_GITHUB_APP_PRIVATE_KEY", string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})))
	t.Setenv("METRONOME_GITHUB_APP_PRIVATE_KEY_FILE", "")
	t.Setenv("GH_TOKEN", "operator-fixture")
	var projectReads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/app/installations/2" && r.Method == "GET" {
			fmt.Fprint(w, `{"target_type":"Organization","permissions":{"contents":"write","organization_projects":"write"}}`)
			return
		}
		if r.URL.Path != "/app/installations/2/access_tokens" || r.Method != "POST" || !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ") {
			t.Error("unexpected token request")
		}
		if MintFixture(t, w, r, "app-fixture", "app-read-fixture")["organization_projects"] == "read" {
			projectReads.Add(1)
		}
	}))
	t.Cleanup(server.Close)
	t.Setenv("METRONOME_GITHUB_API_URL", server.URL)
	return &projectReads
}

type BranchPRs map[string]*github.Snapshot

func (b BranchPRs) PRForBranch(_ context.Context, _, branch string) (*github.Snapshot, error) {
	return b[branch], nil
}

func (b BranchPRs) Activity(_ context.Context, repo string, number int) (*github.Activity, error) {
	for _, snap := range b {
		if snap.Repo == repo && snap.Number == number {
			return FixtureActivity(snap), nil
		}
	}
	return nil, nil
}

func (BranchPRs) CanWrite(context.Context, string, string) (bool, error) { return false, nil }

func (BranchPRs) ReplyToThread(context.Context, string, int, string, string) (string, error) {
	return "", nil
}

func (BranchPRs) ResolveThread(context.Context, string, string) error { return nil }

func (BranchPRs) CommentOnPR(context.Context, string, int, string) (string, error) {
	return "", nil
}

func Poll(e *Env, prs github.Source, args ...string) (string, int) {
	e.T.Helper()
	var out, errOut bytes.Buffer
	code := cli.RunWithDeps(context.Background(),
		append([]string{"--server", "http://metronome.test", "--as", "github", "github", "poll"}, args...),
		&out, &errOut, cli.Deps{HTTP: e.HTTP, GitHub: prs})
	return out.String() + errOut.String(), code
}

type RecordingPR struct {
	BeforeCreate             func()
	PR                       github.NewPR
	Repo                     string
	State                    github.PRState
	CreateErr                error
	Reads, Defaults, Creates int
}

func (source *RecordingPR) PRForBranch(context.Context, string, string) (*github.Snapshot, error) {
	source.Reads++
	if source.State == "" {
		return nil, nil
	}
	return &github.Snapshot{Number: 4, State: source.State}, nil
}

func (source *RecordingPR) DefaultBranch(context.Context, string) (string, error) {
	source.Defaults++
	return "trunk", nil
}

func (source *RecordingPR) CreatePR(_ context.Context, repo string, pr github.NewPR) (int, string, error) {
	if source.BeforeCreate != nil {
		source.BeforeCreate()
	}
	source.Repo, source.PR = repo, pr
	source.Creates++
	source.State = github.PROpen
	return 4, "https://example.com/pr/4", source.CreateErr
}

func FixtureActivity(snap *github.Snapshot) *github.Activity {
	return &github.Activity{ReviewDecision: snap.ReviewDecision, ReviewDecisionUnknown: snap.ReviewDecisionUnknown, Visibility: "PRIVATE", Viewer: "example[bot]", HeadSHA: snap.HeadSHA}
}

func MintFixture(t *testing.T, w http.ResponseWriter, r *http.Request, full, read string) map[string]string {
	t.Helper()
	result := map[string]any{"token": full, "expires_at": time.Now().Add(time.Hour)}
	var body struct{ Permissions map[string]string }
	if r.ContentLength != 0 {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Permissions) == 0 {
			t.Error("expected scoped token request", err)
		}
		result["token"], result["permissions"] = read, body.Permissions
	}
	w.WriteHeader(201)
	json.NewEncoder(w).Encode(result)
	return body.Permissions
}

func SubmitBranchWithoutPR(e *Env) {
	e.T.Helper()
	backlog := e.File("backlog.json", api.BacklogRequest{Items: []flow.BacklogItem{{Ref: "ACME-1", Title: "Example", Owner: "pat", Slices: []flow.SliceSpec{{Title: "Example", Repo: "acme/app"}}}}})
	e.OK("pat", "backlog", "sync", backlog)
	e.OK("pat", "plan", "start")
	e.OK("pat", "plan", "approve", "I1")
	e.OK("laptop", "next", "--runner", "laptop")
	e.OK("laptop", "submit", "R1", "--branch", "metronome/I1.1")
}

type DiscoveringPRs struct{ Calls chan string }

func (source DiscoveringPRs) PRForBranch(context.Context, string, string) (*github.Snapshot, error) {
	return nil, nil
}

func (source DiscoveringPRs) BranchPR(_ context.Context, repo, branch string, _ github.BranchPRScope) (*github.PullRequest, error) {
	select {
	case source.Calls <- repo + " " + branch:
	default:
	}
	return &github.PullRequest{Snapshot: github.Snapshot{Repo: repo, Number: 42, HeadSHA: "abc1234", State: github.PROpen}}, nil
}
