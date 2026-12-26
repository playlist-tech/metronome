package flow

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	EvDeployStarted    = "deploy_started"
	EvDeployClaimed    = "deploy_claimed"
	EvDeployReported   = "deploy_reported"
	EvDeployRecorded   = "deploy_recorded"
	EvDeployFixForward = "deploy_fix_forward"
	EvDeployRevert     = "deploy_revert"

	EvDeployRunAgainAccepted = "deploy_run_again_accepted"

	EvItemRolloutUpdated = "item_rollout_updated"

	StageMoving         = "moving"
	StageQueued         = "queued"
	StageWaiting        = "waiting"
	StageNeedsPerson    = "needs-person"
	StageFailed         = "failed"
	StageDone           = "done"
	maxDeployEvidence   = 10
	maxDeployFollowUps  = 5
	maxDeployWake       = 30 * 24 * time.Hour
	minDeployWake       = time.Minute
	deployWatcherActor  = "deploy watcher"
	deployQueuedLine    = "Merged · waiting for a deploy watcher"
	deployStalledLine   = "The deploy watcher stopped without a verdict"
	deployResumeStalls  = 2
	deployFollowUpScope = "deploy"
	maxRolloutAudiences = 20

	DefaultDeployRetryLimit = 2
	maxDeployRetryLimit     = 20
)

// StageStatus is the one status vocabulary the board shows for Deploy and Release cards.
type StageStatus struct {
	State string `json:"state"`
	Line  string `json:"line"`
	By    string `json:"by,omitempty"`
	Link  string `json:"link,omitempty"`
}

// RolloutPlan describes how a change is exposed to customers after it is deployed.
type RolloutPlan struct {
	Flag        string   `json:"flag,omitempty"`
	Audiences   []string `json:"audiences,omitempty"`
	Variations  []string `json:"variations,omitempty"`
	HealthCheck string   `json:"health_check,omitempty"`
	Observation string   `json:"observation,omitempty"`
	Rollback    string   `json:"rollback,omitempty"`
}

// WakeCondition says when a waiting deploy becomes claimable again: at a time, or after a delay from the report.
type WakeCondition struct {
	At    time.Time `json:"at,omitzero"`
	After string    `json:"after,omitempty"`
}

type itemRolloutUpdated struct {
	ItemID  string       `json:"item_id"`
	Rollout *RolloutPlan `json:"rollout,omitempty"`
}

type DeployFollowUp struct {
	Title  string `json:"title"`
	Intent string `json:"intent,omitempty"`
}

// DeployResult is what an adapter returns for the build a deploy run carried.
type DeployResult struct {
	Verdict   AdapterVerdict   `json:"verdict"`
	Summary   string           `json:"summary,omitempty"`
	Build     string           `json:"build,omitempty"`
	Link      string           `json:"link,omitempty"`
	Evidence  []string         `json:"evidence,omitempty"`
	Ask       string           `json:"ask,omitempty"`
	FollowUps []DeployFollowUp `json:"follow_ups,omitempty"`
	Wake      *WakeCondition   `json:"wake,omitempty"`
	// Recommend is shown to the owner on the failed-deploy ask; the engine acts on it only through
	// release.deploy_auto_run_again.
	Recommend       string `json:"recommend,omitempty"`
	RecommendReason string `json:"recommend_reason,omitempty"`
}

var DeployRecommendations = []string{DeployChoiceRunAgain, DeployChoiceFixForward, DeployChoiceRevert, DeployChoiceDeployDone}

func deployLineText(text string) bool {
	return utf8.ValidString(text) && !strings.ContainsFunc(text, func(char rune) bool { return unicode.IsControl(char) || char == '\u2028' || char == '\u2029' })
}

func checkDeployText(name, text string, limit int) error {
	if len(text) > limit || !deployLineText(text) {
		return fail(CodeInvalid, "deploy %s must be single-line text without control characters of at most %d bytes", name, limit)
	}
	if HoldsRunToken(text) {
		return fail(CodeInvalid, "deploy %s must not contain a run credential", name)
	}
	return nil
}

func checkDeployLink(name, link string) error {
	return checkEvidenceLink("deploy "+name, link)
}

func checkSignoffLink(link string) error {
	return checkEvidenceLink("sign-off link", link)
}

func checkEvidenceLink(name, link string) error {
	if link == "" {
		return nil
	}
	if len(link) > 500 || !deployLineText(link) || HoldsRunToken(link) {
		return fail(CodeInvalid, "%s must be an absolute HTTP(S) URL without credentials of at most 500 bytes", name)
	}
	parsed, err := url.Parse(link)
	if err != nil || parsed.Hostname() == "" || parsed.User != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") {
		return fail(CodeInvalid, "%s must be an absolute HTTP(S) URL without credentials", name)
	}
	return nil
}

