package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/githubapp"
)

const AttemptGrace = 15 * time.Minute

func (snap *Snapshot) unknown() bool {
	return snap.Mergeable == "UNKNOWN" || snap.MergeState == "UNKNOWN"
}
func (snap *Snapshot) conflicting() bool { return snap.Mergeable == "CONFLICTING" }
func (snap *Snapshot) behind() bool {
	return snap.Mergeable == "MERGEABLE" && snap.MergeState == "BEHIND"
}

func (snap *Snapshot) reviewBlocker(approvers []string) string {
	approved := false
	for _, review := range latestVerdicts(snap.Reviews, approvers) {
		switch review.State {
		case ReviewChangesRequested:
			return "no longer ready: changes requested by " + review.Author
		case ReviewApproved:
			approved = approved || review.CommitSHA == snap.HeadSHA
		}
	}
	if !approved {
		return "no longer ready: no approving review on the head"
	}
	return ""
}

func (snap *Snapshot) readyToMerge(approvers []string) bool {
	return snap.mergeReadiness(approvers).Readiness == ReadinessReady
}

func (snap *Snapshot) mergeReadiness(approvers []string) HumanReviewResult {
	switch {
	case snap.State == PRMerged:
		return reviewNotReady("PR merged")
	case snap.State == PRClosed:
		return reviewNotReady("PR closed without merging")
	case snap.State != PROpen:
		return reviewNotReady("no longer ready: PR is not open")
	case snap.Draft || snap.MergeState == "DRAFT":
		return reviewNotReady("no longer ready: PR is a draft")
	case snap.conflicting() || snap.MergeState == "DIRTY":
		return reviewNotReady("no longer ready: merge conflict")
	case snap.MergeState == "BEHIND":
		return reviewNotReady("no longer ready: behind its base")
	case len(snap.ApprovalWaiting) > 0:
		return reviewNotReady("no longer ready: waiting on approval checks: " + strings.Join(snap.ApprovalWaiting, ", "))
	case snap.MergeState == "BLOCKED":
		return reviewNotReady("no longer ready: GitHub blocks the merge")
	case snap.HeadChecks == ChecksFailure:
		return reviewNotReady("no longer ready: checks failed")
	case snap.HeadChecks != ChecksSuccess:
		return reviewNotReady("no longer ready: checks are not green")
	case snap.ReviewsIncomplete:
		return HumanReviewResult{ReadinessUnknown, "review list incomplete"}
	}
	if blocker := snap.reviewBlocker(approvers); blocker != "" {
		return reviewNotReady(blocker)
	}
	if snap.ReviewDecisionUnknown {
		return HumanReviewResult{ReadinessUnknown, "GitHub review decision unavailable"}
	}
	if snap.ReviewDecision != "" && snap.ReviewDecision != "APPROVED" {
		return reviewNotReady("no longer ready: GitHub review decision is " + snap.ReviewDecision)
	}
	if snap.unknown() {
		return HumanReviewResult{ReadinessUnknown, "GitHub is still computing mergeability"}
	}
	if snap.Mergeable != "MERGEABLE" {
		return reviewNotReady("no longer ready: PR is not mergeable")
	}
	switch snap.MergeState {
	case "CLEAN", "HAS_HOOKS", "UNSTABLE":
		return HumanReviewResult{Readiness: ReadinessReady}
	default:
		return reviewNotReady("no longer ready: merge state unavailable")
	}
}

type MergeSource interface {
	UpdateBranch(context.Context, string, int, string) (UpdateOutcome, error)
	BaseHead(context.Context, string, int) (string, error)
	BaseWorkflowChanges(context.Context, string, string, string) (changed, complete bool, err error)
	RerunFailedChecks(context.Context, string, string, RerunScope) error
}

type UpdateOutcome struct {
	Status  string
	Message string
}

// Live GitHub branch-update 403 wording is unverified; gh does not expose rate-limit headers here.
var (
	updateHTTPStatus = regexp.MustCompile(`(?m)\(HTTP (403|422)\)[ \t]*$`)
	updateRateLimit  = regexp.MustCompile(`(?i)rate limit`)
)

