package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
)

const baseChecksQuery = `query($owner:String!,$name:String!,$number:Int!,$endCursor:String){repository(owner:$owner,name:$name){pullRequest(number:$number){headRefOid baseRef{target{oid ... on Commit{statusCheckRollup{contexts(first:100,after:$endCursor){pageInfo{hasNextPage endCursor} nodes{__typename ... on CheckRun{name status conclusion startedAt completedAt checkSuite{workflowRun{databaseId workflow{name}}}} ... on StatusContext{context state createdAt}}}}}}}}}}`

// BaseCheckReader reports, for each failing required check at the PR head, the same check's latest result on the
// PR's base branch.
type BaseCheckReader interface {
	BaseChecks(ctx context.Context, snap *Snapshot) error
}

const (
	baseHoldUnread = "unread"
	baseHoldWait   = flow.BaseVerdictWait
	baseHoldRed    = flow.BaseVerdictRed
)

func (snap *Snapshot) baseApplicable() bool {
	return snap.ChecksRead && snap.HeadChecks == ChecksFailure && slices.ContainsFunc(snap.CheckReports, func(report flow.CheckReport) bool {
		return report.Required && report.State == flow.BaseCheckFailure && report.Name != ""
	})
}

// failingReport is the provider's report of the head's failing required checks and their failure signature; the
// signature is empty when the required set could not be read.
func (snap *Snapshot) failingReport() *flow.FailingChecks {
	if !snap.ChecksRead {
		return &flow.FailingChecks{}
	}
	return &flow.FailingChecks{Checks: slices.Clone(snap.FailingChecks), Signature: snap.FailureSignature}
}

func failureSignature(latest map[[4]string]checkObs) (string, map[[4]string]string) {
	var parts []string
	keys := map[[4]string]string{}
	for key, check := range latest {
		if check.result() != ChecksFailure || check.label() == "" {
			continue
		}
		keys[key] = check.label()
		outcome := check.conclusion
		if check.typename == "StatusContext" {
			outcome = check.state
		}
		parts = append(parts, check.label()+"="+outcome)
	}
	slices.Sort(parts)
	return strings.Join(slices.Compact(parts), ", "), keys
}

// classifyBase sets BaseHold from the base results read for the failing required checks: unread, wait or red hold
// every automatic re-run and rework for them; empty means the failure is the PR's.
func (snap *Snapshot) classifyBase() {
	snap.BaseHold = ""
	if !snap.baseApplicable() {
		return
	}
	if !snap.BaseBranchRead {
		snap.BaseHold = baseHoldUnread
		return
	}
	verdict, _, err := flow.ClassifyBaseChecks(snap.BaseBranchChecks)
	switch {
	case err != nil:
		snap.BaseHold = baseHoldUnread
	case verdict != flow.BaseVerdictOwn:
		snap.BaseHold = verdict
	}
}

func (g GH) BaseChecks(ctx context.Context, snap *Snapshot) error {
	snap.BaseBranchRead, snap.BaseBranchHead, snap.BaseBranchChecks = false, "", nil
	if len(snap.failingKeys) == 0 {
		return nil
	}
	owner, name, _ := strings.Cut(snap.Repo, "/")
	data, err := g.call(ctx, snap.Repo, "api", "graphql", "--paginate", "-f", "query="+baseChecksQuery,
		"-f", "owner="+owner, "-f", "name="+name, "-F", "number="+strconv.Itoa(snap.Number))
	if err != nil {
		return err
	}
	base, obs, err := parseBaseChecks(data, snap.HeadSHA)
	if err != nil {
		return err
	}
	latest := latestBaseChecks(obs)
	checks := make([]flow.BaseCheck, 0, len(snap.failingKeys))
	for key, label := range snap.failingKeys {
		state := flow.BaseCheckAbsent
		if check, ok := latest[key]; ok {
			switch check.result() {
			case ChecksFailure:
				if check.conclusivelyFailed() {
					state = flow.BaseCheckFailure
				}
			case ChecksPending:
				state = flow.BaseCheckPending
			default:
				state = flow.BaseCheckSuccess
			}
		}
		checks = append(checks, flow.BaseCheck{Name: label, State: state})
	}
	slices.SortFunc(checks, func(left, right flow.BaseCheck) int { return strings.Compare(left.Name, right.Name) })
	snap.BaseBranchRead, snap.BaseBranchHead, snap.BaseBranchChecks = true, base, checks
	return nil
}

// latestBaseChecks picks each base check's latest run. A run that has not completed wins over a completed run that did
// not start after it, since a queued re-run reports no start time until it runs.
func latestBaseChecks(obs []checkObs) map[[4]string]checkObs {
	latest := make(map[[4]string]checkObs)
	for _, check := range obs {
		key := [4]string{check.typename, check.workflow, check.name, check.context}
		if prev, ok := latest[key]; !ok || check.supersedesOnBase(prev) {
			latest[key] = check
		}
	}
	return latest
}

