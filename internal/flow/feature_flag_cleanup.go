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
	EvFeatureFlagCleanupFiled = "feature_flag_cleanup_filed"
	EvFeatureFlagRolledOut    = "feature_flag_rolled_out"
	EvFeatureFlagCleanupAsked = "feature_flag_cleanup_asked"
	EvFeatureFlagCleanupReady = "feature_flag_cleanup_ready"

	FeatureFlagCleanupNowAnswer = "clean up now"
)

// FeatureFlagCleanup is the one cleanup item filed for a flag Metronome created. The item stays shelved until Ready
// names why it became ready.
type FeatureFlagCleanup struct {
	ItemID      string    `json:"item_id"`
	ReleaseID   string    `json:"release_id,omitempty"`
	RolledOutBy string    `json:"rolled_out_by,omitempty"`
	RolledOutAt time.Time `json:"rolled_out_at,omitzero"`
	DroppedAsk  string    `json:"dropped_ask,omitempty"`
	Ready       string    `json:"ready,omitempty"`
}

type featureFlagCleanupFiled struct {
	RunID     string `json:"run_id"`
	ItemID    string `json:"item_id"`
	ReleaseID string `json:"release_id,omitempty"`
}

type featureFlagCleanupRef struct {
	ItemID string `json:"item_id"`
	FlagID string `json:"flag_id,omitempty"`
	Reason string `json:"reason,omitempty"`
	Front  bool   `json:"front,omitempty"`
}

// openCreatedFlagCleanup is the action whose created flag key in workstream has a cleanup item that is not yet done
// or dropped.
func (s *State) openCreatedFlagCleanup(workstream, key string) *FeatureFlagRun {
	for _, run := range s.sortedFeatureFlagRuns() {
		if run.Cleanup != nil && run.Workstream == workstream && run.Request.Key == key {
			if it := s.Items[run.Cleanup.ItemID]; it != nil && (it.Status == ItemDone || it.Status == ItemDropped) {
				continue
			}
			return run
		}
	}
	return nil
}

func (s *State) featureFlagCleanupRun(itemID string) *FeatureFlagRun {
	for _, run := range s.sortedFeatureFlagRuns() {
		if run.Cleanup != nil && run.Cleanup.ItemID == itemID {
			return run
		}
	}
	return nil
}

// flagRelease is the planned release that rolls out the created flag: the one recorded at filing, or once that one is
// abandoned a later release that took the same cleanup item, else the item's release or any release in the workstream
// naming the same flag, as long as it can still roll out the flag created at created.
func (s *State) flagRelease(run *FeatureFlagRun, created time.Time) *PlannedRelease {
	if run.Cleanup != nil && run.Cleanup.ReleaseID != "" {
		r := s.PlannedReleases[run.Cleanup.ReleaseID]
		if r != nil && r.Status == PlannedReleaseAbandoned {
			for _, later := range s.sortedPlannedReleases() {
				if later.CleanupItem == run.Cleanup.ItemID && later.Status != PlannedReleaseAbandoned {
					return later
				}
			}
		}
		return r
	}
	if it := s.Items[run.ItemID]; it != nil {
		if r := s.plannedReleaseOf(it); r != nil && s.canRollOutCreatedFlag(r, run, created) {
			return r
		}
	}
	for _, r := range s.sortedPlannedReleases() {
		if r.Workstream == run.Workstream && s.canRollOutCreatedFlag(r, run, created) {
			return r
		}
	}
	return nil
}

// canRollOutCreatedFlag says whether release r can still roll out the flag run created: it names the flag, was not
// abandoned or finished before the create, and is not tied to an earlier create of the same key.
func (s *State) canRollOutCreatedFlag(r *PlannedRelease, run *FeatureFlagRun, created time.Time) bool {
	if r.Rollout == nil || r.Rollout.Flag != run.Request.Key {
		return false
	}
	if r.Status == PlannedReleaseAbandoned && (r.AbandonedAt.IsZero() || r.AbandonedAt.Before(created)) {
		return false
	}
	if !r.RolledOutAt.IsZero() && r.RolledOutAt.Before(created) || r.Status == PlannedReleaseDone && r.SignedOffAt.Before(created) {
		return false
	}
	if r.CleanupItem != "" {
		if other := s.featureFlagCleanupRun(r.CleanupItem); other != nil && other != run {
			return false
		}
	}
	return true
}