func (r DeployResult) Validate() error {
	for _, field := range []struct {
		name, text string
		limit      int
	}{{"summary", r.Summary, 500}, {"build", r.Build, 200}, {"ask", r.Ask, 500}, {"recommend reason", r.RecommendReason, 500}} {
		if err := checkDeployText(field.name, field.text, field.limit); err != nil {
			return err
		}
	}
	if err := checkDeployLink("link", r.Link); err != nil {
		return err
	}
	if len(r.Evidence) > maxDeployEvidence {
		return fail(CodeInvalid, "deploy evidence holds at most %d links", maxDeployEvidence)
	}
	for _, link := range r.Evidence {
		if link == "" {
			return fail(CodeInvalid, "deploy evidence links must not be empty")
		}
		if err := checkDeployLink("evidence", link); err != nil {
			return err
		}
	}
	if len(r.FollowUps) > maxDeployFollowUps {
		return fail(CodeInvalid, "a deploy result holds at most %d follow-up items", maxDeployFollowUps)
	}
	for _, followUp := range r.FollowUps {
		if strings.TrimSpace(followUp.Title) == "" {
			return fail(CodeInvalid, "a deploy follow-up needs a title")
		}
		if err := checkDeployText("follow-up title", followUp.Title, 200); err != nil {
			return err
		}
		if err := checkDeployText("follow-up intent", followUp.Intent, 500); err != nil {
			return err
		}
	}
	switch r.Verdict {
	case VerdictDone:
		if strings.TrimSpace(r.Summary) == "" || len(r.Evidence) == 0 {
			return fail(CodeInvalid, "a done verdict needs a summary and at least one evidence link")
		}
	case VerdictFailed:
		if strings.TrimSpace(r.Summary) == "" {
			return fail(CodeInvalid, "a failed verdict needs a summary naming what failed")
		}
	case VerdictNeedsPerson:
		if strings.TrimSpace(r.Ask) == "" {
			return fail(CodeInvalid, "a needs_person verdict needs an ask for the owner")
		}
	case VerdictWaiting:
		if err := checkWake(r.Wake, "a waiting verdict"); err != nil {
			return err
		}
		if r.Ask != "" || len(r.FollowUps) > 0 {
			return fail(CodeInvalid, "a waiting verdict carries no ask or follow-up items")
		}
	default:
		return fail(CodeInvalid, "deploy verdict must be done, failed, needs_person or waiting")
	}
	if r.Verdict == VerdictDone && r.Ask != "" {
		return fail(CodeInvalid, "a done verdict carries no ask")
	}
	if r.Wake != nil && r.Verdict != VerdictWaiting {
		return fail(CodeInvalid, "only a waiting verdict carries a wake condition")
	}
	return r.validateRecommend()
}

func (r DeployResult) validateRecommend() error {
	if r.Recommend == "" {
		if r.RecommendReason != "" {
			return fail(CodeInvalid, "a deploy recommend_reason needs a recommend")
		}
		return nil
	}
	if !slices.Contains(DeployRecommendations, r.Recommend) {
		return fail(CodeInvalid, "deploy recommend must be %s", strings.Join(DeployRecommendations, ", "))
	}
	if r.Verdict != VerdictFailed {
		return fail(CodeInvalid, "only a failed verdict carries a recommendation")
	}
	if strings.TrimSpace(r.RecommendReason) == "" {
		return fail(CodeInvalid, "a deploy recommendation needs a recommend_reason")
	}
	return nil
}

func checkWake(w *WakeCondition, subject string) error {
	if w == nil || (w.At.IsZero()) == (w.After == "") {
		return fail(CodeInvalid, "%s needs a wake condition with exactly one of at and after", subject)
	}
	if w.After != "" {
		delay, err := time.ParseDuration(w.After)
		if err != nil {
			return fail(CodeInvalid, "wake after must be a duration such as 30m")
		}
		if delay < minDeployWake || delay > maxDeployWake {
			return fail(CodeInvalid, "a wake condition must fall between 1 minute and 30 days from now")
		}
	}
	return nil
}

// ValidateAt checks the result as Validate does and also that a wake condition falls in the window allowed at now.
func (r DeployResult) ValidateAt(now time.Time) error {
	if err := r.Validate(); err != nil {
		return err
	}
	if r.Wake != nil {
		if _, err := r.Wake.resolve(now); err != nil {
			return err
		}
	}
	return nil
}

func (w WakeCondition) resolve(now time.Time) (time.Time, error) {
	at := w.At
	if w.After != "" {
		delay, err := time.ParseDuration(w.After)
		if err != nil {
			return at, fail(CodeInvalid, "wake after must be a duration such as 30m")
		}
		at = now.Add(delay)
	}
	if at.Before(now.Add(minDeployWake)) || at.After(now.Add(maxDeployWake)) {
		return at, fail(CodeInvalid, "a wake condition must fall between 1 minute and 30 days from now")
	}
	return at.UTC(), nil
}

