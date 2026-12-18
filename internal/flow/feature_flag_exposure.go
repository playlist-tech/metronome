package flow

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

const (
	EvRolloutExposureAwaited = "rollout_exposure_awaited"
	EvRolloutExposureReached = "rollout_exposure_reached"
	EvRolloutExposureOverdue = "rollout_exposure_overdue"

	RolloutExposure = "exposure"
)

// awaitRolloutExposure holds each rollout step this decision starts in a workstream with feature_flag.exposure_wait
// on, so the step's observation window starts only once its reads report the step's audience. A wait whose resolved
// read cannot be queued at rollout_step is refused before any provider is called, and the step keeps its timer.
func (d *decider) awaitRolloutExposure() {
	awaited := map[string]bool{}
	for _, point := range d.featureFlagPointsIn(d.events) {
		r := point.release
		if r == nil || r.Rollout == nil || point.point != FeatureFlagAtRolloutStep || awaited[r.ID+"/"+point.occurrence] {
			continue
		}
		ws := d.s.Workstreams[r.Workstream]
		if ws == nil || !ws.FeatureFlagSettings().ExposureWait {
			continue
		}
		var step int
		if _, err := fmt.Sscanf(point.occurrence, "step-%d", &step); err != nil {
			continue
		}
		awaited[r.ID+"/"+point.occurrence] = true
		if refusal := ws.FeatureFlagSettings().exposureWaitRefusal(); refusal != "" {
			provider := ""
			if bound := ws.featureFlagPublisher(); bound != nil {
				provider = bound.Command
			}
			d.emit(EvFeatureFlagRefused, featureFlagRefused{Workstream: r.Workstream, Provider: provider, Action: FeatureFlagRead, Key: r.Rollout.Flag,
				Reason: fmt.Sprintf("release %s step %d keeps its timer: %s", r.ID, step, refusal)})
			continue
		}
		d.emit(EvRolloutExposureAwaited, rolloutExposureEvent{ReleaseID: r.ID, Step: step})
	}
}

const (
	// rolloutExposureReadRetry is how long after the first read of a waiting step that failed or reported another
	// exposure the step is read again; each later retry waits twice as long, up to rolloutExposureReadRetryMax.
	rolloutExposureReadRetry    = 5 * time.Minute
	rolloutExposureReadRetryMax = time.Hour
	// rolloutExposureDeadline is how long a step waits for its exposure before the release owner is asked.
	rolloutExposureDeadline = time.Hour
)

const (
	RolloutExposureWait     = "wait"
	RolloutExposureAdvance  = "advance"
	RolloutExposureRollBack = "rollback"
)

func rolloutExposureBackoff(reads int) time.Duration {
	wait := rolloutExposureReadRetry
	for range reads - 1 {
		if wait >= rolloutExposureReadRetryMax {
			break
		}
		wait *= 2
	}
	return min(wait, rolloutExposureReadRetryMax)
}

// exposureWaitRefusal is why the exposure wait cannot work with these settings, or "" when it is off or can: only a
// read on at rollout_step with at least one environment can be queued to report a step's exposure.
func (s FeatureFlagSettings) exposureWaitRefusal() string {
	switch {
	case !s.ExposureWait:
		return ""
	case !s.Read.Enabled || s.Read.At != FeatureFlagAtRolloutStep:
		return "feature_flag exposure_wait needs read on at rollout_step, the read that reports each step's exposure"
	case len(s.Read.Environments) == 0:
		return "feature_flag exposure_wait needs read on at rollout_step with at least one environment, so a read of each step's exposure can be queued"
	}
	return ""
}

func (s FeatureFlagSettings) exposureWaits() bool {
	return s.ExposureWait && s.exposureWaitRefusal() == ""
}

func rolloutExposureKey(r *PlannedRelease, environment string) string {
	return strings.Join([]string{"metronome", r.Workstream, r.ID, string(FeatureFlagRead), FeatureFlagAtRolloutStep, fmt.Sprintf("step-%d", r.Step+1), environment}, "/")
}