func (check checkObs) supersedesOnBase(prev checkObs) bool {
	pending, prevPending := check.result() == ChecksPending, prev.result() == ChecksPending
	switch {
	case pending && !prevPending:
		return check.started.IsZero() || !check.started.Before(prev.started)
	case prevPending && !pending:
		return !prev.started.IsZero() && prev.started.Before(check.started)
	}
	return !check.started.Before(prev.started)
}

// conclusivelyFailed reports whether a completed check failed on its merits; a cancelled, timed-out, stale,
// action-required or errored result says nothing about the code it ran on.
func (check checkObs) conclusivelyFailed() bool {
	if check.typename == "StatusContext" {
		return check.state == "FAILURE"
	}
	return check.status == "COMPLETED" && (check.conclusion == "FAILURE" || check.conclusion == "STARTUP_FAILURE")
}

type baseCheckPage struct {
	Errors []json.RawMessage
	Data   struct {
		Repository *struct {
			PullRequest *struct {
				HeadRefOid string
				BaseRef    *struct {
					Target *struct {
						Oid               string
						StatusCheckRollup json.RawMessage
					}
				}
			}
		}
	}
}

func parseBaseChecks(data []byte, head string) (string, []checkObs, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	var obs []checkObs
	base := ""
	for pageNumber, more := 1, true; ; pageNumber++ {
		var page baseCheckPage
		err := decoder.Decode(&page)
		if errors.Is(err, io.EOF) && !more {
			return base, obs, nil
		}
		if err != nil {
			return "", nil, fmt.Errorf("base-check page %d: %w", pageNumber, err)
		}
		if !more {
			return "", nil, errors.New("unexpected extra base-check page")
		}
		if len(page.Errors) > 0 {
			return "", nil, fmt.Errorf("base-check page %d returned GraphQL errors", pageNumber)
		}
		repo := page.Data.Repository
		if repo == nil || repo.PullRequest == nil {
			return "", nil, errors.New("base-check response has no pull request")
		}
		pr := repo.PullRequest
		if head == "" || pr.HeadRefOid != head {
			return "", nil, errors.New("base-check response does not match the PR head")
		}
		if pr.BaseRef == nil || pr.BaseRef.Target == nil || !mergeHeadSHA.MatchString(pr.BaseRef.Target.Oid) {
			return "", nil, errors.New("base-check response has no base branch head")
		}
		if base != "" && pr.BaseRef.Target.Oid != base {
			return "", nil, errors.New("base branch moved while its checks were read")
		}
		base = pr.BaseRef.Target.Oid
		rawRollup := pr.BaseRef.Target.StatusCheckRollup
		if len(rawRollup) == 0 {
			return "", nil, errors.New("base-check response has no status rollup")
		}
		if string(rawRollup) == "null" && pageNumber == 1 {
			more = false
			continue
		}
		var rollup requiredCheckRollup
		if err := json.Unmarshal(rawRollup, &rollup); err != nil {
			return "", nil, fmt.Errorf("base-check rollup: %w", err)
		}
		if rollup.Contexts == nil || rollup.Contexts.PageInfo == nil || rollup.Contexts.PageInfo.HasNextPage == nil || rollup.Contexts.Nodes == nil {
			return "", nil, errors.New("base-check response has incomplete contexts")
		}
		more = *rollup.Contexts.PageInfo.HasNextPage
		if more && rollup.Contexts.PageInfo.EndCursor == "" {
			return "", nil, errors.New("base-check response has no cursor for the next page")
		}
		for _, node := range rollup.Contexts.Nodes {
			if node.Typename != "CheckRun" && node.Typename != "StatusContext" {
				return "", nil, errors.New("base-check response has an unreadable check")
			}
			started, completed := node.StartedAt, node.CompletedAt
			if node.Typename == "StatusContext" {
				started, completed = node.CreatedAt, node.CreatedAt
			}
			run := node.CheckSuite.WorkflowRun
			obs = append(obs, checkObs{typename: node.Typename, name: node.Name, context: node.Context,
				status: node.Status, conclusion: node.Conclusion, state: node.State, started: started, completed: completed,
				runID: run.DatabaseID, workflow: run.Workflow.Name, commit: base})
		}
	}
}

func (p Poller) readBaseChecks(ctx context.Context, sl flow.Slice, snap *Snapshot, res *PollResult) {
	if !snap.baseApplicable() {
		return
	}
	var err error
	if reader, ok := p.Source.(BaseCheckReader); ok {
		err = reader.BaseChecks(ctx, snap)
	} else {
		err = errors.New("the check provider does not report base-branch results")
	}
	if err != nil {
		snap.BaseBranchRead = false
		ref := FormatPRRef(snap.Repo, snap.Number)
		if !slices.Contains(res.BaseChecksUnavailable, ref) {
			res.BaseChecksUnavailable = append(res.BaseChecksUnavailable, ref)
			res.Notes = append(res.Notes, fmt.Sprintf("%s: base-branch results unavailable for %s; failing required checks at %s held: no re-run, no rework: %s",
				sl.ID, ref, short(snap.HeadSHA), mergeDetail(err.Error())))
		}
	}
	snap.classifyBase()
	snap.applyBaseReports()
}