// DeployRecord is an item's Deploy history: the latest result and what the stage shows.
type DeployRecord struct {
	Status   StageStatus
	Verdict  AdapterVerdict
	Summary  string
	Build    string
	Evidence []string
	Wake     time.Time
	Attempts int
	Stalls   int
	Manual   bool
	Answered bool
	By       string
	At       time.Time
	Failure  string
	// FailedRepeats counts the consecutive failed results with this Summary on this Build, including the latest.
	FailedRepeats   int
	Recommend       string
	RecommendReason string
	AutoRunAgain    string

	failurePending       bool
	repeatsUnread        bool
	autoRunAgainAccepted bool
}

// DeployRepair is the time from an item's first failed deploy result to the next done deploy.
type DeployRepair struct {
	FailedAt   time.Time `json:"failed_at"`
	RepairedAt time.Time `json:"repaired_at"`
	Seconds    int64     `json:"seconds"`
}

func (it *Item) deployRepair() *DeployRepair {
	if it.deployFailedAt.IsZero() || it.deployRepairedAt.IsZero() {
		return nil
	}
	return &DeployRepair{FailedAt: it.deployFailedAt, RepairedAt: it.deployRepairedAt, Seconds: int64(it.deployRepairedAt.Sub(it.deployFailedAt) / time.Second)}
}

func (it *Item) noteDeployVerdict(verdict AdapterVerdict, at time.Time) {
	if !it.deployRepairedAt.IsZero() {
		return
	}
	switch {
	case verdict == VerdictFailed && it.deployFailedAt.IsZero():
		it.deployFailedAt = at
	case verdict == VerdictDone && !it.deployFailedAt.IsZero():
		it.deployRepairedAt = at
	}
}

func (s *State) deployOn(workstream string) bool {
	ws := s.Workstreams[workstream]
	return ws != nil && ws.ReleaseSettings().Deploy
}

func (d *decider) finishMerged(it *Item, dropped []string) {
	if d.s.deployOn(it.Workstream) {
		d.emit(EvDeployStarted, itemDone{ItemID: it.ID, DroppedSlices: dropped})
		return
	}
	d.emit(EvItemDone, itemDone{ItemID: it.ID, DroppedSlices: dropped})
}

func (s *State) deployWaitsOn(subject Subject) bool {
	it := s.Items[subject.ID]
	return subject.Kind == SubjectItem && it != nil && it.Status == ItemDeploying
}

func (s *State) deployOpenFlag(it *Item) bool {
	return len(s.openFlagsFor(Subject{Kind: SubjectItem, ID: it.ID})) > 0
}

func (s *State) latestOpenFlag(it *Item) *Flag {
	flags := s.openFlagsFor(Subject{Kind: SubjectItem, ID: it.ID})
	return slices.MaxFunc(flags, func(left, right *Flag) int {
		switch {
		case flagIDLess(left.ID, right.ID):
			return -1
		case flagIDLess(right.ID, left.ID):
			return 1
		}
		return 0
	})
}

// DeployStatusOf is the status an item shows in Deploy; it is nil for items that never deployed through the stage.
func (s *State) DeployStatusOf(it *Item) *StageStatus {
	rec := it.Deploy
	if rec == nil {
		return nil
	}
	status := rec.Status
	switch {
	case it.Status == ItemDone:
		status.State = StageDone
	case it.Status != ItemDeploying:
		return nil
	case it.DeployRunID != "":
		run := s.Runs[it.DeployRunID]
		status = StageStatus{State: StageMoving, Line: "A deploy watcher is checking the build", Link: rec.Status.Link}
		if run != nil {
			status.By = run.RunnerID
		}
	case s.deployOpenFlag(it):
		switch {
		case rec.Stalls >= deployResumeStalls:
			status.State, status.Line = StageNeedsPerson, deployStalledLine
		case rec.Verdict == VerdictFailed:
			status.State = StageFailed
		default:
			status.State = StageNeedsPerson
		}
		if status.Line == "" {
			status.Line = s.latestOpenFlag(it).Question
		}
		status.By = it.Owner
	case rec.Verdict == VerdictWaiting && !rec.Wake.IsZero():
		status = StageStatus{State: StageWaiting, Line: fmt.Sprintf("Waiting until %s: %s", rec.Wake.UTC().Format(time.RFC3339), rec.Status.Line), By: deployWatcherActor, Link: rec.Status.Link}
	default:
		status = StageStatus{State: StageQueued, Line: deployQueuedLine, By: deployWatcherActor, Link: rec.Status.Link}
		switch {
		case rec.AutoRunAgain != "" && rec.Verdict == VerdictFailed:
			status.Line = fmt.Sprintf("Queued again automatically on the recommendation of deploy run %s", rec.AutoRunAgain)
		case rec.Answered && (rec.Verdict == VerdictFailed || rec.Verdict == VerdictNeedsPerson):
			status.Line = "Queued again after the owner answered"
		}
	}
	return &status
}