// fileCreatedFlagCleanup files the created flag's one cleanup item, on hold, unless the flag already has one.
func (d *decider) fileCreatedFlagCleanup(run *FeatureFlagRun) {
	key := run.Request.Key
	it := d.s.Items[run.ItemID]
	r := d.s.flagRelease(run, d.now)
	if it == nil || d.s.openCreatedFlagCleanup(run.Workstream, key) != nil {
		return
	}
	if r != nil && r.CleanupItem != "" {
		if c := d.s.Items[r.CleanupItem]; c == nil || c.Status != ItemDone && c.Status != ItemDropped {
			return
		}
		r = nil
	}
	owner, oldPath, releaseID, waits := it.Owner, fmt.Sprintf("that flag %s guards in %s", key, it.Ref), "", "the provider reports everyone in production or the owner says so"
	if r != nil {
		owner, oldPath, releaseID, waits = r.Owner, r.Rollout.OldPath, r.ID, fmt.Sprintf("release %s finishes its rollout, the provider reports everyone in production or the owner says so", r.ID)
	}
	soak := d.s.Workstreams[run.Workstream].ReleaseSettings().cleanupSoak()
	itemID := d.addFlagCleanupItem(run.Workstream, "feature_flag:"+run.ID, run.ID+"-flag-cleanup", owner, key, oldPath,
		fmt.Sprintf("Metronome created flag %s in %s for %s (%s). Once it is fully rolled out and has soaked for %s, remove flag %s and the old code path %s.",
			key, run.Request.Environment, it.Ref, run.ID, soak, key, oldPath))
	d.emit(EvItemShelved, itemShelved{ItemID: itemID, Reason: fmt.Sprintf("on hold until flag %s is fully rolled out (%s) and has soaked for release.cleanup_soak", key, waits)})
	d.emit(EvFeatureFlagCleanupFiled, featureFlagCleanupFiled{RunID: run.ID, ItemID: itemID, ReleaseID: releaseID})
}

// linkCreatedFlagCleanup records the open cleanup item of a created flag that release r rolls out as r's cleanup, so
// r files none of its own: on the created flag's action when it has no release yet, else on r alone.
func (d *decider) linkCreatedFlagCleanup(r *PlannedRelease) bool {
	if r.Rollout == nil || r.CleanupItem != "" {
		return false
	}
	for _, run := range d.s.sortedFeatureFlagRuns() {
		c := run.Cleanup
		if c == nil || c.ReleaseID == r.ID || run.Workstream != r.Workstream || run.Request.Key != r.Rollout.Flag {
			continue
		}
		if it := d.s.Items[c.ItemID]; it == nil || it.Status == ItemDone || it.Status == ItemDropped {
			continue
		}
		switch {
		case c.ReleaseID == "" && d.s.flagRelease(run, run.ReportedAt) == r:
			d.emit(EvFeatureFlagCleanupFiled, featureFlagCleanupFiled{RunID: run.ID, ItemID: c.ItemID, ReleaseID: r.ID})
		case c.ReleaseID != "" && d.s.canRollOutCreatedFlag(r, run, run.ReportedAt):
			d.emit(EvFlagCleanupFiled, flagCleanupFiled{ReleaseID: r.ID, ItemID: c.ItemID})
		default:
			continue
		}
		return true
	}
	return false
}