// rolloutExposureReads lists the reads of r's current step by environment, oldest first; a re-read appends to its
// environment's list.
func (s *State) rolloutExposureReads(r *PlannedRelease) map[string][]*FeatureFlagRun {
	prefix := rolloutExposureKey(r, "")
	reads := map[string][]*FeatureFlagRun{}
	for _, run := range s.sortedFeatureFlagRuns() {
		if run.Request.Action != FeatureFlagRead || !strings.HasPrefix(run.Request.IdempotencyKey, prefix) {
			continue
		}
		reads[run.Request.Environment] = append(reads[run.Request.Environment], run)
	}
	return reads
}

func (s *State) rolloutExposureEnvironments(r *PlannedRelease) []string {
	if ws := s.Workstreams[r.Workstream]; ws != nil {
		return ws.FeatureFlagSettings().Read.Environments
	}
	return nil
}

// rolloutExposureReached is true only when each environment of the workstream's read has a latest read of the step
// reported done serving the step's audience; a missing, pending, failed, incomplete or unsummarised read
// leaves the step waiting.
func (s *State) rolloutExposureReached(r *PlannedRelease) bool {
	environments, reads := s.rolloutExposureEnvironments(r), s.rolloutExposureReads(r)
	for _, environment := range environments {
		runs := reads[environment]
		if len(runs) == 0 {
			return false
		}
		if run := runs[len(runs)-1]; run.Result == nil || !run.Result.Succeeded() || !exposureMatches(run.Result, r.step().Audience) {
			return false
		}
	}
	return len(environments) > 0
}

// rolloutExposureRereads is true when run, the latest read of a waiting step, has reported and can be read again:
// it failed, or reported done with another exposure. An unsummarised read has raised the step's ask instead, and a
// read stopped because its confirmation was declined or closed is not read again, which would override the refusal.
func (s *State) rolloutExposureRereads(run *FeatureFlagRun, audience string) bool {
	if run.Result == nil || s.rolloutExposureStopped(run) {
		return false
	}
	return !run.Result.Succeeded() || run.Result.State != FeatureFlagUnsummarised && !exposureMatches(run.Result, audience)
}

// rolloutExposureRereadable is true when run, the latest read of a waiting step, will be queued again once its
// backoff passes: it can be read again, a provider is bound, and its item is neither missing nor dropped. A read
// that fails this cannot move the step, so it must not stand in for the step's ask.
func (s *State) rolloutExposureRereadable(r *PlannedRelease, run *FeatureFlagRun) bool {
	ws := s.Workstreams[r.Workstream]
	return ws != nil && ws.featureFlagPublisher() != nil && s.Items[run.ItemID] != nil && !s.featureFlagItemDropped(run) &&
		s.rolloutExposureRereads(run, r.step().Audience)
}

// rolloutExposureStopped is true when run did not run because its read.confirm ask was declined or closed without
// an answer.
func (s *State) rolloutExposureStopped(run *FeatureFlagRun) bool {
	_, stopped, _ := s.featureFlagConfirmation(run)
	return run.Result != nil && stopped != ""
}