type DeployClaimRequest struct {
	Runner     string `json:"runner_id"`
	Workstream string `json:"workstream,omitempty"`
	Item       string `json:"item_id,omitempty"`
	Assigned   bool   `json:"assigned,omitempty"`
}

type deployClaimed struct {
	itemClaimed
	Items []string `json:"items"`
}

func DeployClaimFrom(r Result) (ItemClaim, []string, bool) {
	for _, ev := range r.Events {
		if ev.Type != EvDeployClaimed {
			continue
		}
		var p deployClaimed
		if json.Unmarshal(ev.Data, &p) != nil {
			continue
		}
		if p.Workstream == "" {
			p.Workstream = DefaultWorkstream
		}
		return ItemClaim{SkillPin: p.SkillPin, BundleHash: p.BundleHash, Stage: "deploy", RunAs: p.RunAs, AssignedTo: p.AssignedTo, AssignedBy: p.AssignedBy, Workstream: p.Workstream, RunID: p.RunID, ItemID: p.ItemID, LeaseUntil: p.LeaseUntil.UTC()}, p.Items, true
	}
	return ItemClaim{}, nil, false
}

func (d *decider) deployEligible(it *Item, req DeployClaimRequest) error {
	if req.Workstream != "" && it.Workstream != req.Workstream {
		return fail(CodeConflict, "item %s is in workstream %s", it.ID, it.Workstream)
	}
	if it.Status != ItemDeploying || it.Deploy == nil {
		return fail(CodeConflict, "item %s is %s and is not waiting to deploy", it.ID, it.Status)
	}
	if it.DeployRunID != "" {
		return fail(CodeConflict, "item %s has deploy run %s", it.ID, it.DeployRunID)
	}
	if !it.Deploy.Wake.IsZero() && d.now.Before(it.Deploy.Wake) {
		return fail(CodeConflict, "item %s waits to deploy until %s", it.ID, it.Deploy.Wake.UTC().Format(time.RFC3339))
	}
	for _, flag := range d.s.openFlagsFor(Subject{Kind: SubjectItem, ID: it.ID}) {
		return fail(CodeConflict, "item %s waits on ask %s", it.ID, flag.ID)
	}
	if message := assignmentBlock(it, req.Runner, req.Assigned); message != "" {
		return fail(CodeConflict, "%s", message)
	}
	return nil
}

// ClaimDeploy hands a deploy watcher the build: every item of the workstream waiting to deploy, or the one named.
func (e *Engine) ClaimDeploy(ctx context.Context, actor, requestID string, req DeployClaimRequest) (Result, error) {
	ctx = e.requirePermission(withClaimStage(ctx, StageDeploy), "claim", Subject{Kind: SubjectItem, ID: req.Item}, req.Workstream)
	return e.executeClaim(ctx, actor, requestID, req.Workstream, EvDeployClaimed, func(d *decider) error {
		if req.Runner == "" {
			return fail(CodeInvalid, "runner ID is required")
		}
		if req.Workstream != "" && d.s.Workstreams[req.Workstream] == nil {
			return errUnknown("workstream", req.Workstream)
		}
		var members []*Item
		if req.Item != "" {
			it := d.s.Items[req.Item]
			if it == nil {
				return errUnknown("item", req.Item)
			}
			if err := d.deployEligible(it, req); err != nil {
				return err
			}
			members = []*Item{it}
		} else {
			var lead *Item
			for _, candidate := range d.s.Items {
				if d.mayContribute(ctx, candidate.Workstream) && d.deployEligible(candidate, req) == nil {
					members = append(members, candidate)
				}
			}
			if len(members) == 0 {
				return fail(CodeNoWork, "no items are waiting to deploy")
			}
			sort.Slice(members, func(i, j int) bool {
				a, b := members[i], members[j]
				if a.Rank != b.Rank {
					return a.Rank < b.Rank
				}
				return a.ID < b.ID
			})
			lead = members[0]
			members = slices.DeleteFunc(members, func(it *Item) bool { return it.Workstream != lead.Workstream })
		}
		lead := members[0]
		pin, err := e.claimSkill(ctx)
		if err != nil {
			return err
		}
		ids := make([]string, len(members))
		for i, it := range members {
			ids[i] = it.ID
		}
		runID := d.nextRunID()
		runAs, assignedTo, assignedBy := d.s.claimIdentity(lead)
		d.emit(EvDeployClaimed, deployClaimed{Items: ids, itemClaimed: itemClaimed{SkillPin: pin, BundleHash: claimBundleHash("deploy", lead.Workstream, lead.ID, pin), Dispatcher: DispatcherFrom(ctx), TokenHash: d.issueRunToken(runID), RunAs: runAs, AssignedTo: assignedTo, AssignedBy: assignedBy, Workstream: lead.Workstream, RunID: runID, ItemID: lead.ID, RunnerID: req.Runner, LeaseUntil: d.now.Add(d.cfg.Lease)}})
		return nil
	})
}