func (g GH) UpdateBranch(ctx context.Context, repo string, number int, head string) (UpdateOutcome, error) {
	if !ValidRepo(repo) || number <= 0 || !mergeHeadSHA.MatchString(head) {
		return UpdateOutcome{}, errors.New("invalid GitHub repository, PR number or recorded head SHA")
	}
	_, err := g.call(ctx, repo, "api", "-X", "PUT", fmt.Sprintf("repos/%s/pulls/%d/update-branch", repo, number), "-f", "expected_head_sha="+head)
	if err == nil {
		return UpdateOutcome{Status: "accepted"}, nil
	}
	message := err.Error()
	status := "unknown"
	if match := updateHTTPStatus.FindStringSubmatch(message); match != nil {
		switch {
		case match[1] == "422":
			status = "refused"
		case !updateRateLimit.MatchString(message):
			status = "forbidden"
		}
	}
	return UpdateOutcome{Status: status, Message: message}, nil
}

func (g GH) BaseHead(ctx context.Context, repo string, number int) (string, error) {
	if !ValidRepo(repo) || number <= 0 {
		return "", errors.New("invalid GitHub repository or PR number")
	}
	data, err := g.call(ctx, repo, "api", fmt.Sprintf("repos/%s/pulls/%d", repo, number))
	if err != nil {
		return "", err
	}
	var pr struct {
		Base struct {
			Ref string `json:"ref"`
		} `json:"base"`
	}
	if err := json.Unmarshal(data, &pr); err != nil {
		return "", fmt.Errorf("decode GitHub PR base ref: %w", err)
	}
	if strings.ContainsFunc(pr.Base.Ref, func(char rune) bool {
		return unicode.IsSpace(char) || unicode.IsControl(char)
	}) {
		return "", errors.New("invalid GitHub PR base ref")
	}
	for segment := range strings.SplitSeq(pr.Base.Ref, "/") {
		if segment == "" || segment == "." || segment == ".." {
			return "", errors.New("invalid GitHub PR base ref")
		}
	}
	data, err = g.call(ctx, repo, "api", fmt.Sprintf("repos/%s/git/ref/heads/%s", repo, escapePath(pr.Base.Ref)))
	if err != nil {
		return "", err
	}
	var ref struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := json.Unmarshal(data, &ref); err != nil {
		return "", fmt.Errorf("decode GitHub base ref: %w", err)
	}
	head := strings.TrimSpace(ref.Object.SHA)
	if !mergeHeadSHA.MatchString(head) {
		return "", errors.New("invalid GitHub base head SHA")
	}
	return head, nil
}

func (g GH) BaseWorkflowChanges(ctx context.Context, repo, head, base string) (bool, bool, error) {
	if !ValidRepo(repo) || !mergeHeadSHA.MatchString(head) || !mergeHeadSHA.MatchString(base) {
		return false, false, errors.New("invalid GitHub repository, head or base SHA")
	}
	data, err := g.call(ctx, repo, "api", fmt.Sprintf("repos/%s/compare/%s...%s", repo, head, base))
	if err != nil {
		return false, false, err
	}
	type changedFile struct {
		Filename         string `json:"filename"`
		PreviousFilename string `json:"previous_filename"`
	}
	var response struct {
		Files []changedFile `json:"files"`
	}
	if err := json.Unmarshal(data, &response); err != nil {
		return false, false, err
	}
	changed := slices.ContainsFunc(response.Files, func(file changedFile) bool {
		return strings.HasPrefix(file.Filename, ".github/workflows/") || strings.HasPrefix(file.PreviousFilename, ".github/workflows/")
	})
	return changed, response.Files != nil && len(response.Files) < 300, nil
}

