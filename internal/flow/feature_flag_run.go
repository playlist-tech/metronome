package flow

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
)

const (
	EvFeatureFlagQueued   = "feature_flag_queued"
	EvFeatureFlagReported = "feature_flag_reported"

	FeatureFlagConfirmAnswer = "confirm"

	featureFlagItemDropped   = "item dropped"
	featureFlagPlanWithdrawn = "plan withdrawn"
)

// FeatureFlagRun is one action queued at one occurrence of its workflow point; it runs at most once.
type FeatureFlagRun struct {
	ID             string             `json:"id"`
	Workstream     string             `json:"workstream"`
	ItemID         string             `json:"item_id"`
	Point          string             `json:"point"`
	Occurrence     string             `json:"occurrence"`
	Request        FeatureFlagRequest `json:"request"`
	ConfirmFlag    string             `json:"confirm_flag,omitempty"`
	DependentsWait bool               `json:"dependents_wait,omitempty"`
	// DeclaredProject marks a Request.Project the plan named; any other run takes the provider's project when it runs.
	DeclaredProject bool                `json:"declared_project,omitempty"`
	QueuedBy        string              `json:"queued_by"`
	QueuedAt        time.Time           `json:"queued_at"`
	Provider        string              `json:"provider,omitempty"`
	Result          *FeatureFlagResult  `json:"result,omitempty"`
	ConfirmedBy     string              `json:"confirmed_by,omitempty"`
	Refused         string              `json:"refused,omitempty"`
	ReportedBy      string              `json:"reported_by,omitempty"`
	ReportedAt      time.Time           `json:"reported_at,omitzero"`
	FailureFlag     string              `json:"failure_flag,omitempty"`
	StepFlag        string              `json:"step_flag,omitempty"`
	Cleanup         *FeatureFlagCleanup `json:"cleanup,omitempty"`
}

type featureFlagQueued struct {
	ID              string             `json:"id"`
	Workstream      string             `json:"workstream"`
	ItemID          string             `json:"item_id"`
	Point           string             `json:"point"`
	Occurrence      string             `json:"occurrence"`
	Request         FeatureFlagRequest `json:"request"`
	ConfirmFlag     string             `json:"confirm_flag,omitempty"`
	DependentsWait  bool               `json:"dependents_wait,omitempty"`
	DeclaredProject bool               `json:"declared_project,omitempty"`
}

type featureFlagReported struct {
	ID          string            `json:"id"`
	Provider    string            `json:"provider"`
	Result      FeatureFlagResult `json:"result"`
	ConfirmedBy string            `json:"confirmed_by,omitempty"`
	FailureFlag string            `json:"failure_flag,omitempty"`
	StepFlag    string            `json:"step_flag,omitempty"`
	Refused     string            `json:"refused,omitempty"`
}

type featureFlagPoint struct {
	item       *Item
	release    *PlannedRelease
	point      string
	occurrence string
}

func (s *State) plannedReleaseOf(it *Item) *PlannedRelease {
	for _, r := range s.sortedPlannedReleases() {
		if r.member(it.ID) != nil {
			return r
		}
	}
	return nil
}

// plannedReleaseOf is the item's planned release, including one it joins, or that is created with it, in this decision.
func (d *decider) plannedReleaseOf(it *Item) *PlannedRelease {
	if r := d.s.plannedReleaseOf(it); r != nil {
		return r
	}
	for _, ev := range d.events {
		switch ev.Type {
		case EvPlannedReleaseJoined:
			var p plannedReleaseJoined
			if json.Unmarshal(ev.Data, &p) == nil && p.ItemID == it.ID {
				if r := d.s.PlannedReleases[p.ReleaseID]; r != nil {
					return r
				}
			}
		case EvPlannedReleaseCreated:
			var p plannedReleaseCreated
			if json.Unmarshal(ev.Data, &p) == nil && slices.ContainsFunc(p.Members, func(m ReleaseMember) bool { return m.ItemID == it.ID }) {
				return &PlannedRelease{ID: p.ReleaseID, Workstream: p.Workstream, Rollout: p.Rollout}
			}
		}
	}
	return nil
}