type deployReported struct {
	RunID   string       `json:"run_id"`
	Items   []string     `json:"items"`
	Source  string       `json:"source,omitempty"`
	WakeAt  time.Time    `json:"wake_at,omitzero"`
	Result  DeployResult `json:"result"`
	Flagged []string     `json:"flagged,omitempty"`
	// An absent FailedRepeats marks a report written before counts were recorded; it adds nothing to the count.
	FailedRepeats json.RawMessage `json:"failed_repeats,omitempty"`
}

// reportedRepeats returns the count recorded for item id, 0 when it cannot be read, or ok false when the report
// predates recorded counts.
func (p deployReported) reportedRepeats(id string) (repeats int, ok bool) {
	if p.FailedRepeats == nil {
		return 0, false
	}
	var counts map[string]int
	if err := json.Unmarshal(p.FailedRepeats, &counts); err != nil {
		return 0, true
	}
	return counts[id], true
}

// nextFailedRepeats returns the count a failed result brings rec to, or 0 when the previous count is unreadable.
// A previous failure without a recorded count is not counted.
func nextFailedRepeats(rec *DeployRecord, result DeployResult) int {
	if rec.Verdict != VerdictFailed || rec.Build != result.Build || rec.Summary != result.Summary {
		return 1
	}
	if rec.repeatsUnread {
		return 0
	}
	return rec.FailedRepeats + 1
}

func (s *State) deployRetryLimit(it *Item) int {
	ws := s.Workstreams[it.Workstream]
	if ws == nil {
		return DefaultDeployRetryLimit
	}
	return ws.ReleaseSettings().DeployRetryLimit
}

// deployRunAgainWithdrawn reports whether the latest failed result repeats often enough, or its count cannot be read,
// for run-again to leave the failed-deploy ask.
func (s *State) deployRunAgainWithdrawn(it *Item) bool {
	rec := it.Deploy
	if rec == nil || rec.Verdict != VerdictFailed {
		return false
	}
	return retryLimitReached(s.deployRetryLimit(it), rec.FailedRepeats, rec.repeatsUnread)
}

func retryLimitReached(limit, repeats int, unread bool) bool {
	return limit != 0 && (unread || repeats >= limit)
}

func deployLine(result DeployResult) string {
	switch {
	case result.Verdict == VerdictNeedsPerson:
		return result.Ask
	case result.Summary != "":
		return result.Summary
	}
	return "Deploy checked"
}

func deployQuestion(it *Item, result DeployResult, repeats int, withdrawn bool) string {
	if result.Verdict == VerdictNeedsPerson {
		return fmt.Sprintf("Deploy of %s needs you: %s", it.ID, result.Ask)
	}
	if withdrawn {
		return withdrawnDeployQuestion(it, result, repeats)
	}
	question := fmt.Sprintf("Deploy of %s failed: %s", it.ID, result.Summary)
	if result.Ask != "" {
		question += ". " + result.Ask
	}
	if result.Link != "" {
		question += " (" + result.Link + ")"
	}
	question += deployRecommendation(result)
	return question + fmt.Sprintf(". Choose how to continue: %s. Answer with --choice CHOICE; a plain answer queues the deploy again.", strings.Join(DeployChoices, ", "))
}

func withdrawnDeployQuestion(it *Item, result DeployResult, repeats int) string {
	question := fmt.Sprintf("Deploy of %s failed %d times in a row with the same result: %s", it.ID, repeats, result.Summary)
	if repeats < 1 {
		question = fmt.Sprintf("Deploy of %s failed again with the same result, and how many times in a row could not be read: %s", it.ID, result.Summary)
	}
	if result.Ask != "" {
		question += ". " + result.Ask
	}
	if result.Link != "" {
		question += " (" + result.Link + ")"
	}
	question += deployRecommendation(result)
	return question + fmt.Sprintf(". %s is withdrawn for this build; choose how to continue: %s. Answer with --choice CHOICE.", DeployChoiceRunAgain, strings.Join(deployChoicesWithoutRunAgain, ", "))
}

func deployRecommendation(result DeployResult) string {
	if result.Recommend == "" {
		return ""
	}
	return fmt.Sprintf(". The deploy watcher recommends %s: %s", result.Recommend, result.RecommendReason)
}

type deployRunAgainAccepted struct {
	ItemID string `json:"item_id"`
	FlagID string `json:"flag_id"`
	RunID  string `json:"run_id"`
	Build  string `json:"build,omitempty"`
	Reason string `json:"reason"`
}