func (g GH) RerunFailedChecks(ctx context.Context, repo, head string, scope RerunScope) error {
	data, err := g.call(ctx, repo, "api", "-X", "GET", "repos/"+repo+"/actions/runs", "-f", "head_sha="+head, "-f", "per_page=100")
	if err != nil {
		return err
	}
	var response struct {
		Runs []struct {
			ID         int64  `json:"id"`
			Status     string `json:"status"`
			Conclusion string `json:"conclusion"`
			Attempt    int    `json:"run_attempt"`
		} `json:"workflow_runs"`
		Total int `json:"total_count"`
	}
	if err := json.Unmarshal(data, &response); err != nil {
		return err
	}
	if response.Total > len(response.Runs) {
		return errors.New("incomplete GitHub Actions run list")
	}
	found, inFlight := false, false
	for _, run := range response.Runs {
		if scope.Scoped && !slices.Contains(scope.Runs, run.ID) {
			continue
		}
		if run.Status != "completed" {
			inFlight = inFlight || (scope.Scoped && run.Attempt > 1)
			continue
		}
		if run.Conclusion == "success" || run.Conclusion == "neutral" || run.Conclusion == "skipped" {
			continue
		}
		found = true
		if _, err := g.call(ctx, repo, "api", "-X", "POST", fmt.Sprintf("repos/%s/actions/runs/%d/rerun-failed-jobs", repo, run.ID)); err != nil {
			return err
		}
	}
	if !found && inFlight {
		return nil
	}
	if !found {
		if scope.Scoped {
			return fmt.Errorf("no failed GitHub Actions run of a required check on %s to re-run", head)
		}
		return fmt.Errorf("no failed GitHub Actions run on %s to re-run", head)
	}
	return nil
}

type Step struct {
	Kind        string
	Reason      string
	Detail      string
	RecordRerun bool
	Running     bool
	Base        string
	Attempt     int
}

// MergeStep decides the next merge-time action for a slice. A rework or branch-update push waits until the required
// checks at the head are terminal, unless every failing one is already known to need a code change; when the required
// set cannot be read it is held as "settle-unread".
func MergeStep(sl flow.Slice, snap *Snapshot, settings flow.MergeSettings, now time.Time, base func() string) Step {
	step := mergeStep(sl, snap, settings, now, base)
	if step.Kind != "rework" && step.Kind != "update" {
		return step
	}
	switch verdict, detail := snap.settle(sl); verdict {
	case flow.SettleWait:
		return Step{Kind: "wait", Detail: "push held at " + short(snap.HeadSHA) + ": " + detail, Running: snap.settleRunning(verdict)}
	case flow.SettleUnread:
		return Step{Kind: "settle-unread", Detail: detail}
	}
	return step
}

func mergeStep(sl flow.Slice, snap *Snapshot, settings flow.MergeSettings, now time.Time, base func() string) Step {
	if snap == nil || snap.State != PROpen || snap.Draft || snap.unknown() || (snap.conflicting() && settings.OnConflict == "rework") || sl.PR == nil || sl.PR.HeadSHA != snap.HeadSHA || sl.PR.Repo != snap.Repo || sl.PR.Number != snap.Number {
		return Step{}
	}
	if sl.Status != flow.SlicePROpen && sl.Status != flow.SliceInReview && sl.Status != flow.SliceApproved {
		return Step{}
	}
	if snap.HeadChecks == ChecksFailure && snap.BaseHold != "" && sl.Status != flow.SliceApproved && snap.rerunsFirst(sl, settings) {
		return Step{}
	}
	if sl.Status == flow.SliceApproved && snap.HeadChecks == ChecksFailure {
		if snap.BaseHold != "" {
			return Step{}
		}
		if settings.OnRedAfterApproval != "rerun_then_rework" {
			return Step{}
		}
		attempt := sl.ChecksRerun
		if attempt == nil || attempt.HeadSHA != snap.HeadSHA {
			if detail := snap.incompleteReport(); detail != "" {
				return Step{Kind: "incomplete", Detail: detail}
			}
			if decision := snap.rerunDecision(); decision.Kind == flow.RerunDecisionNotCapable {
				return Step{Kind: "rework", Reason: flow.ResumeChecksFailedAfterApproval, Detail: decision.Reason, RecordRerun: true}
			}
			return Step{Kind: "rerun"}
		}
		if snap.FailedAt.After(attempt.FailedAt) {
			return Step{Kind: "rework", Reason: flow.ResumeChecksFailedAfterApproval, Detail: "failed again after re-run"}
		}
		if now.Sub(attempt.At) >= AttemptGrace {
			return Step{Kind: "rework", Reason: flow.ResumeChecksFailedAfterApproval, Detail: "re-run reported no new result within 15m"}
		}
		return Step{Kind: "wait", Detail: "waiting for re-run result"}
	}
	if sl.Status != flow.SliceApproved && snap.HeadChecks == ChecksFailure && snap.rerunsFirst(sl, settings) {
		return beforeApprovalRedStep(sl, snap, now)
	}
	if snap.behind() && settings.OnBehind == "update" {
		if settings.UpdateBehind == "approved" && sl.Status != flow.SliceApproved {
			return Step{}
		}
		observedBase := base()
		attempt := sl.BranchUpdate
		if !attempt.MatchesUpdate(snap.HeadSHA, observedBase) {
			return Step{Kind: "update", Base: observedBase, Attempt: sl.BranchUpdates + 1}
		}
		if attempt.Refused {
			return Step{Kind: "wait", Detail: updateRefusal(attempt.HeadSHA, attempt.BaseSHA, attempt.Detail)}
		}
		if attempt.Resolved {
			return Step{Kind: "wait", Detail: "branch update already failed at this head; waiting for a new head or base"}
		}
		if now.Sub(attempt.At) >= AttemptGrace {
			return Step{Kind: "rework", Reason: flow.ResumeBranchUpdateFailed, Base: attempt.BaseSHA, Attempt: attempt.Seq, Detail: "the head did not move within 15m of the branch-update request"}
		}
		return Step{Kind: "wait", Detail: "waiting for branch update"}
	}
	return Step{}
}