func (s *State) cleanupReleaseOf(itemID string) *PlannedRelease {
	for _, r := range s.sortedPlannedReleases() {
		if r.CleanupItem == itemID {
			return r
		}
	}
	return nil
}

func (s *State) releaseLead(r *PlannedRelease) *Item {
	if live := s.liveMembers(r); len(live) > 0 {
		return s.Items[live[0].ItemID]
	}
	return nil
}

// featureFlagPointsIn lists the workflow points the decision's events reach.
func (d *decider) featureFlagPointsIn(events []Event) []featureFlagPoint {
	var points []featureFlagPoint
	item := func(id string, point, occurrence string) {
		if it := d.s.Items[id]; it != nil {
			points = append(points, featureFlagPoint{item: it, point: point, occurrence: occurrence})
		}
	}
	step := func(releaseID string, step int) {
		if r := d.s.PlannedReleases[releaseID]; r != nil && r.Rollout != nil && step <= len(r.Rollout.Steps) {
			if lead := d.s.releaseLead(r); lead != nil {
				points = append(points, featureFlagPoint{item: lead, release: r, point: FeatureFlagAtRolloutStep, occurrence: fmt.Sprintf("step-%d", step)})
			}
		}
	}
	finished := func(id string) {
		if r := d.s.cleanupReleaseOf(id); r != nil && r.Rollout != nil {
			if it := d.s.Items[id]; it != nil {
				points = append(points, featureFlagPoint{item: it, release: r, point: FeatureFlagAtCleanupDeployed, occurrence: "cleanup"})
			}
		}
	}
	// A proposal emitted in this decision is not applied yet; its revision is the seq it will be stored at.
	proposed := map[string]int64{}
	for index, ev := range events {
		switch ev.Type {
		case EvPlanProposed:
			var p planProposed
			if json.Unmarshal(ev.Data, &p) == nil {
				proposed[p.ItemID] = d.s.lastSeq + int64(index) + 1
			}
		case EvPlanApproved:
			var p planApproved
			if json.Unmarshal(ev.Data, &p) == nil && d.s.Items[p.ItemID] != nil {
				revision, ok := proposed[p.ItemID]
				if !ok {
					revision = d.s.Items[p.ItemID].ProposalRevision
				}
				item(p.ItemID, FeatureFlagAtPlanApproved, fmt.Sprintf("plan-%d", revision))
			}
		case EvSliceClaimed, EvPRMerged:
			var p struct {
				SliceID string `json:"slice_id"`
			}
			if json.Unmarshal(ev.Data, &p) == nil && d.s.Slices[p.SliceID] != nil {
				point := FeatureFlagAtSliceStarted
				if ev.Type == EvPRMerged {
					point = FeatureFlagAtSliceMerged
				} else if len(d.s.Slices[p.SliceID].RunWindows) > 0 {
					continue
				}
				item(d.s.Slices[p.SliceID].ItemID, point, p.SliceID)
			}
		case EvDeployReported:
			var p deployReported
			if json.Unmarshal(ev.Data, &p) == nil && p.Result.Verdict == VerdictDone {
				for _, id := range p.Items {
					if it := d.s.Items[id]; it != nil && it.Deploy != nil {
						item(id, FeatureFlagAtDeployFinished, fmt.Sprintf("deploy-%d", it.Deploy.Attempts))
					}
				}
			}
		case EvDeployRecorded:
			var p deployRecorded
			if json.Unmarshal(ev.Data, &p) == nil {
				if it := d.s.Items[p.ItemID]; it != nil && it.Deploy != nil {
					item(p.ItemID, FeatureFlagAtDeployFinished, fmt.Sprintf("deploy-%d", it.Deploy.Attempts))
				}
			}
		case EvPlannedReleaseStarted:
			var p releaseRef
			if json.Unmarshal(ev.Data, &p) == nil {
				step(p.ReleaseID, 1)
			}
		case EvRolloutAdvanced:
			var p releaseRef
			if json.Unmarshal(ev.Data, &p) == nil {
				step(p.ReleaseID, p.Step)
			}
		case EvRolloutStepReported:
			var p rolloutStepReported
			if json.Unmarshal(ev.Data, &p) == nil && p.Next == RolloutObserving {
				step(p.ReleaseID, p.Step+1)
			}
		case EvReleaseDone:
			var p releaseDone
			if json.Unmarshal(ev.Data, &p) == nil {
				it, r := d.s.Items[p.ItemID], d.s.PlannedReleases[p.PlannedRelease]
				if r != nil && d.s.releaseLead(r) != nil {
					it = d.s.releaseLead(r)
				}
				if it != nil {
					points = append(points, featureFlagPoint{item: it, release: r, point: FeatureFlagAtReleaseFinished, occurrence: "release"})
				}
				finished(p.ItemID)
			}
		case EvItemDone:
			var p itemDone
			if json.Unmarshal(ev.Data, &p) == nil {
				finished(p.ItemID)
			}
		}
	}
	return points
}