func (s *State) deployAutoRunAgain(it *Item, result DeployResult, repeats int) bool {
	ws := s.Workstreams[it.Workstream]
	return ws != nil && ws.ReleaseSettings().DeployAutoRunAgain && result.Verdict == VerdictFailed &&
		result.Recommend == DeployChoiceRunAgain && !retryLimitReached(s.deployRetryLimit(it), repeats, repeats < 1) &&
		!it.Deploy.autoRunAgainAccepted
}

func (d *decider) acceptDeployRunAgain(it *Item, flagID, runID string, result DeployResult) {
	actor := d.actor
	d.actor = SystemActor
	d.markClosed(flagID)
	d.emitChoiceAnswer(DeployChoiceRunAgain, flagResolved{FlagID: flagID, Answer: releaseChoiceAnswer(DeployChoiceRunAgain, fmt.Sprintf("accepted automatically on the recommendation of deploy run %s: %s", runID, result.RecommendReason)), Resolution: flagAnswered})
	d.emit(EvDeployRunAgainAccepted, deployRunAgainAccepted{ItemID: it.ID, FlagID: flagID, RunID: runID, Build: result.Build, Reason: result.RecommendReason})
	d.actor = actor
}

// ReportDeploy records a deploy watcher's verdict for every item of its run.
func (e *Engine) ReportDeploy(ctx context.Context, actor, requestID, runID string, result DeployResult, remoteTerminated bool) (Result, error) {
	ctx = e.requirePermission(ctx, "run", Subject{ID: runID}, "")
	return e.execute(ctx, actor, requestID, func(d *decider) error {
		r, err := d.openRun(runID)
		if err != nil {
			return err
		}
		if r.Stage != "deploy" {
			return fail(CodeConflict, "run %s is not a deploy run", r.ID)
		}
		if err := result.Validate(); err != nil {
			return err
		}
		var wakeAt time.Time
		if result.Wake != nil {
			if wakeAt, err = result.Wake.resolve(d.now); err != nil {
				return err
			}
		}
		var members []*Item
		for _, id := range r.DeployItems {
			if it := d.s.Items[id]; it != nil && it.DeployRunID == r.ID && it.Status == ItemDeploying {
				members = append(members, it)
			}
		}
		if len(members) == 0 {
			return fail(CodeConflict, "deploy run %s no longer holds any item", r.ID)
		}
		source := proposalClaimant
		if d.runGrant.RunID == r.ID {
			source = proposalRun
		}
		ids := make([]string, len(members))
		var repeats map[string]int
		if result.Verdict == VerdictFailed {
			repeats = make(map[string]int, len(members))
		}
		for i, it := range members {
			ids[i] = it.ID
			if repeats != nil {
				repeats[it.ID] = nextFailedRepeats(it.Deploy, result)
			}
		}
		reported := deployReported{RunID: r.ID, Items: ids, Source: source, WakeAt: wakeAt, Result: result}
		if repeats != nil {
			raw, err := json.Marshal(repeats)
			if err != nil {
				return err
			}
			reported.FailedRepeats = raw
		}
		d.emit(EvDeployReported, reported)
		d.emit(EvRunClosed, runClosed{RunID: r.ID, Reason: CloseReported, RemoteTerminated: confirmedDispatcherTermination(ctx, r, remoteTerminated, true)})
		lead := members[0]
		if len(result.FollowUps) > 0 {
			rank := 0
			for _, it := range d.s.Items {
				rank = max(rank, it.Rank)
			}
			for index, followUp := range result.FollowUps {
				ref := fmt.Sprintf("%s/deploy-%s-%d", lead.Ref, r.ID, index+1)
				d.addBacklogItem(lead.Workstream, deployFollowUpScope, BacklogItem{Ref: ref, Title: followUp.Title, Intent: followUp.Intent, Owner: lead.Owner, OwnerDefaulted: true}, rank+index+1)
			}
		}
		for _, it := range members {
			switch result.Verdict {
			case VerdictDone:
				d.finishDeployed(it)
			case VerdictFailed, VerdictNeedsPerson:
				flag := d.raiseFlag(Subject{Kind: SubjectItem, ID: it.ID}, AskDecide, it.Owner, deployQuestion(it, result, repeats[it.ID], retryLimitReached(d.s.deployRetryLimit(it), repeats[it.ID], repeats[it.ID] < 1)))
				if d.s.deployAutoRunAgain(it, result, repeats[it.ID]) {
					d.acceptDeployRunAgain(it, flag, r.ID, result)
				}
			}
		}
		return nil
	})
}

type deployRecorded struct {
	ItemID string `json:"item_id"`
	By     string `json:"by"`
	Link   string `json:"link,omitempty"`
	Note   string `json:"note,omitempty"`
}