func beforeApprovalRedStep(sl flow.Slice, snap *Snapshot, now time.Time) Step {
	if !snap.ChecksRead {
		return Step{Kind: "unread", Detail: "required checks or re-run capability could not be read"}
	}
	if attempt := sl.ChecksRerun; attempt != nil && attempt.HeadSHA == snap.HeadSHA {
		if snap.FailedAt.After(attempt.FailedAt) {
			return Step{Kind: "rework", Reason: flow.ResumeChecksFailed, Detail: "failed again after re-run"}
		}
		if now.Sub(attempt.At) >= AttemptGrace {
			return Step{Kind: "rework", Reason: flow.ResumeChecksFailed, Detail: "re-run reported no new result within 15m"}
		}
		return Step{Kind: "wait", Detail: "waiting for re-run result"}
	}
	if detail := snap.incompleteReport(); detail != "" {
		return Step{Kind: "incomplete", Detail: detail}
	}
	if decision := snap.rerunDecision(); decision.Kind == flow.RerunDecisionNotCapable {
		return Step{Kind: "rework", Reason: flow.ResumeChecksFailed, Detail: decision.Reason}
	}
	if snap.actionsRunMissing() {
		return Step{Kind: "rework", Reason: flow.ResumeChecksFailed, Detail: "re-run not possible: no required GitHub Actions run"}
	}
	return Step{Kind: "rerun"}
}

// rerunsFirst reports whether a failing head before approval is re-run once before rework: when the workstream asks
// for it, or when every failing required check matches one of the repository's failure-signature rules.
func (snap *Snapshot) rerunsFirst(sl flow.Slice, settings flow.MergeSettings) bool {
	if settings.RerunsBeforeApproval() {
		return true
	}
	if attempt := sl.ChecksRerun; attempt != nil && attempt.HeadSHA == snap.HeadSHA && attempt.Signatures {
		return true
	}
	return !snap.Draft && len(flow.SignatureRules(snap.CheckReports)) > 0
}

func mergeDetail(text string) string {
	text = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, githubapp.Redact(text))
	if len(text) > 500 {
		text = text[:500]
		for !utf8.ValidString(text) {
			text = text[:len(text)-1]
		}
	}
	return text
}