func (ws *Workstream) featureFlagConfirm(action FeatureFlagAction, environment string) bool {
	settings := ws.FeatureFlagSettings()
	if settings.action(action).Confirm {
		return true
	}
	explicit := ws.OwnFeatureFlag.action(action).Confirm != nil || ws.settingDefaults().FeatureFlag.action(action).Confirm != nil
	return environment == "production" && action != FeatureFlagRead && !explicit
}

// queueFeatureFlags queues each enabled action whose at is a point this decision reached, once per occurrence and environment.
func (d *decider) queueFeatureFlags() {
	bound := false
	for _, ws := range d.s.Workstreams {
		bound = bound || ws.featureFlagPublisher() != nil
	}
	if !bound {
		return
	}
	queued := map[string]bool{}
	for _, point := range d.featureFlagPointsIn(slices.Clone(d.events)) {
		it, r := point.item, point.release
		ws := d.s.Workstreams[it.Workstream]
		publisher := ws.featureFlagPublisher()
		if publisher == nil {
			continue
		}
		key, scope := "", it.ID
		if it.Rollout != nil {
			key = it.Rollout.Flag
		}
		if r == nil {
			r = d.plannedReleaseOf(it)
		} else if point.point != FeatureFlagAtCleanupDeployed {
			scope = r.ID
		}
		if r != nil && r.Rollout != nil && (key == "" || scope == r.ID || point.point == FeatureFlagAtCleanupDeployed) {
			key = r.Rollout.Flag
		}
		// The item's own rollout flag comes first, then its planned release's; only an item with neither uses the
		// key its feature_flag records.
		declared := d.featureFlagOf(it)
		if key == "" && declared != nil {
			key = declared.Key
		}
		if key == "" {
			continue
		}
		settings := ws.FeatureFlagSettings()
		for _, action := range FeatureFlagActions {
			setting := settings.action(action)
			if !setting.Enabled || setting.At != point.point || !slices.Contains(featureFlagPointsFor(action), setting.At) {
				continue
			}
			for _, environment := range setting.Environments {
				idempotency := strings.Join([]string{"metronome", it.Workstream, scope, string(action), point.point, point.occurrence, environment}, "/")
				if queued[idempotency] || d.s.featureFlagRunFor(idempotency) != nil {
					continue
				}
				queued[idempotency] = true
				// Only a project the plan named is stored; without one the action takes the provider's project when it
				// runs, so re-binding the provider's project never strands an action already queued.
				request := FeatureFlagRequest{Action: action, IdempotencyKey: idempotency, Key: key, Environment: environment}
				declaredProject := declared != nil && declared.Key == key && declared.Project != ""
				if declaredProject {
					request.Project = declared.Project
				}
				if action == FeatureFlagChange {
					request.Change = &FeatureFlagChangeSpec{On: new(true)}
				}
				if action == FeatureFlagCreate && it.Rollout != nil && it.Rollout.Flag == key {
					request.Variations = slices.Clone(it.Rollout.Variations)
				}
				p := featureFlagQueued{ID: d.nextFeatureFlagRunID(), Workstream: it.Workstream, ItemID: it.ID, Point: point.point, Occurrence: point.occurrence, Request: request, DependentsWait: setting.DependentsWait, DeclaredProject: declaredProject}
				if ws.featureFlagConfirm(action, environment) {
					p.ConfirmFlag = d.raiseFlagFor(Subject{Kind: SubjectItem, ID: it.ID}, AskDecide, it.Owner, AnswererItemOwner, fmt.Sprintf(
						"Confirm feature_flag %s of %s in %s (%s, %s) before the provider is called. Answer %s to run it; any other answer stops it.", action, key, environment, point.point, point.occurrence, FeatureFlagConfirmAnswer), time.Time{})
				}
				d.emit(EvFeatureFlagQueued, p)
			}
		}
	}
}