// RecordDeploy lets a person record a deploy they ran by hand; the item then finishes.
func (e *Engine) RecordDeploy(ctx context.Context, actor, requestID, itemID, link, note string) (Result, error) {
	ctx = e.requirePermission(ctx, "release-done", Subject{Kind: SubjectItem, ID: itemID}, "")
	if _, scoped := ctx.Value(runGrantKey{}).(RunGrant); scoped {
		return Result{}, fail(CodeForbidden, "a run token cannot record a deploy by hand")
	}
	check := commandCheck{
		precheck: func(s *State, actor string) error {
			it := s.Items[itemID]
			if it == nil {
				return errUnknown("item", itemID)
			}
			if e.cfg.isOperator(actor) || canActAsItemOwner(s, e.cfg, it, actor) || recordedDistinctApprover(it, actor) {
				return nil
			}
			return fail(CodeForbidden, "only the item owner, named approver or an instance operator can record a deploy of %s", itemID)
		},
		matchRetry: func(events []Event, actor string) bool {
			return matchesCommandEvent(events, actor, []string{EvDeployRecorded}, func(p deployRecorded) bool { return p.ItemID == itemID })
		},
	}
	return e.executeChecked(ctx, actor, requestID, check, func(d *decider) error {
		it := d.s.Items[itemID]
		if err := checkDeployLink("link", link); err != nil {
			return err
		}
		if err := checkDeployText("note", note, 500); err != nil {
			return err
		}
		if it.Status != ItemDeploying {
			return fail(CodeConflict, "item %s is %s, not waiting to deploy", it.ID, it.Status)
		}
		if r := d.s.Runs[it.DeployRunID]; r != nil && !r.Closed && !d.s.deployRunHoldsOthers(r, it.ID) {
			d.emit(EvRunClosed, runClosed{RunID: r.ID, Reason: CloseSuperseded})
		}
		d.closeOpenFlags(Subject{Kind: SubjectItem, ID: it.ID}, "", "deploy recorded by hand")
		d.emit(EvDeployRecorded, deployRecorded{ItemID: it.ID, By: d.actor, Link: link, Note: note})
		d.finishDeployed(it)
		return nil
	})
}