func (p Poller) mergeEffects(ctx context.Context, sl flow.Slice, snap *Snapshot, settings flow.MergeSettings, res *PollResult, reads ...*ActivityRead) {
	now := time.Now()
	if p.Now != nil {
		now = p.Now()
	}
	step := MergeStep(sl, snap, settings, now, func() string { return p.observedBase(ctx, sl, snap, res) })
	if settings.UpdateBehind == "approved" && step.Kind == "update" && sl.Status == flow.SliceApproved {
		read := &ActivityRead{}
		if len(reads) > 0 {
			read = reads[0]
		}
		f := p.feedback(ctx, sl, snap, read, res)
		if !f.Known || f.pending() || f.Command != nil || sl.KeptApprovalHead != "" || (sl.TriageAsk != nil && !sl.TriageAsk.Closed) {
			res.Notes = append(res.Notes, sl.ID+": branch-update deferred: pending or incomplete review feedback")
			return
		}
	}
	if step.Kind == "" {
		return
	}
	if step.Kind == "wait" {
		if step.Running {
			res.holdRunning(snap)
		}
		res.Notes = append(res.Notes, sl.ID+": "+step.Detail)
		return
	}
	if step.Kind == "unread" {
		ref := FormatPRRef(snap.Repo, snap.Number)
		if !slices.Contains(res.RequiredChecksUnavailable, ref) {
			res.RequiredChecksUnavailable = append(res.RequiredChecksUnavailable, ref)
		}
		res.Notes = append(res.Notes, fmt.Sprintf("%s: failing checks before approval held at %s: %s; no re-run, no rework", sl.ID, short(snap.HeadSHA), step.Detail))
		return
	}
	if step.Kind == "incomplete" {
		res.Notes = append(res.Notes, fmt.Sprintf("%s: failing required checks held at %s: incomplete check report: %s; no re-run, no rework", sl.ID, short(snap.HeadSHA), step.Detail))
		return
	}
	if step.Kind == "settle-unread" {
		ref := FormatPRRef(snap.Repo, snap.Number)
		if !slices.Contains(res.RequiredChecksUnavailable, ref) {
			res.RequiredChecksUnavailable = append(res.RequiredChecksUnavailable, ref)
		}
		res.Notes = append(res.Notes, fmt.Sprintf("%s: rework or branch-update push held at %s: %s; no push", sl.ID, short(snap.HeadSHA), step.Detail))
		return
	}
	current, ok := p.preflight(ctx, sl, res)
	if !ok {
		return
	}
	for _, ws := range res.round.board.Workstreams {
		if ws.Name == current.Workstream {
			settings = ws.Merge.Normalized()
			break
		}
	}
	next := MergeStep(current, snap, settings, now, func() string { return p.observedBase(ctx, current, snap, res) })
	if step != next {
		return
	}
	if settings.UpdateBehind == "approved" && step.Kind == "update" && (current.KeptApprovalHead != "" || (current.TriageAsk != nil && !current.TriageAsk.Closed)) {
		res.Notes = append(res.Notes, current.ID+": branch-update deferred: review triage pending")
		return
	}
	sl = current
	base := api.GitHubRequest{SliceID: sl.ID, Repo: snap.Repo, Number: snap.Number, HeadSHA: snap.HeadSHA}
	prefix := fmt.Sprintf("github:%s:%s#%d:", sl.ID, snap.Repo, snap.Number)
	intentRecorded := false
	readCurrent := func() (flow.Slice, bool) {
		current, _, err := p.freshSlice(ctx, res, sl.ID)
		if err != nil {
			res.Errors = append(res.Errors, err.Error())
			return sl, intentRecorded && res.round.stale
		}
		if !sameRecordedPR(sl, current) || sl.Status != current.Status {
			res.Notes = append(res.Notes, sl.ID+": slice changed before action; deferred")
			return current, false
		}
		return current, true
	}
	rework := func(reason, detail string, permission bool) {
		current, ok := readCurrent()
		if !ok {
			return
		}
		if !res.round.stale && reason == flow.ResumeBranchUpdateFailed && step.Attempt > 0 && (current.BranchUpdate == nil || current.BranchUpdate.Seq != step.Attempt || !current.BranchUpdate.MatchesUpdate(snap.HeadSHA, step.Base)) {
			return
		}

		if reason == flow.ResumeChecksFailed {
			req := base
			req.Detail = mergeDetail(detail)
			req.Failing = snap.failingReport()
			action := Action{Event: "checks", RequestID: prefix + fmt.Sprintf("checks:%s:%s:v%d", snap.HeadSHA, ChecksFailure, current.Version), Request: req}
			var out flow.Result
			if p.postMergeAction(ctx, action, &out, res) {
				res.Recorded = append(res.Recorded, action)
			}
			return
		}
		req := base
		req.Reason, req.Detail = reason, mergeDetail(detail)
		if reason == flow.ResumeChecksFailedAfterApproval {
			req.Failing = snap.failingReport()
		}
		fact := reworkFact(sl, reason, snap.HeadSHA)
		if reason == flow.ResumeBranchUpdateFailed {
			req.BaseSHA, req.Attempt, req.Permission = step.Base, step.Attempt, permission
			req.TimedOut = step.Kind == "rework"
			fact += updateAttemptSuffix(step.Base, step.Attempt)
		}
		action := Action{Event: "pr-rework", RequestID: prefix + fact, Request: req}
		var out flow.Result
		if !p.postMergeAction(ctx, action, &out, res) {
			return
		}
		for _, event := range out.Events {
			switch event.Type {
			case flow.EvBranchUpdateRefused:
				action.Event = "branch-update-refused"
			case flow.EvPRReworkRequested:
			default:
				continue
			}
			res.Recorded = append(res.Recorded, action)
			break
		}
	}
	if step.Kind == "rework" && !step.RecordRerun {
		rework(step.Reason, step.Detail, false)
		return
	}
	event, reason := "branch-update", flow.ResumeBranchUpdateFailed
	kind := step.Kind
	if step.RecordRerun {
		kind = "rerun"
	}
	if kind == "rerun" {
		event, reason = "checks-rerun", flow.ResumeChecksFailedAfterApproval
		if sl.Status != flow.SliceApproved {
			reason = flow.ResumeChecksFailed
		}
		// Record all-check timing so a later round in either mode needs a newer failure.
		base.FailedAt = snap.rerunBaseline()
		if sl.Status != flow.SliceApproved && !settings.RerunsBeforeApproval() {
			base.Signatures = flow.SignatureRules(snap.CheckReports)
		}
	}
	action := Action{Event: event, RequestID: prefix + kind + ":" + snap.HeadSHA, Request: base}
	if kind == "rerun" {
		action.Request.Runs = snap.RerunScope.Runs
	}
	if kind == "update" {
		action.Request.BaseSHA, action.Request.Attempt = step.Base, step.Attempt
		action.RequestID += updateAttemptSuffix(step.Base, step.Attempt)
	}
	var out flow.Result
	if !p.postMergeAction(ctx, action, &out, res) {
		return
	}
	res.Recorded = append(res.Recorded, action)
	intentRecorded = true
	current, ok = readCurrent()
	if !ok {
		return
	}
	if !res.round.stale {
		if kind == "update" {
			if current.BranchUpdate == nil || !current.BranchUpdate.MatchesUpdate(snap.HeadSHA, step.Base) || current.BranchUpdate.Seq != step.Attempt || current.BranchUpdate.Resolved || current.BranchUpdate.Refused {
				return
			}
		} else if current.ChecksRerun == nil || current.ChecksRerun.HeadSHA != snap.HeadSHA || !current.ChecksRerun.FailedAt.Equal(base.FailedAt) {
			return
		}
	}
	var err error
	switch {
	case step.RecordRerun:
		err = errors.New(step.Detail)
	case step.Kind == "update" && p.Merges == nil:
		err = errors.New("GitHub merge actions unavailable")
	case step.Kind == "update":
		outcome, updateErr := p.Merges.UpdateBranch(ctx, snap.Repo, snap.Number, snap.HeadSHA)
		if updateErr != nil {
			err = updateErr
			break
		}
		switch outcome.Status {
		case "accepted":
		case "refused":
			rework(reason, "GitHub refused the branch update: "+outcome.Message, false)
		case "forbidden":
			rework(reason, p.permissionDetail(ctx, snap, step.Base, outcome.Message), true)
		default:
			res.Notes = append(res.Notes, fmt.Sprintf("%s: branch update outcome unknown at %s: %s; will recover after 15m if the head does not move", sl.ID, short(snap.HeadSHA), mergeDetail(outcome.Message)))
		}
	default:
		err = p.rerunChecks(ctx, snap)
	}
	if err != nil {
		rework(reason, err.Error(), false)
	}
}

