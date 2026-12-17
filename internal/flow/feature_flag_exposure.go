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

	RolloutExposure = "exposure"
)

// awaitRolloutExposure holds each rollout step this decision starts in a workstream with feature_flag.exposure_wait
// on, so the step's observation window starts only once its reads report the step's audience.
func (d *decider) awaitRolloutExposure() {
	awaited := map[string]bool{}
	for _, point := range d.featureFlagPointsIn(d.events) {
		r := point.release
		if r == nil || point.point != FeatureFlagAtRolloutStep || awaited[r.ID+"/"+point.occurrence] {
			continue
		}
		if ws := d.s.Workstreams[r.Workstream]; ws == nil || !ws.FeatureFlagSettings().exposureWaits() {
			continue
		}
		var step int
		if _, err := fmt.Sscanf(point.occurrence, "step-%d", &step); err != nil {
			continue
		}
		awaited[r.ID+"/"+point.occurrence] = true
		d.emit(EvRolloutExposureAwaited, releaseRef{ReleaseID: r.ID, Step: step})
	}
}

// rolloutExposureReadRetry is how long after a done read that reported another exposure the step is read again.
const rolloutExposureReadRetry = 5 * time.Minute

// exposureWaits is true only when exposure_wait is on and the resolved read runs at rollout_step, the read that can
// report a step's exposure; workstream_defaults can turn the wait on for a workstream whose own read is elsewhere.
func (s FeatureFlagSettings) exposureWaits() bool {
	return s.ExposureWait && s.Read.Enabled && s.Read.At == FeatureFlagAtRolloutStep
}

// rolloutExposureReads lists the reads of r's current step by environment, oldest first; a re-read appends to its
// environment's list.
func (s *State) rolloutExposureReads(r *PlannedRelease) (environments []string, reads map[string][]*FeatureFlagRun) {
	prefix := strings.Join([]string{"metronome", r.Workstream, r.ID, string(FeatureFlagRead), FeatureFlagAtRolloutStep, fmt.Sprintf("step-%d", r.Step+1), ""}, "/")
	reads = map[string][]*FeatureFlagRun{}
	for _, run := range s.sortedFeatureFlagRuns() {
		if run.Request.Action != FeatureFlagRead || !strings.HasPrefix(run.Request.IdempotencyKey, prefix) {
			continue
		}
		if reads[run.Request.Environment] == nil {
			environments = append(environments, run.Request.Environment)
		}
		reads[run.Request.Environment] = append(reads[run.Request.Environment], run)
	}
	return environments, reads
}

// rolloutExposureReached is true only when the step has reads and each environment's latest read reported done with
// the step's audience as its state; a missing, pending, failed, incomplete or unsummarised read leaves the step waiting.
func (s *State) rolloutExposureReached(r *PlannedRelease) bool {
	environments, reads := s.rolloutExposureReads(r)
	for _, environment := range environments {
		run := reads[environment][len(reads[environment])-1]
		if run.Result == nil || !run.Result.Succeeded() || !exposureMatches(run.Result.State, r.step().Audience) {
			return false
		}
	}
	return len(environments) > 0
}

// rereadRolloutExposure queues a fresh read for each environment whose latest read of r's step reported done with
// another exposure at least rolloutExposureReadRetry ago, since the runner may expose the audience after a read ran.
// A failed or unsummarised read has already raised its ask and is not read again.
func (d *decider) rereadRolloutExposure(r *PlannedRelease) {
	ws := d.s.Workstreams[r.Workstream]
	if ws == nil || ws.featureFlagPublisher() == nil {
		return
	}
	publisher := ws.featureFlagPublisher()
	environments, reads := d.s.rolloutExposureReads(r)
	for _, environment := range environments {
		runs := reads[environment]
		run := runs[len(runs)-1]
		if run.Result == nil || !run.Result.Succeeded() || run.Result.State == FeatureFlagUnsummarised || exposureMatches(run.Result.State, r.step().Audience) ||
			d.now.Before(run.ReportedAt.Add(rolloutExposureReadRetry)) || d.s.Items[run.ItemID] == nil {
			continue
		}
		request := run.Request
		request.IdempotencyKey, request.Project = fmt.Sprintf("%s/%d", runs[0].Request.IdempotencyKey, len(runs)+1), publisher.Params["project"]
		p := featureFlagQueued{ID: d.nextFeatureFlagRunID(), Workstream: run.Workstream, ItemID: run.ItemID, Point: run.Point, Occurrence: run.Occurrence, Request: request, DependentsWait: run.DependentsWait}
		if ws.featureFlagConfirm(FeatureFlagRead, environment) {
			p.ConfirmFlag = d.raiseFlagUntil(Subject{Kind: SubjectItem, ID: run.ItemID}, AskDecide, d.s.Items[run.ItemID].Owner, fmt.Sprintf(
				"Confirm feature_flag %s of %s in %s (%s, %s) before the provider is called. Answer %s to run it; any other answer stops it.", FeatureFlagRead, request.Key, environment, run.Point, run.Occurrence, FeatureFlagConfirmAnswer), time.Time{})
		}
		d.emit(EvFeatureFlagQueued, p)
	}
}

// exposureRereadMismatch is the owner ask text when a re-read of a waiting step still reports another exposure, or ""
// when run is not such a re-read; the earlier read of the same step and environment may only have raced the runner.
func (s *State) exposureRereadMismatch(it *Item, run *FeatureFlagRun, result FeatureFlagResult) string {
	r := s.plannedReleaseOf(it)
	if r == nil || run.Request.Action != FeatureFlagRead || run.Point != FeatureFlagAtRolloutStep || !result.Succeeded() || result.State == FeatureFlagUnsummarised ||
		r.Status != PlannedReleaseRolling || r.Phase != RolloutExposure || run.Occurrence != fmt.Sprintf("step-%d", r.Step+1) || exposureMatches(result.State, r.step().Audience) {
		return ""
	}
	environments, reads := s.rolloutExposureReads(r)
	if !slices.Contains(environments, run.Request.Environment) || reads[run.Request.Environment][0].ID == run.ID {
		return ""
	}
	return fmt.Sprintf("feature_flag %s read of %s in %s (%s, %s) still reports exposure %s, not the step's audience %s. The step does not observe until a read reports %s; Metronome reads again every %s. Answer once you have handled it.",
		run.ID, run.Request.Key, run.Request.Environment, run.Point, run.Occurrence, result.State, r.step().Audience, r.step().Audience, rolloutExposureReadRetry)
}

func exposureMatches(state, audience string) bool {
	state, audience = strings.ToLower(strings.TrimSpace(state)), strings.ToLower(strings.TrimSpace(audience))
	everyone := func(text string) bool { return text == "everyone" || text == "100%" }
	return state == audience || everyone(state) && everyone(audience)
}

func rolloutExposureLine(r *PlannedRelease) string {
	return fmt.Sprintf("Flag %s on for %s · waiting for the feature_flag read to report exposure %s before observing", r.Rollout.Flag, r.step().Audience, r.step().Audience)
}

func (s *State) applyRolloutExposure(e Event) error {
	var p releaseRef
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
			r.Phase, r.WakeAt = RolloutExposure, time.Time{}
		}
	case EvRolloutExposureReached:
		if r.Phase == RolloutExposure {
			r.Phase, r.WakeAt = RolloutObserving, e.At.Add(r.step().window())
		}
	}
	return nil
}