func (s *State) applyDeploy(e Event) error {
	switch e.Type {
	case EvItemRolloutUpdated:
		var p itemRolloutUpdated
		if err := json.Unmarshal(e.Data, &p); err != nil {
			return err
		}
		it := s.Items[p.ItemID]
		if it == nil {
			return errUnknown("item", p.ItemID)
		}
		if p.Rollout == nil {
			it.Rollout = nil
		} else {
			plan := *p.Rollout
			plan.Audiences = slices.Clone(plan.Audiences)
			plan.Variations = slices.Clone(plan.Variations)
			it.Rollout = &plan
		}
	case EvDeployStarted:
		it, err := s.itemFor(e.Data)
		if err != nil {
			return err
		}
		it.Status, it.HoldsRelease, it.SliceReleaseSlot = ItemDeploying, false, false
		it.Deploy = &DeployRecord{Status: StageStatus{State: StageQueued, Line: deployQueuedLine, By: deployWatcherActor}, At: e.At, Attempts: it.fixedForwardDeployAttempts}
		for _, sl := range s.itemSlices(it.ID) {
			sl.HoldsReview, sl.HoldsExecute = false, false
			sl.holdSavedReview = false
		}
	case EvDeployClaimed:
		var p deployClaimed
		if err := json.Unmarshal(e.Data, &p); err != nil {
			return err
		}
		lead := s.Items[p.ItemID]
		if lead == nil {
			return errUnknown("item", p.ItemID)
		}
		r := &Run{ID: p.RunID, ItemID: p.ItemID, RunnerID: p.RunnerID, RunAs: p.RunAs, AssignedTo: p.AssignedTo, AssignedBy: p.AssignedBy, StartedAt: e.At, LeaseUntil: p.LeaseUntil, TokenHash: p.TokenHash, Claimant: e.Actor, ClaimAuth: e.Auth, Dispatcher: p.Dispatcher, SkillPin: p.SkillPin, BundleHash: p.BundleHash, Stage: "deploy", CriteriaRevision: lead.CriteriaRevision, DeployItems: slices.Clone(p.Items)}
		s.Runs[p.RunID] = r
		for _, id := range p.Items {
			it := s.Items[id]
			if it == nil || it.Deploy == nil {
				return errUnknown("item", id)
			}
			it.DeployRunID = r.ID
			it.Deploy.Attempts++
			it.Deploy.Wake = time.Time{}
			it.Deploy.failurePending = false
		}
	case EvDeployReported:
		var p deployReported
		if err := json.Unmarshal(e.Data, &p); err != nil {
			return err
		}
		for _, id := range p.Items {
			it := s.Items[id]
			if it == nil || it.Deploy == nil {
				return errUnknown("item", id)
			}
			rec := it.Deploy
			repeats, unread := 0, false
			if p.Result.Verdict == VerdictFailed {
				var recorded bool
				repeats, recorded = p.reportedRepeats(id)
				unread = recorded && repeats < 1
			}
			rec.FailedRepeats, rec.repeatsUnread, rec.Summary = max(repeats, 0), unread, p.Result.Summary
			rec.Verdict, rec.Build, rec.Evidence, rec.At = p.Result.Verdict, p.Result.Build, slices.Clone(p.Result.Evidence), e.At
			rec.Stalls, rec.Wake, rec.Manual, rec.Answered, rec.By = 0, p.WakeAt, false, false, ""
			rec.Failure, rec.failurePending = "", p.Result.Verdict == VerdictFailed
			rec.Recommend, rec.RecommendReason, rec.AutoRunAgain = p.Result.Recommend, p.Result.RecommendReason, ""
			it.noteDeployVerdict(p.Result.Verdict, e.At)
			by := ""
			if run := s.Runs[p.RunID]; run != nil {
				by = run.RunnerID
			}
			state := map[AdapterVerdict]string{VerdictDone: StageDone, VerdictFailed: StageFailed, VerdictNeedsPerson: StageNeedsPerson, VerdictWaiting: StageQueued}[p.Result.Verdict]
			rec.Status = StageStatus{State: state, Line: deployLine(p.Result), By: by, Link: p.Result.Link}
			if p.Result.Link == "" && len(p.Result.Evidence) > 0 {
				rec.Status.Link = p.Result.Evidence[0]
			}
		}
	case EvDeployRecorded:
		var p deployRecorded
		if err := json.Unmarshal(e.Data, &p); err != nil {
			return err
		}
		it := s.Items[p.ItemID]
		if it == nil || it.Deploy == nil {
			return errUnknown("item", p.ItemID)
		}
		it.DeployRunID = ""
		rec := it.Deploy
		line := "Deployed by hand · " + p.By
		if p.Note != "" {
			line += " · " + p.Note
		}
		rec.Verdict, rec.Summary, rec.Manual, rec.By, rec.At, rec.Wake = VerdictDone, "", true, p.By, e.At, time.Time{}
		rec.Failure, rec.failurePending = "", false
		rec.Evidence = nil
		if p.Link != "" {
			rec.Evidence = []string{p.Link}
		}
		rec.Status = StageStatus{State: StageDone, Line: line, By: p.By, Link: p.Link}
		it.noteDeployVerdict(VerdictDone, e.At)
	case EvDeployRunAgainAccepted:
		var p deployRunAgainAccepted
		if err := json.Unmarshal(e.Data, &p); err != nil {
			return err
		}
		it := s.Items[p.ItemID]
		if it == nil || it.Deploy == nil {
			return errUnknown("item", p.ItemID)
		}
		it.Deploy.AutoRunAgain = p.RunID
		it.Deploy.autoRunAgainAccepted = true
	}
	return nil
}

func (s *State) deployRunHoldsOthers(r *Run, itemID string) bool {
	return slices.ContainsFunc(r.DeployItems, func(id string) bool {
		it := s.Items[id]
		return id != itemID && it != nil && it.DeployRunID == r.ID && it.Status == ItemDeploying
	})
}

func (d *decider) noteDeployStall(r *Run) {
	if r.Stage != "deploy" {
		return
	}
	for _, id := range r.DeployItems {
		it := d.s.Items[id]
		if it == nil || it.Deploy == nil || it.DeployRunID != r.ID || it.Status != ItemDeploying {
			continue
		}
		stalls := it.Deploy.Stalls + 1
		if stalls < deployResumeStalls || d.s.deployOpenFlag(it) {
			continue
		}
		d.raiseFlag(Subject{Kind: SubjectItem, ID: it.ID}, AskDecide, it.Owner, fmt.Sprintf("Deploy of %s stopped %d times without a verdict from the deploy watcher. Check the watcher, then answer to queue the deploy again.", it.ID, stalls))
	}
}

func (s *State) applyDeployRunClosed(r *Run, reason string, interrupted bool) error {
	switch reason {
	case CloseReported, CloseReleased, CloseLeaseExpired, CloseFlagged, CloseSuperseded:
	default:
		return fmt.Errorf("unknown deploy close reason %q", reason)
	}
	for _, id := range r.DeployItems {
		it := s.Items[id]
		if it == nil || it.DeployRunID != r.ID {
			continue
		}
		it.DeployRunID = ""
		switch {
		case it.Deploy == nil:
		case reason == CloseReleased && !interrupted || reason == CloseLeaseExpired:
			it.Deploy.Stalls++
		case reason == CloseFlagged:
			// The watcher's question supersedes the line; DeployStatusOf shows the open ask instead.
			it.Deploy.Stalls, it.Deploy.Status.Line = 0, ""
		}
	}
	return nil
}