func (p Poller) postMergeAction(ctx context.Context, action Action, out *flow.Result, res *PollResult) bool {
	return p.postMergeActionTo(ctx, "/v1/github/"+action.Event, action, action.Request, out, res)
}

func (p Poller) postMergeActionTo(ctx context.Context, path string, action Action, body any, out *flow.Result, res *PollResult) bool {
	ok, _ := p.postMergeActionConflict(ctx, path, action, body, out, res)
	return ok
}

// postMergeActionConflict is postMergeActionTo that also reports whether the tracker refused the action with a
// conflict, which it does not count as an error.
func (p Poller) postMergeActionConflict(ctx context.Context, path string, action Action, body any, out *flow.Result, res *PollResult) (bool, bool) {
	if err := p.trackerPost(ctx, path, action.RequestID, body, out, res); err != nil {
		var refusal *flow.Error
		var status *api.StatusError
		if (errors.As(err, &refusal) && refusal.Code == flow.CodeConflict) || (errors.As(err, &status) && status.Code == http.StatusConflict) {
			return false, true
		}
		res.Errors = append(res.Errors, action.Request.SliceID+" "+action.Event+": "+err.Error())
		return false, false
	}
	return !out.Duplicate && len(out.Events) > 0, false
}

func updateAttemptSuffix(base string, attempt int) string {
	if attempt == 0 {
		return ""
	}
	if base == "" {
		return fmt.Sprintf(":%d", attempt)
	}
	return fmt.Sprintf(":%s:%d", base, attempt)
}