// featureFlagRolledOut is when the created flag was first fully rolled out since it was created, and how: the
// earliest of its release finishing its rollout, the provider reading everyone in production since its last rollback,
// or the owner saying so.
func (s *State) featureFlagRolledOut(run *FeatureFlagRun) (time.Time, string) {
	var at time.Time
	how := ""
	consider := func(when time.Time, why string) {
		if !when.IsZero() && !when.Before(run.ReportedAt) && (at.IsZero() || when.Before(at)) {
			at, how = when, why
		}
	}
	consider(run.Cleanup.RolledOutAt, "the owner "+run.Cleanup.RolledOutBy+" said it is fully rolled out")
	if r := s.flagRelease(run, run.ReportedAt); r != nil && r.Rollout.reachesEveryone() && r.Status != PlannedReleaseAbandoned {
		consider(r.RolledOutAt, "release "+r.ID+" finished its rollout")
	}
	// Only the latest run of production reads of everyone counts: a later read of anything else is a rollback and
	// restarts the wait from the next read of everyone. Later means reported later, not queued later: a read can wait
	// on a confirmation and report after one queued behind it.
	var reads []*FeatureFlagRun
	for _, read := range s.sortedFeatureFlagRuns() {
		if read.Workstream == run.Workstream && read.Request.Key == run.Request.Key && read.Request.Action == FeatureFlagRead &&
			read.Request.Environment == "production" && read.Result != nil && read.Result.Succeeded() && !read.ReportedAt.Before(run.ReportedAt) {
			reads = append(reads, read)
		}
	}
	slices.SortStableFunc(reads, func(left, right *FeatureFlagRun) int { return left.ReportedAt.Compare(right.ReportedAt) })
	var everyone *FeatureFlagRun
	for _, read := range reads {
		switch strings.ToLower(strings.TrimSpace(read.Result.State)) {
		case "everyone", "100%":
			if everyone == nil {
				everyone = read
			}
		default:
			everyone = nil
		}
	}
	if everyone != nil {
		consider(everyone.ReportedAt, "the provider read everyone in production ("+everyone.ID+")")
	}
	return at, how
}

// featureFlagWorkDropped says why the created flag's work is gone: its item dropped or its release abandoned.
func (s *State) featureFlagWorkDropped(run *FeatureFlagRun) string {
	if it := s.Items[run.ItemID]; it != nil && it.Status == ItemDropped {
		return fmt.Sprintf("%s (%s) was dropped", it.Ref, it.ID)
	}
	if r := s.flagRelease(run, run.ReportedAt); r != nil && r.Status == PlannedReleaseAbandoned {
		return fmt.Sprintf("release %s was abandoned", r.ID)
	}
	return ""
}

// tickFeatureFlagCleanups makes a held cleanup item ready once its flag is fully rolled out and soaked, or once its
// owner or an instance operator chose to clean up now, and asks the owner once when the work is dropped before that.
func (d *decider) tickFeatureFlagCleanups() {
	for _, run := range d.s.sortedFeatureFlagRuns() {
		c := run.Cleanup
		if c == nil || c.Ready != "" {
			continue
		}
		it, ws := d.s.Items[c.ItemID], d.s.Workstreams[run.Workstream]
		if it == nil || ws == nil || it.Status != ItemShelved {
			continue
		}
		settings := ws.ReleaseSettings()
		reason := ""
		if f := d.s.Flags[c.DroppedAsk]; f != nil && f.Closed && f.resolution == flagAnswered && strings.EqualFold(strings.TrimSpace(f.Answer), FeatureFlagCleanupNowAnswer) &&
			(canActAsItemOwner(d.s, d.cfg, it, f.AnsweredBy) || d.cfg.isOperator(f.AnsweredBy)) {
			reason = fmt.Sprintf("%s chose to clean up now", f.AnsweredBy)
		} else if at, how := d.s.featureFlagRolledOut(run); !at.IsZero() && !d.now.Before(at.Add(settings.cleanupSoak())) {
			reason = fmt.Sprintf("%s on %s and soaked for %s", how, at.UTC().Format(time.RFC3339), settings.cleanupSoak())
		}
		if reason != "" {
			if f := d.s.Flags[c.DroppedAsk]; f != nil && !f.Closed && !d.closedFlags[f.ID] {
				d.markClosed(f.ID)
				d.emit(EvFlagResolved, flagResolved{FlagID: f.ID, Answer: "cleanup ready", Resolution: flagClosedWithoutAnswer})
			}
			d.emit(EvFeatureFlagCleanupReady, featureFlagCleanupRef{ItemID: c.ItemID, Reason: reason, Front: settings.CleanupToTop})
			continue
		}
		if why := d.s.featureFlagWorkDropped(run); why != "" && c.DroppedAsk == "" {
			flag := d.raiseFlagFor(Subject{Kind: SubjectItem, ID: c.ItemID}, AskDecide, it.Owner, AnswererItemOwner, fmt.Sprintf(
				"Flag %s was created by Metronome and %s before its cleanup item %s was ready. Answer %q to make %s ready now; any other answer keeps the flag and leaves %s on hold.",
				run.Request.Key, why, c.ItemID, FeatureFlagCleanupNowAnswer, c.ItemID, c.ItemID), time.Time{})
			d.emit(EvFeatureFlagCleanupAsked, featureFlagCleanupRef{ItemID: c.ItemID, FlagID: flag, Reason: why})
		}
	}
}