// rereadRolloutExposure queues a read for each environment of the workstream's read that has no read of r's step,
// such as when no provider was bound as the step started, and a fresh read for each whose latest read failed or
// reported another exposure once its backoff has passed, since the runner may expose the audience after a read ran.
func (d *decider) rereadRolloutExposure(r *PlannedRelease) {
	ws := d.s.Workstreams[r.Workstream]
	if ws == nil || ws.featureFlagPublisher() == nil || r.Rollout == nil {
		return
	}
	publisher, settings := ws.featureFlagPublisher(), ws.FeatureFlagSettings().Read
	reads := d.s.rolloutExposureReads(r)
	occurrence := fmt.Sprintf("step-%d", r.Step+1)
	for _, environment := range settings.Environments {
		runs := reads[environment]
		var p featureFlagQueued
		if len(runs) == 0 {
			lead := d.s.releaseLead(r)
			key := rolloutExposureKey(r, environment)
			if lead == nil || d.s.featureFlagRunFor(key) != nil {
				continue
			}
			p = featureFlagQueued{Workstream: r.Workstream, ItemID: lead.ID, Point: FeatureFlagAtRolloutStep, Occurrence: occurrence, DependentsWait: settings.DependentsWait,
				Request: FeatureFlagRequest{Action: FeatureFlagRead, IdempotencyKey: key, Key: r.Rollout.Flag, Environment: environment}}
			// As when the step's read is queued as it starts, a project the plan named for the flag stays on the read.
			if declared := d.featureFlagOf(lead); declared != nil && declared.Key == r.Rollout.Flag && declared.Project != "" {
				p.Request.Project, p.DeclaredProject = declared.Project, true
			}
		} else {
			run := runs[len(runs)-1]
			if !d.s.rolloutExposureRereadable(r, run) || d.now.Before(run.ReportedAt.Add(rolloutExposureBackoff(len(runs)))) {
				continue
			}
			p = featureFlagQueued{Workstream: run.Workstream, ItemID: run.ItemID, Point: run.Point, Occurrence: run.Occurrence, Request: run.Request, DependentsWait: run.DependentsWait, DeclaredProject: run.DeclaredProject}
			p.Request.IdempotencyKey = fmt.Sprintf("%s/%d", runs[0].Request.IdempotencyKey, len(runs)+1)
		}
		// A read of a project the plan named keeps it, so one refused for naming another project than the bound one is
		// refused again rather than read against the bound project.
		p.ID = d.nextFeatureFlagRunID()
		if !p.DeclaredProject {
			p.Request.Project = publisher.Params["project"]
		}
		if ws.featureFlagConfirm(FeatureFlagRead, environment) {
			p.ConfirmFlag = d.raiseFlagFor(Subject{Kind: SubjectItem, ID: p.ItemID}, AskDecide, d.s.Items[p.ItemID].Owner, AnswererItemOwner, fmt.Sprintf(
				"Confirm feature_flag %s of %s in %s (%s, %s) before the provider is called. Answer %s to run it; any other answer stops it.", FeatureFlagRead, p.Request.Key, environment, p.Point, p.Occurrence, FeatureFlagConfirmAnswer), time.Time{})
		}
		d.emit(EvFeatureFlagQueued, p)
	}
}

// tickRolloutExposure moves a step still waiting for its exposure: it acts on the owner's answer to the step's
// deadline ask, reads again where a read is missing or due, and raises that ask once the deadline passes or a read
// cannot be read again. An ask the owner answered wait, or that closed without an answer, is raised again one
// deadline later when no read is due, so a step never waits with neither an open ask nor a next check.
func (d *decider) tickRolloutExposure(r *PlannedRelease) {
	f := d.s.Flags[r.ExposureFlag]
	if f != nil && f.Closed && f.resolution == flagAnswered {
		answer := rolloutExposureAnswer(f.Answer)
		if answer != RolloutExposureWait && !d.s.canAnswerRolloutExposure(r, d.cfg, f.AnsweredBy) {
			answer = RolloutExposureWait
		}
		switch answer {
		case RolloutExposureAdvance:
			d.emit(EvRolloutExposureReached, rolloutExposureEvent{ReleaseID: r.ID, Step: r.Step + 1})
			return
		case RolloutExposureRollBack:
			d.emit(EvRolloutStepReported, rolloutStepReported{ReleaseID: r.ID, Next: RolloutPaused, RolloutStepResult: RolloutStepResult{
				Step: r.Step + 1, Audience: r.step().Audience, Outcome: "failed", By: f.AnsweredBy, At: d.now,
				Reason: fmt.Sprintf("feature_flag reads did not report exposure %s and %s chose to roll back", r.step().Audience, f.AnsweredBy),
			}})
			return
		}
	}
	d.rereadRolloutExposure(r)
	switch {
	case f != nil && !f.Closed:
		if f.TimeoutAt.After(f.RaisedAt) && !d.now.Before(f.TimeoutAt) && !d.closedFlags[f.ID] {
			d.markClosed(f.ID)
			d.emit(EvFlagTimedOut, flagRef{FlagID: f.ID})
		}
		return
	case f != nil:
		if d.now.Before(d.s.rolloutExposureReaskAt(r)) {
			return
		}
	case d.now.Before(r.ExposureSince.Add(rolloutExposureDeadline)) && !d.s.rolloutExposureUnreadable(r):
		return
	}
	lead := d.s.releaseLead(r)
	if lead == nil {
		return
	}
	subject := Subject{Kind: SubjectItem, ID: lead.ID}
	flag := d.raiseFlagFor(subject, AskDecide, r.Owner, AnswererReleaseOwner, d.s.rolloutExposureOverdueQuestion(r), d.askTimeout(subject, AskDecide))
	d.emit(EvRolloutExposureOverdue, rolloutExposureEvent{ReleaseID: r.ID, Step: r.Step + 1, FlagID: flag})
}