// nextFeatureFlagRunID numbers the next action after those stored and those this decision has queued already.
func (d *decider) nextFeatureFlagRunID() string {
	queued := 0
	for _, ev := range d.events {
		if ev.Type == EvFeatureFlagQueued {
			queued++
		}
	}
	return fmt.Sprintf("FF%d", len(d.s.FeatureFlagRuns)+queued+1)
}

func (s *State) featureFlagRunFor(idempotency string) *FeatureFlagRun {
	for _, run := range s.FeatureFlagRuns {
		if run.Request.IdempotencyKey == idempotency {
			return run
		}
	}
	return nil
}

func (s *State) sortedFeatureFlagRuns() []*FeatureFlagRun {
	runs := make([]*FeatureFlagRun, 0, len(s.FeatureFlagRuns))
	for _, run := range s.FeatureFlagRuns {
		runs = append(runs, run)
	}
	slices.SortFunc(runs, func(left, right *FeatureFlagRun) int {
		if flagIDLess(left.ID, right.ID) {
			return -1
		}
		return 1
	})
	return runs
}

func (s *State) featureFlagConfirmAsk(flagID string) bool {
	for _, run := range s.FeatureFlagRuns {
		if run.ConfirmFlag == flagID {
			return true
		}
	}
	return false
}

// featureFlagConfirmation reports who confirmed run, why it must not run when no one did, and whether it still waits.
// Only an answer is a decline; an ask closed any other way stops the action without naming a person.
func (s *State) featureFlagConfirmation(run *FeatureFlagRun) (by, stopped string, waiting bool) {
	if run.ConfirmFlag == "" {
		return "", "", false
	}
	f := s.Flags[run.ConfirmFlag]
	if f == nil || !f.Closed {
		return "", "", true
	}
	if f.resolution != flagAnswered {
		return "", fmt.Sprintf("feature_flag %s %s was not confirmed: its ask closed without an answer", run.ID, run.Request.Action), false
	}
	if strings.EqualFold(strings.TrimSpace(f.Answer), FeatureFlagConfirmAnswer) {
		return f.AnsweredBy, "", false
	}
	return "", fmt.Sprintf("feature_flag %s %s was not confirmed: declined by %s", run.ID, run.Request.Action, f.AnsweredBy), false
}

// stopDroppedFeatureFlags records every not-yet-reported action on an item this decision drops as stopped because the
// item was dropped, closing its confirmation if still open, whether the action was unconfirmed, confirmed or needed no
// confirmation; it raises no ask, since nothing about the dropped item is left to handle. An action whose provider call
// has already started is left to finish and report what the provider did.
func (d *decider) stopDroppedFeatureFlags(calling map[string]bool) {
	dropped := map[string]bool{}
	for _, ev := range d.events {
		if ev.Type == EvItemDropped || ev.Type == EvPlanDropped {
			var p itemRef
			if json.Unmarshal(ev.Data, &p) == nil {
				dropped[p.ItemID] = true
			}
		}
	}
	if len(dropped) == 0 {
		return
	}
	for _, run := range d.s.sortedFeatureFlagRuns() {
		if !dropped[run.ItemID] || run.Result != nil || calling[run.ID] {
			continue
		}
		d.stopFeatureFlag(run, featureFlagItemDropped, fmt.Sprintf("item %s was dropped", run.ItemID))
	}
}

