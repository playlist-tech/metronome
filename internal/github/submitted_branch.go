package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/githubapp"
)

type BranchPresence string

const (
	BranchPresent BranchPresence = "present"
	BranchMissing BranchPresence = "missing"
	BranchUnknown BranchPresence = "unknown"
)

type BranchReader interface {
	SubmittedBranch(ctx context.Context, repo, branch string, scope BranchPRScope) (BranchPresence, error)
}

type TerminalBranchPRError struct {
	Repo, Branch string
	Number       int
}

func (e *TerminalBranchPRError) Error() string {
	return fmt.Sprintf("branch %s is gone from %s after %s closed or merged; not asking", e.Branch, e.Repo, FormatPRRef(e.Repo, e.Number))
}

// SubmittedBranch reads whether branch exists in repo. Any read it cannot complete is BranchUnknown with the error.
func (g GH) SubmittedBranch(ctx context.Context, repo, branch string, scope BranchPRScope) (BranchPresence, error) {
	if !ValidRepo(repo) || branch == "" {
		return BranchUnknown, errors.New("invalid repository or branch")
	}
	data, err := g.call(ctx, repo, "api", "repos/"+repo+"/git/ref/heads/"+escapePath(branch))
	if err == nil {
		var ref struct{ Object struct{ SHA string } }
		if err := json.Unmarshal(data, &ref); err != nil {
			return BranchUnknown, err
		}
		if !headSHA.MatchString(ref.Object.SHA) {
			return BranchUnknown, errors.New("branch ref lacks a valid SHA")
		}
		return BranchPresent, nil
	}
	if errors.Is(err, githubapp.ErrNotInstalled) || !strings.Contains(err.Error(), "HTTP 404") || updateRateLimit.MatchString(err.Error()) {
		return BranchUnknown, err
	}
	owner, _, _ := strings.Cut(repo, "/")
	query := url.Values{"head": {owner + ":" + branch}, "state": {"closed"}, "per_page": {"100"}}
	data, err = g.call(ctx, repo, "api", "--paginate", "repos/"+repo+"/pulls?"+query.Encode())
	if err != nil {
		return BranchUnknown, err
	}
	candidates, err := ParseBranchPRCandidates(data)
	if err != nil {
		return BranchUnknown, err
	}
	for _, candidate := range candidates {
		if candidate.HeadRef == branch && strings.EqualFold(candidate.HeadRepo, repo) && endedForSubmission(candidate, scope) {
			return BranchUnknown, &TerminalBranchPRError{Repo: repo, Branch: branch, Number: candidate.Number}
		}
	}
	return BranchMissing, nil
}

func endedForSubmission(candidate BranchPRCandidate, scope BranchPRScope) bool {
	ended := candidate.MergedAt
	if ended.IsZero() {
		ended = candidate.ClosedAt
	}
	return staleMerged(BranchPRCandidate{MergedAt: ended, HeadSHA: candidate.HeadSHA}, scope) == ""
}

func (p Poller) checkSubmittedBranch(ctx context.Context, sl flow.Slice, res *PollResult) {
	settings, ok := res.branchChecks[sl.Workstream]
	if !ok {
		settings = flow.DefaultBranchCheckSettings()
	}
	reader, readable := p.Source.(BranchReader)
	if !settings.Enabled || !readable || !sl.BranchCheckApplies() {
		return
	}
	presence, err := reader.SubmittedBranch(ctx, sl.Repo, sl.Branch, branchScope(sl))
	if errors.Is(err, githubapp.ErrNotInstalled) {
		res.repoError(sl.Repo, sl.ID, err)
		return
	}
	if err != nil || presence == BranchUnknown {
		detail := "unknown"
		if err != nil {
			detail = mergeDetail(err.Error())
		}
		res.Notes = append(res.Notes, fmt.Sprintf("%s: could not tell whether branch %s is in %s; nothing recorded: %s", sl.ID, sl.Branch, sl.Repo, detail))
		return
	}
	since, seen := sl.BranchMissingSince()
	switch {
	case presence == BranchPresent && sl.BranchMissing == nil:
		return
	case presence == BranchMissing && seen && sl.BranchMissing.FlagID != "":
		res.Notes = append(res.Notes, fmt.Sprintf("%s: branch %s is still missing from %s; the item owner has been asked", sl.ID, sl.Branch, sl.Repo))
		return
	case presence == BranchMissing && seen && p.now().Sub(since) < settings.GraceDuration():
		res.Notes = append(res.Notes, fmt.Sprintf("%s: branch %s missing from %s since %s; asking after the %s grace", sl.ID, sl.Branch, sl.Repo, since.UTC().Format("15:04:05Z"), settings.GraceDuration()))
		return
	}
	req := flow.SubmittedBranchRequest{SliceID: sl.ID, Repo: sl.Repo, Branch: sl.Branch, Present: presence == BranchPresent}
	action := Action{Event: "submitted-branch", RequestID: fmt.Sprintf("github:%s:%s:submitted-branch:%s:%s:v%d", sl.ID, sl.Repo, sl.Branch, presence, sl.Version),
		Request: api.GitHubRequest{SliceID: sl.ID, Repo: sl.Repo}}
	var out flow.Result
	if p.postMergeActionTo(ctx, "/v1/github/submitted-branch", action, req, &out, res) {
		res.Recorded = append(res.Recorded, action)
	}
	if presence == BranchMissing && !seen {
		res.Notes = append(res.Notes, fmt.Sprintf("%s: branch %s is not in %s; asking the item owner if it is still missing after the %s grace", sl.ID, sl.Branch, sl.Repo, settings.GraceDuration()))
	}
}