// canAnswerRolloutExposure is true for the people who could advance or resume r's rollout directly: its owner, an
// owner of its workstream or an instance operator.
func (s *State) canAnswerRolloutExposure(r *PlannedRelease, cfg Config, actor string) bool {
	ws := s.Workstreams[r.Workstream]
	return actor != "" && (actor == r.Owner || cfg.isOperator(actor) || ws != nil && slices.Contains(ws.Owners, actor))
}

// rolloutExposureAskRelease is the waiting release whose deadline ask is flagID, or nil.
func (s *State) rolloutExposureAskRelease(flagID string) *PlannedRelease {
	for _, r := range s.sortedPlannedReleases() {
		if r.ExposureFlag == flagID && r.Status == PlannedReleaseRolling && r.Phase == RolloutExposure {
			return r
		}
	}
	return nil
}

// rolloutExposureReaskAt is when r's closed deadline ask is raised again: one deadline after it closed, whether it
// was answered wait or anything else, closed without an answer or timed out. Re-reads carry on meanwhile. It is zero when the ask is open.
func (s *State) rolloutExposureReaskAt(r *PlannedRelease) time.Time {
	f := s.Flags[r.ExposureFlag]
	if f == nil || !f.Closed {
		return time.Time{}
	}
	return f.closedAt.Add(rolloutExposureDeadline)
}

// rolloutExposureUnreadable is true when an environment's latest read of r's step cannot be read again to change its
// answer: it cannot be summarised, or its confirmation was declined or closed. The owner is asked without waiting
// for the deadline.
func (s *State) rolloutExposureUnreadable(r *PlannedRelease) bool {
	for _, runs := range s.rolloutExposureReads(r) {
		run := runs[len(runs)-1]
		if s.rolloutExposureStopped(run) || run.Result != nil && run.Result.Succeeded() && run.Result.State == FeatureFlagUnsummarised {
			return true
		}
	}
	return false
}

// closeRolloutExposureAsk closes r's deadline ask, if still open, once the step stops waiting without it.
func (d *decider) closeRolloutExposureAsk(r *PlannedRelease) {
	if f := d.s.Flags[r.ExposureFlag]; f != nil && !f.Closed && !d.closedFlags[f.ID] {
		d.markClosed(f.ID)
		d.emit(EvFlagResolved, flagResolved{FlagID: f.ID, Answer: "exposure reached", Resolution: flagClosedWithoutAnswer})
	}
}

func rolloutExposureAnswer(answer string) string {
	switch strings.NewReplacer(" ", "", "-", "", "_", "").Replace(strings.ToLower(strings.TrimSpace(answer))) {
	case RolloutExposureAdvance:
		return RolloutExposureAdvance
	case RolloutExposureRollBack:
		return RolloutExposureRollBack
	}
	return RolloutExposureWait
}