func updateRefusal(head, base, detail string) string {
	if base == "" {
		return fmt.Sprintf("branch update refused at %s (base unavailable): %s; not queuing rework without a base", short(head), detail)
	}
	return fmt.Sprintf("branch update refused at %s (base %s): %s; not reworking again at this base", short(head), short(base), detail)
}

func (p Poller) observedBase(ctx context.Context, sl flow.Slice, snap *Snapshot, res *PollResult) string {
	if p.Merges == nil {
		return ""
	}
	key := FormatPRRef(snap.Repo, snap.Number)
	if base, ok := res.baseHeads[key]; ok {
		return base
	}
	base, err := p.Merges.BaseHead(ctx, snap.Repo, snap.Number)
	if err != nil {
		base = ""
		res.Notes = append(res.Notes, fmt.Sprintf("%s: base head unavailable for %s; branch update keyed on head only: %s", sl.ID, key, mergeDetail(err.Error())))
	}
	res.baseHeads[key] = base
	return base
}

func (p Poller) permissionDetail(ctx context.Context, snap *Snapshot, base, message string) string {
	detail := "GitHub returned 403 for the branch update. Updating a branch is documented to need Contents: write"
	var changed, complete bool
	if base != "" {
		var err error
		changed, complete, err = p.Merges.BaseWorkflowChanges(ctx, snap.Repo, snap.HeadSHA, base)
		complete = complete && err == nil
	}
	switch {
	case !complete:
		detail += "; Metronome could not check whether the base changed workflow files, which would also need Workflows: write"
	case changed:
		detail += " and Workflows: write, because the base changed .github/workflows/ files"
	}
	return detail + ". GitHub: " + message
}

func reworkFact(sl flow.Slice, reason, head string) string {
	fact := "rework:" + reason + ":" + head
	switch reason {
	case flow.ResumeChecksFailedAfterApproval, flow.ResumeConflictsWithBase, flow.ResumeBehindBase:
		fact += fmt.Sprintf(":v%d", sl.Version)
	}
	return fact
}