// stopPlanApprovedFeatureFlags stops every not-yet-reported action an item's plan approval queued, because the plan
// was withdrawn or sent back and no longer applies. Like a drop it closes the confirmation and raises no ask, so the
// item can be planned again; the next approval queues its own actions. An action whose provider call has already
// started is left to report what the provider did.
func (d *decider) stopPlanApprovedFeatureFlags(itemID string, calling map[string]bool) {
	for _, run := range d.s.sortedFeatureFlagRuns() {
		if run.ItemID == itemID && run.Point == FeatureFlagAtPlanApproved && run.Result == nil && !calling[run.ID] {
			d.stopFeatureFlag(run, featureFlagPlanWithdrawn, "the plan it was queued for was withdrawn")
		}
	}
}

// stopFeatureFlag closes run's confirmation if still open and records run as stopped for reason, without a failure ask.
func (d *decider) stopFeatureFlag(run *FeatureFlagRun, answer, reason string) {
	if f := d.s.Flags[run.ConfirmFlag]; f != nil && !f.Closed && !d.closedFlags[f.ID] {
		d.markClosed(f.ID)
		d.emit(EvFlagResolved, flagResolved{FlagID: f.ID, Answer: answer, Resolution: flagClosedWithoutAnswer})
	}
	d.emit(EvFeatureFlagReported, featureFlagReported{ID: run.ID, Result: featureFlagFailed(run.Request.Action,
		fmt.Sprintf("feature_flag %s %s was stopped: %s", run.ID, run.Request.Action, reason), nil)})
}

// featureFlagHold is the first action holding work that depends on itemID: it waits for dependents and has not
// succeeded, and either an unpaused provider can still report it or the failure ask it raised is still open. A
// reported read of a step still waiting for its exposure holds as well, whatever it reported, since that step's
// reads raise no ask of their own and its exposure is unconfirmed until the step leaves the wait.
func (s *State) featureFlagHold(itemID string) *FeatureFlagRun {
	for _, run := range s.sortedFeatureFlagRuns() {
		if run.ItemID != itemID || !run.DependentsWait {
			continue
		}
		if run.Result != nil && s.rolloutExposureRetries(run) {
			return run
		}
		if run.Result != nil && run.Result.Succeeded() {
			continue
		}
		if ws := s.Workstreams[run.Workstream]; run.Result == nil && (ws == nil || ws.featureFlagPublisher() == nil || ws.featureFlagPublisher().Paused) {
			continue
		}
		if f := s.Flags[run.FailureFlag]; run.Result == nil || f != nil && !f.Closed {
			return run
		}
	}
	return nil
}

// featureFlagItemDropped reports whether run's item is dropped, so the action must never reach the provider.
func (s *State) featureFlagItemDropped(run *FeatureFlagRun) bool {
	it := s.Items[run.ItemID]
	return it != nil && it.Status == ItemDropped
}

func featureFlagHoldReason(run *FeatureFlagRun) string {
	return fmt.Sprintf("waiting for feature_flag %s %s of %s", run.ID, run.Request.Action, run.Request.Key)
}

type featureFlagReady struct {
	run         FeatureFlagRun
	refusal     string
	confirmedBy string
	stopped     string
}

