package flow

import (
	"encoding/json"
	"fmt"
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
		if ws := d.s.Workstreams[r.Workstream]; ws == nil || !ws.FeatureFlagSettings().ExposureWait {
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

// rolloutExposureReached is true only when the step's reads exist and every one reported done with the step's
// audience as its state; a missing, pending, failed, incomplete or unsummarised read leaves the step waiting.
func (s *State) rolloutExposureReached(r *PlannedRelease) bool {
	prefix := strings.Join([]string{"metronome", r.Workstream, r.ID, string(FeatureFlagRead), FeatureFlagAtRolloutStep, fmt.Sprintf("step-%d", r.Step+1), ""}, "/")
	reads := 0
	for _, run := range s.sortedFeatureFlagRuns() {
		if run.Request.Action != FeatureFlagRead || !strings.HasPrefix(run.Request.IdempotencyKey, prefix) {
			continue
		}
		if run.Result == nil || !run.Result.Succeeded() || !exposureMatches(run.Result.State, r.step().Audience) {
			return false
		}
		reads++
	}
	return reads > 0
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