// ReportFeatureFlagRolledOut records the owner saying a created flag is fully rolled out; its held cleanup item
// becomes ready once the soak has passed.
func (e *Engine) ReportFeatureFlagRolledOut(ctx context.Context, actor, requestID, itemID string) (Result, error) {
	if _, scoped := ctx.Value(runGrantKey{}).(RunGrant); scoped {
		return Result{}, fail(CodeForbidden, "a run token cannot report a feature_flag rollout")
	}
	ctx = e.requirePermission(ctx, "flag-rolled-out", Subject{Kind: SubjectItem, ID: itemID}, "")
	return e.execute(ctx, actor, requestID, func(d *decider) error {
		run := d.s.featureFlagCleanupRun(itemID)
		if run == nil {
			return errUnknown("feature_flag cleanup item", itemID)
		}
		if it := d.s.Items[itemID]; !canActAsItemOwner(d.s, d.cfg, it, actor) && !d.cfg.isOperator(actor) {
			return fail(CodeForbidden, "only the owner of %s or an instance operator can say its flag is fully rolled out", itemID)
		}
		if run.Cleanup.Ready != "" || !run.Cleanup.RolledOutAt.IsZero() {
			return fail(CodeConflict, "the flag of cleanup item %s is already recorded as fully rolled out or ready", itemID)
		}
		d.emit(EvFeatureFlagRolledOut, featureFlagCleanupRef{ItemID: itemID})
		return nil
	})
}

func (s *State) applyFeatureFlagCleanup(e Event) error {
	if e.Type == EvFeatureFlagCleanupFiled {
		var p featureFlagCleanupFiled
		if err := json.Unmarshal(e.Data, &p); err != nil {
			return err
		}
		run := s.FeatureFlagRuns[p.RunID]
		if run == nil || s.Items[p.ItemID] == nil {
			return errUnknown("feature_flag action", p.RunID)
		}
		if run.Cleanup != nil && run.Cleanup.ItemID == p.ItemID {
			run.Cleanup.ReleaseID = p.ReleaseID
		} else {
			run.Cleanup = &FeatureFlagCleanup{ItemID: p.ItemID, ReleaseID: p.ReleaseID}
		}
		if p.ReleaseID != "" {
			r := s.PlannedReleases[p.ReleaseID]
			if r == nil {
				return errUnknown("release", p.ReleaseID)
			}
			r.CleanupItem = p.ItemID
		}
		return nil
	}
	var p featureFlagCleanupRef
	if err := json.Unmarshal(e.Data, &p); err != nil {
		return err
	}
	run, it := s.featureFlagCleanupRun(p.ItemID), s.Items[p.ItemID]
	if run == nil || it == nil {
		return errUnknown("feature_flag cleanup item", p.ItemID)
	}
	switch e.Type {
	case EvFeatureFlagRolledOut:
		run.Cleanup.RolledOutBy, run.Cleanup.RolledOutAt = e.Actor, e.At
	case EvFeatureFlagCleanupAsked:
		run.Cleanup.DroppedAsk = p.FlagID
	case EvFeatureFlagCleanupReady:
		if it.Status != ItemShelved {
			return fail(CodeConflict, "item %s is %s, not shelved", it.ID, it.Status)
		}
		run.Cleanup.Ready = p.Reason
		it.Status, it.ShelvedReason, it.Front = ItemReady, "", p.Front
	}
	return nil
}