// clearBaseRed reports base results that no longer hold the recorded head's failing checks, before reconcile records
// them, so the tracker clears the base-red ask first.
func (p Poller) clearBaseRed(ctx context.Context, sl flow.Slice, snap *Snapshot, res *PollResult) {
	if snap == nil || snap.State != PROpen || !sl.MatchesPR(snap.Repo, snap.Number) || sl.PR.HeadSHA != snap.HeadSHA {
		return
	}
	if snap.BaseHold == "" && (sl.BaseRed != nil || sl.BaseWait != nil) && snap.baseApplicable() && snap.BaseBranchRead {
		p.postBaseChecks(ctx, sl, snap, res)
	}
}

// baseRed reports the base results of the head's failing required checks to the tracker, which raises the base-red
// ask once per base head and check.
func (p Poller) baseRed(ctx context.Context, sl flow.Slice, snap *Snapshot, res *PollResult) {
	if snap == nil || snap.State != PROpen || !sl.MatchesPR(snap.Repo, snap.Number) || sl.PR.HeadSHA != snap.HeadSHA {
		return
	}
	switch snap.BaseHold {
	case baseHoldUnread:
		return
	case baseHoldWait:
		since, seen := sl.BaseWaitSince(snap.HeadSHA, snap.BaseBranchHead, snap.BaseBranchChecks)
		if !seen {
			p.postBaseChecks(ctx, sl, snap, res)
		}
		if !seen || p.now().Sub(since) < flow.BaseWaitGrace {
			res.Notes = append(res.Notes, fmt.Sprintf("%s: failing required checks at %s are still running on the base branch at %s; no re-run, no rework yet",
				sl.ID, short(snap.HeadSHA), short(snap.BaseBranchHead)))
			return
		}
		ref := FormatPRRef(snap.Repo, snap.Number)
		if !slices.Contains(res.BaseChecksStalled, ref) {
			res.BaseChecksStalled = append(res.BaseChecksStalled, ref)
			res.Notes = append(res.Notes, fmt.Sprintf("%s: base-branch results for %s at %s still running past the %s grace; failing required checks at %s held: no re-run, no rework",
				sl.ID, ref, short(snap.BaseBranchHead), flow.BaseWaitGrace, short(snap.HeadSHA)))
		}
		if !sl.BaseRedHeld(snap.HeadSHA) || !sl.BaseRed.Waiting || sl.BaseRed.BaseSHA != snap.BaseBranchHead || baseHeldGrew(sl.BaseRed, snap.BaseBranchChecks) {
			p.postBaseChecks(ctx, sl, snap, res)
		}
	case baseHoldRed:
		if sl.BaseWait != nil || !sl.BaseRedHeld(snap.HeadSHA) || sl.BaseRed.Waiting || sl.BaseRed.BaseSHA != snap.BaseBranchHead || baseHeldGrew(sl.BaseRed, snap.BaseBranchChecks) {
			p.postBaseChecks(ctx, sl, snap, res)
		}
		res.Notes = append(res.Notes, fmt.Sprintf("%s: failing required checks at %s are also red on the base branch at %s; no re-run, no rework",
			sl.ID, short(snap.HeadSHA), short(snap.BaseBranchHead)))
	}
}

func baseHeldGrew(held *flow.BaseRed, checks []flow.BaseCheck) bool {
	_, names, err := flow.ClassifyBaseChecks(checks)
	return err == nil && slices.ContainsFunc(names, func(name string) bool { return !slices.Contains(held.Checks, name) })
}

func (p Poller) postBaseChecks(ctx context.Context, sl flow.Slice, snap *Snapshot, res *PollResult) {
	var states []string
	for _, check := range snap.BaseBranchChecks {
		states = append(states, check.Name+"="+check.State)
	}
	req := api.GitHubRequest{SliceID: sl.ID, Repo: snap.Repo, Number: snap.Number, HeadSHA: snap.HeadSHA, BaseSHA: snap.BaseBranchHead,
		BaseChecks: slices.Clone(snap.BaseBranchChecks)}
	action := Action{Event: "base-checks", RequestID: fmt.Sprintf("github:%s:%s#%d:base-checks:%s:%s:v%d:%s", sl.ID, snap.Repo, snap.Number,
		snap.HeadSHA, snap.BaseBranchHead, sl.Version, strings.Join(states, ",")), Request: req}
	var out flow.Result
	if p.postMergeAction(ctx, action, &out, res) {
		res.Recorded = append(res.Recorded, action)
	}
}