// rolloutExposureOverdueQuestion is the deadline ask: what each environment's latest read of the step is, and the
// three answers.
func (s *State) rolloutExposureOverdueQuestion(r *PlannedRelease) string {
	reads := s.rolloutExposureReads(r)
	var status []string
	for _, environment := range s.rolloutExposureEnvironments(r) {
		runs := reads[environment]
		if len(runs) == 0 {
			reason := "no read is queued"
			if ws := s.Workstreams[r.Workstream]; ws == nil || ws.featureFlagPublisher() == nil {
				reason += " because no feature_flag provider is bound"
			}
			status = append(status, environment+": "+reason)
			continue
		}
		run := runs[len(runs)-1]
		switch {
		case run.Result == nil:
			status = append(status, fmt.Sprintf("%s: read %s is not yet reported", environment, run.ID))
		case !run.Result.Succeeded():
			status = append(status, fmt.Sprintf("%s: read %s failed: %s", environment, run.ID, run.Result.Summary))
		default:
			status = append(status, fmt.Sprintf("%s: read %s reported exposure %s", environment, run.ID, run.Result.State))
		}
	}
	audience := r.step().Audience
	return fmt.Sprintf("Release %s step %d is still waiting for feature_flag reads of %s to report exposure %s (%s). Answer %s to keep waiting while Metronome reads again, %s to start the step's observation window without a matching read, or %s to pause the rollout at this step and roll back (%s). Only the release owner, a workstream owner or an instance operator can answer.",
		r.ID, r.Step+1, r.Rollout.Flag, audience, strings.Join(status, "; "), RolloutExposureWait, RolloutExposureAdvance, RolloutExposureRollBack, r.Rollout.Rollback)
}

// rolloutExposureRetries is true when run is a read of a step that waits for its exposure, so a failed or
// unsummarised read is covered by the step's one deadline ask rather than raising an ask of its own.
func (s *State) rolloutExposureRetries(run *FeatureFlagRun) bool {
	it, ws := s.Items[run.ItemID], s.Workstreams[run.Workstream]
	if it == nil || ws == nil || run.Request.Action != FeatureFlagRead || run.Point != FeatureFlagAtRolloutStep || !ws.FeatureFlagSettings().exposureWaits() {
		return false
	}
	r := s.plannedReleaseOf(it)
	return r != nil && r.Status == PlannedReleaseRolling && r.Phase == RolloutExposure && run.Occurrence == fmt.Sprintf("step-%d", r.Step+1)
}

// rolloutExposureRereadWake is the earliest re-read due of a waiting step that will actually be queued, or zero
// when none is; a read that cannot be queued falls through to the step's deadline ask.
func (s *State) rolloutExposureRereadWake(r *PlannedRelease) time.Time {
	var wake time.Time
	for _, runs := range s.rolloutExposureReads(r) {
		if run := runs[len(runs)-1]; s.rolloutExposureRereadable(r, run) {
			if at := run.ReportedAt.Add(rolloutExposureBackoff(len(runs))); wake.IsZero() || at.Before(wake) {
				wake = at
			}
		}
	}
	return wake
}

// rolloutExposureWake is when a waiting step is next acted on: the earliest re-read due, the deadline until its ask
// is raised, the next ask once the last one closed, or the time the open ask times out. A waiting step always has
// one, unless its open ask never times out.
func (s *State) rolloutExposureWake(r *PlannedRelease) time.Time {
	wake := s.rolloutExposureRereadWake(r)
	consider := func(at time.Time) {
		if !at.IsZero() && (wake.IsZero() || at.Before(wake)) {
			wake = at
		}
	}
	if f := s.Flags[r.ExposureFlag]; f == nil {
		consider(r.ExposureSince.Add(rolloutExposureDeadline))
	} else if f.Closed {
		consider(s.rolloutExposureReaskAt(r))
	} else if f.TimeoutAt.After(f.RaisedAt) {
		consider(f.TimeoutAt)
	}
	return wake
}