// RunFeatureFlags runs every queued action of the workstream that needs no more confirmation through run, the
// provider's registered command, and reports each under a request ID derived from the action, so a retry replays.
func (e *Engine) RunFeatureFlags(ctx context.Context, actor, workstream string, provider FeatureFlagProvider, credential string, run func(request []byte, credential string) ([]byte, error)) (int, error) {
	var ready []featureFlagReady
	var audiencesErr error
	e.View(func(s *State) {
		ws := s.Workstreams[workstream]
		if ws == nil {
			return
		}
		// The bound publisher's audiences param is the provider's settings mapping each audience to an existing group.
		if bound := ws.featureFlagPublisher(); bound != nil && provider.Audiences == nil {
			provider.Audiences, audiencesErr = ParseFeatureFlagAudiences(bound.Params["audiences"])
		}
		for _, r := range s.sortedFeatureFlagRuns() {
			if r.Workstream != workstream || r.Result != nil || s.featureFlagItemDropped(r) {
				continue
			}
			if by, stopped, waiting := s.featureFlagConfirmation(r); !waiting {
				next := featureFlagReady{run: *r, confirmedBy: by, stopped: stopped}
				next.run.Request, next.refusal = ws.featureFlagRunRequest(provider.Name, *r)
				ready = append(ready, next)
			}
		}
	})
	reported := 0
	for _, next := range ready {
		// Settings can change while earlier calls in this round run, so the gate is checked again before each call,
		// and an action reported meanwhile, such as one stopped because its item was dropped, is not called.
		// The check and the mark share one lock, so a drop either stops the action first or leaves it to report.
		skip := false
		e.mu.Lock()
		if current := e.state.FeatureFlagRuns[next.run.ID]; current == nil || current.Result != nil || e.state.featureFlagItemDropped(current) {
			skip = true
		} else {
			if ws := e.state.Workstreams[workstream]; ws != nil {
				next.run.Request, next.refusal = ws.featureFlagRunRequest(provider.Name, *current)
			}
			if c := next.run.Request.Change; next.refusal == "" && audiencesErr != nil && c != nil && c.Audience != "" {
				next.refusal = fmt.Sprintf("feature_flag provider %s audiences setting is unreadable: %v", provider.Name, audiencesErr)
			}
			if e.featureFlagsCalling == nil {
				e.featureFlagsCalling = map[string]bool{}
			}
			e.featureFlagsCalling[next.run.ID] = true
		}
		e.mu.Unlock()
		if skip {
			continue
		}
		err := e.callAndReportFeatureFlag(ctx, actor, provider, credential, run, next)
		e.mu.Lock()
		delete(e.featureFlagsCalling, next.run.ID)
		e.mu.Unlock()
		if err != nil {
			return reported, err
		}
		reported++
	}
	return reported, nil
}

func (e *Engine) callAndReportFeatureFlag(ctx context.Context, actor string, provider FeatureFlagProvider, credential string, run func(request []byte, credential string) ([]byte, error), next featureFlagReady) error {
	action := next.run.Request.Action
	var result FeatureFlagResult
	switch {
	case next.stopped != "":
		result = featureFlagFailed(action, next.stopped, nil)
	case next.refusal != "":
		result = featureFlagFailed(action, next.refusal, []string{credential})
	default:
		result = CallFeatureFlag(provider, next.run.Request, credential, run)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	_, err := e.ReportFeatureFlag(ctx, actor, "metronome-feature-flag-"+next.run.ID+"-report", next.run.ID, provider.Name, result, next.refusal)
	return err
}

// ReportFeatureFlag records an action's one result; anything but a valid done raises one ask to the item owner.
func (e *Engine) ReportFeatureFlag(ctx context.Context, actor, requestID, id, provider string, result FeatureFlagResult, refusal string) (Result, error) {
	if _, scoped := ctx.Value(runGrantKey{}).(RunGrant); scoped {
		return Result{}, fail(CodeForbidden, "a run token cannot report a feature_flag action")
	}
	check := commandCheck{
		precheck: func(s *State, _ string) error {
			if s.FeatureFlagRuns[id] == nil {
				return errUnknown("feature_flag action", id)
			}
			return nil
		},
		matchRetry: func(events []Event, actor string) bool {
			return matchesCommandEvent(events, actor, []string{EvFeatureFlagReported}, func(p featureFlagReported) bool { return p.ID == id })
		},
	}
	return e.executeChecked(ctx, actor, requestID, check, func(d *decider) error {
		run := d.s.FeatureFlagRuns[id]
		if run.Result != nil {
			return fail(CodeConflict, "feature_flag action %s already reported %s", id, run.Result.Verdict)
		}
		by, stopped, waiting := d.s.featureFlagConfirmation(run)
		if waiting {
			return fail(CodeConflict, "feature_flag action %s waits for a person to confirm it", id)
		}
		if result.Action != run.Request.Action || result.Validate() != nil || stopped != "" && result.Verdict == VerdictDone {
			result = featureFlagFailed(run.Request.Action, fmt.Sprintf("feature_flag provider %s returned an incomplete or mismatched result for %s", provider, id), nil)
		}
		result = featureFlagTargetingChecked(provider, result, nil)
		reported := featureFlagReported{ID: id, Provider: provider, Result: result, ConfirmedBy: by, Refused: refusal}
		if it := d.s.Items[run.ItemID]; it != nil && result.Succeeded() && result.State == FeatureFlagUnsummarised && !d.s.rolloutExposureRetries(run) {
			reported.StepFlag = d.featureFlagStepFlag(it, run, fmt.Sprintf(
				"feature_flag %s read of %s in %s (%s, %s): exposure %s, because of targeting Metronome did not add. Confirm the step once you have checked exposure yourself.",
				run.ID, run.Request.Key, run.Request.Environment, run.Point, run.Occurrence, FeatureFlagUnsummarised))
		}
		if it := d.s.Items[run.ItemID]; it != nil && !result.Succeeded() && !d.s.rolloutExposureRetries(run) {
			reported.FailureFlag = d.raiseFlag(Subject{Kind: SubjectItem, ID: it.ID}, AskDecide, it.Owner, fmt.Sprintf(
				"feature_flag %s %s of %s in %s (%s, %s) failed: %s. It does not run again; answer once you have handled it.", id, run.Request.Action, run.Request.Key, run.Request.Environment, run.Point, run.Occurrence, result.Summary))
		}
		d.emit(EvFeatureFlagReported, reported)
		if run.Request.Action == FeatureFlagCreate && result.Succeeded() {
			d.fileCreatedFlagCleanup(run)
		}
		return nil
	})
}

// featureFlagStepFlag returns the one owner ask for run's step when a read cannot be summarised as audience and
// percentage, or a re-read still reports another exposure, raising it only if no action of the same step has raised
// it, so repeats add no ask.
func (d *decider) featureFlagStepFlag(it *Item, run *FeatureFlagRun, text string) string {
	for _, other := range d.s.sortedFeatureFlagRuns() {
		if other.StepFlag != "" && other.Workstream == run.Workstream && other.ItemID == run.ItemID && other.Point == run.Point && other.Occurrence == run.Occurrence {
			return other.StepFlag
		}
	}
	return d.raiseFlag(Subject{Kind: SubjectItem, ID: it.ID}, AskDecide, it.Owner, text)
}

func (s *State) applyFeatureFlagRun(e Event) error {
	if s.FeatureFlagRuns == nil {
		s.FeatureFlagRuns = map[string]*FeatureFlagRun{}
	}
	switch e.Type {
	case EvFeatureFlagQueued:
		var p featureFlagQueued
		if err := json.Unmarshal(e.Data, &p); err != nil {
			return err
		}
		if s.Items[p.ItemID] == nil {
			return errUnknown("item", p.ItemID)
		}
		s.FeatureFlagRuns[p.ID] = &FeatureFlagRun{ID: p.ID, Workstream: p.Workstream, ItemID: p.ItemID, Point: p.Point, Occurrence: p.Occurrence, Request: p.Request,
			ConfirmFlag: p.ConfirmFlag, DependentsWait: p.DependentsWait, DeclaredProject: p.DeclaredProject, QueuedBy: e.Actor, QueuedAt: e.At}
		s.refreshRolloutExposureWake(s.FeatureFlagRuns[p.ID])
	case EvFeatureFlagReported:
		var p featureFlagReported
		if err := json.Unmarshal(e.Data, &p); err != nil {
			return err
		}
		run := s.FeatureFlagRuns[p.ID]
		if run == nil {
			return errUnknown("feature_flag action", p.ID)
		}
		result := p.Result
		run.Result, run.Provider, run.ConfirmedBy, run.FailureFlag, run.StepFlag, run.Refused, run.ReportedBy, run.ReportedAt = &result, p.Provider, p.ConfirmedBy, p.FailureFlag, p.StepFlag, p.Refused, e.Actor, e.At
		s.refreshRolloutExposureWake(run)
		s.updateFeatureFlagRecords(run, e)
	}
	return nil
}