// refreshRolloutExposureAsk moves the wake of the waiting step whose deadline ask flagID is once that ask is
// resolved, since a closed ask is raised again later rather than waited on.
func (s *State) refreshRolloutExposureAsk(flagID string) {
	for _, r := range s.PlannedReleases {
		if r.ExposureFlag == flagID && r.Status == PlannedReleaseRolling && r.Phase == RolloutExposure {
			r.WakeAt = s.rolloutExposureWake(r)
		}
	}
}

// refreshRolloutExposureWakes moves the wake of every waiting step once a provider is bound or removed or an item is
// dropped, since either changes which reads can be queued again.
func (s *State) refreshRolloutExposureWakes() {
	for _, r := range s.PlannedReleases {
		if r.Status == PlannedReleaseRolling && r.Phase == RolloutExposure {
			r.WakeAt = s.rolloutExposureWake(r)
		}
	}
}

func (s *State) refreshRolloutExposureWake(run *FeatureFlagRun) {
	if run.Point != FeatureFlagAtRolloutStep || s.Items[run.ItemID] == nil {
		return
	}
	if r := s.plannedReleaseOf(s.Items[run.ItemID]); r != nil && r.Status == PlannedReleaseRolling && r.Phase == RolloutExposure {
		r.WakeAt = s.rolloutExposureWake(r)
	}
}

// exposureMatches is true when result reports serving audience: among its audiences, or, for a read that reports no
// audiences, as its whole state. An unsummarised read never matches.
func exposureMatches(result *FeatureFlagResult, audience string) bool {
	if result == nil || result.State == FeatureFlagUnsummarised {
		return false
	}
	audience = exposureAudience(audience)
	if len(result.Audiences) == 0 {
		return exposureAudience(result.State) == audience
	}
	return slices.ContainsFunc(result.Audiences, func(served string) bool { return exposureAudience(served) == audience })
}

func exposureAudience(text string) string {
	text = strings.ToLower(strings.TrimSpace(text))
	if text == "100%" {
		return "everyone"
	}
	return text
}

func rolloutExposureLine(r *PlannedRelease) string {
	line := fmt.Sprintf("Flag %s on for %s · waiting for the feature_flag read to report exposure %s before observing", r.Rollout.Flag, r.step().Audience, r.step().Audience)
	if r.ExposureFlag != "" {
		line += fmt.Sprintf(" · asked %s to keep waiting, advance or roll back", r.Owner)
	}
	if !r.WakeAt.IsZero() {
		line += " · next check " + r.WakeAt.UTC().Format("2006-01-02 15:04 UTC")
	}
	return line
}

type rolloutExposureEvent struct {
	ReleaseID string `json:"release_id"`
	Step      int    `json:"step,omitempty"`
	FlagID    string `json:"flag_id,omitempty"`
}

func (s *State) applyRolloutExposure(e Event) error {
	var p rolloutExposureEvent
	if err := json.Unmarshal(e.Data, &p); err != nil {
		return err
	}
	r := s.PlannedReleases[p.ReleaseID]
	if r == nil {
		return errUnknown("release", p.ReleaseID)
	}
	if r.Status != PlannedReleaseRolling || r.Step+1 != p.Step {
		return nil
	}
	switch e.Type {
	case EvRolloutExposureAwaited:
		if r.Phase == RolloutObserving {
			r.Phase, r.ExposureSince, r.ExposureFlag = RolloutExposure, e.At, ""
			r.WakeAt = s.rolloutExposureWake(r)
		}
	case EvRolloutExposureReached:
		if r.Phase == RolloutExposure {
			r.Phase, r.WakeAt, r.ExposureSince, r.ExposureFlag = RolloutObserving, e.At.Add(r.step().window()), time.Time{}, ""
		}
	case EvRolloutExposureOverdue:
		if r.Phase == RolloutExposure {
			r.ExposureFlag = p.FlagID
			r.WakeAt = s.rolloutExposureWake(r)
		}
	}
	return nil
}
