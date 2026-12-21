package flow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"
)

const (
	EvWorkstreamReleaseSet = "workstream_release_set"
	EvReleaseClaimed       = "release_claimed"
	EvReleaseReported      = "release_reported"
	CloseReported          = "reported"
	SignoffAnswer          = "Signed off"
	releaseResumeLimit     = 2
)

type ReleaseSettings struct {
	ClaimTiers         string `json:"claim_tiers"`
	SliceGate          bool   `json:"slice_gate,omitempty"`
	Deploy             bool   `json:"deploy,omitempty"`
	Finish             string `json:"finish,omitempty"`
	RolloutPersonTiers string `json:"rollout_person_tiers,omitempty"`
	CleanupSoak        string `json:"cleanup_soak,omitempty"`
	CleanupToTop       bool   `json:"cleanup_to_top,omitempty"`
	DeployRetryLimit   int    `json:"deploy_retry_limit"`
	DeployAutoRunAgain bool   `json:"deploy_auto_run_again,omitempty"`
	Manual             bool   `json:"manual,omitempty"`
}

func (p ReleaseSettings) Validate() error {
	return validateClaimTiers(p.ClaimTiers)
}

func validateClaimTiers(tiers string) error {
	switch tiers {
	case "2_and_3", "all", "none":
		return nil
	default:
		return fail(CodeInvalid, "release claim_tiers must be 2_and_3, all or none")
	}
}

type PartialReleaseSettings struct {
	ClaimTiers         *string `json:"claim_tiers,omitempty"`
	SliceGate          *bool   `json:"slice_gate,omitempty"`
	Deploy             *bool   `json:"deploy,omitempty"`
	Finish             *string `json:"finish,omitempty"`
	RolloutPersonTiers *string `json:"rollout_person_tiers,omitempty"`
	CleanupSoak        *string `json:"cleanup_soak,omitempty"`
	CleanupToTop       *bool   `json:"cleanup_to_top,omitempty"`
	DeployRetryLimit   *int    `json:"deploy_retry_limit,omitempty"`
	DeployAutoRunAgain *bool   `json:"deploy_auto_run_again,omitempty"`
	Manual             *bool   `json:"manual,omitempty"`
}

func (p PartialReleaseSettings) Validate() error {
	_, err := p.Check()
	return err
}

func (p PartialReleaseSettings) Check() (string, error) {
	if p.ClaimTiers != nil {
		if err := validateClaimTiers(*p.ClaimTiers); err != nil {
			return "release.claim_tiers", err
		}
	}
	return validReleaseSettings(p)
}

var defaultReleaseSettings = ReleaseSettings{ClaimTiers: "2_and_3", DeployRetryLimit: DefaultDeployRetryLimit}

func (ws Workstream) ReleaseSettings() ReleaseSettings {
	return resolveSettings(releaseFields, defaultReleaseSettings, ws.settingDefaults().Release, ws.OwnRelease)
}

type releaseSettingsSet struct {
	Own        *[]string       `json:"own,omitempty"`
	Workstream string          `json:"workstream"`
	Settings   ReleaseSettings `json:"settings"`
}

func (e *Engine) SetReleaseSettings(ctx context.Context, actor, requestID, workstream string, partial PartialReleaseSettings) (Result, error) {
	return e.manage(ctx, actor, requestID, workstream, func(d *decider, ws *Workstream) error {
		if err := partial.Validate(); err != nil {
			return err
		}
		before := ws.ReleaseSettings()
		settings := resolveSettings(releaseFields, before, partial)
		if own, changed := settingsUpdate(releaseFields, ws.OwnRelease, partial, before, settings); changed {
			d.emit(EvWorkstreamReleaseSet, releaseSettingsSet{Workstream: workstream, Settings: settings, Own: own})
			if !before.SliceGate && settings.SliceGate {
				after := *ws
				if err := replaySettings(releaseFields, &after.OwnRelease, &after.stored.release, defaultReleaseSettings, settings, own); err != nil {
					return err
				}
				d.fillReleaseSlotsAs(after)
			}
		}
		return nil
	})
}

// fillReleaseSlotsAs fills free release slots under after's settings, which d.s does not hold until the decision commits.
func (d *decider) fillReleaseSlotsAs(after Workstream) {
	current := d.s.Workstreams[after.Name]
	d.s.Workstreams[after.Name] = &after
	defer func() { d.s.Workstreams[after.Name] = current }()
	d.fillReleaseSlots(after.Name, after.Limits().Release-d.s.StageUsage(after.Name).Release)
}

func (d *decider) releaseRequired(it *Item) bool {
	return d.s.releaseRequired(it)
}

func (s *State) releaseRequired(it *Item) bool {
	if s.deployOn(it.Workstream) || !s.usesStage(it.Workstream, StageRelease) || it.Skipped(StageRelease) || s.finishesWithRelease(it) {
		return false
	}
	switch s.Workstreams[it.Workstream].ReleaseSettings().ClaimTiers {
	case "none":
		return false
	case "all":
		return true
	default:
		return it.needsRelease()
	}
}

func (s *State) sliceGate(workstream string) bool {
	ws := s.Workstreams[workstream]
	return ws != nil && ws.UsesStage(StageRelease) && ws.ReleaseSettings().SliceGate
}

func (s *State) pendingSliceReleases(it *Item) []*Slice {
	var pending []*Slice
	for _, sl := range s.itemSlices(it.ID) {
		if sl.ReleasePending {
			pending = append(pending, sl)
		}
	}
	return pending
}

// keepsReleaseSlot reports whether a held slot that a pending slice release or the slice gate needs must survive withdrawing the approval of slice withdrawn.
func (s *State) keepsReleaseSlot(it *Item, withdrawn string) bool {
	return s.keepsReleaseSlotUnder(it, withdrawn, true)
}

// keepsReleaseSlotUnder with early false applies the rule from before release-gated items could land before their
// dependents, where only a Release slice's merge needs the slot.
func (s *State) keepsReleaseSlotUnder(it *Item, withdrawn string, early bool) bool {
	if !it.HoldsRelease {
		return false
	}
	if !it.SliceReleaseSlot && !s.sliceGate(it.Workstream) {
		return len(s.pendingSliceReleases(it)) > 0
	}
	return s.releaseSlotNeededUnder(it, withdrawn, early)
}

func (s *State) releaseSlotNeeded(it *Item, skip string) bool {
	return s.releaseSlotNeededUnder(it, skip, true)
}

func (s *State) releaseSlotNeededUnder(it *Item, skip string, early bool) bool {
	required := s.releaseRequired(it)
	for _, sib := range s.itemSlices(it.ID) {
		if sib.ID != skip && (sib.ReleasePending || (required && sib.Status == SliceMerged) || (sib.Status == SliceApproved && (early || sib.Release) && s.mergeNeedsReleaseSlot(sib, it))) {
			return true
		}
	}
	return false
}

func (s *State) clearWaitsOn(sl *Slice) {
	for _, sibling := range s.itemSlices(sl.ItemID) {
		if slices.Contains(sibling.WaitsOn, sl.ID) {
			sibling.WaitsOn = without(sibling.WaitsOn, sl.ID)
		}
	}
}

func (s *State) sliceWaitsFor(sl *Slice) []string {
	var waits []string
	for _, id := range sl.WaitsOn {
		if dep := s.Slices[id]; dep != nil && dep.Status == SliceMerged && dep.ReleasePending {
			waits = append(waits, "release of "+id)
		}
	}
	return waits
}

func (d *decider) mergeNeedsReleaseSlot(sl *Slice, it *Item) bool {
	return d.s.mergeNeedsReleaseSlot(sl, it)
}

func (s *State) mergeNeedsReleaseSlot(sl *Slice, it *Item) bool {
	if !s.sliceGate(it.Workstream) {
		return false
	}
	return sl.Release || (s.releaseRequired(it) && s.landsBeforeDependents(it) && s.landsAhead(sl, it))
}

func (s *State) landsAhead(sl *Slice, it *Item) bool {
	ahead := false
	for _, id := range it.Slices {
		sib := s.Slices[id]
		if id == sl.ID || sib.Status == SliceApproved || sib.Status == SliceMerged || sib.Status == SliceDropped {
			continue
		}
		if !WaitsBehind(sib, sl.ID, func(id string) *Slice { return s.Slices[id] }) {
			return false
		}
		ahead = true
	}
	return ahead
}

func (d *decider) holdsReleaseSlot(it *Item) bool {
	return it.HoldsRelease || d.heldReleaseSlots[it.ID]
}

func (d *decider) holdReleaseSlot(it *Item) {
	if d.holdsReleaseSlot(it) || d.holdRelease || d.s.StageUsage(it.Workstream).Release+len(d.heldReleaseSlots) >= d.s.Workstreams[it.Workstream].Limits().Release {
		return
	}
	d.takeReleaseSlot(it)
}

// releaseSlotIdle reports whether a slot an executing item took under the slice gate is no longer needed once skip is set aside.
func (d *decider) releaseSlotIdle(it *Item, skip string) bool {
	return it.SliceReleaseSlot && it.HoldsRelease && it.Status == ItemExecuting && !d.s.releaseSlotNeeded(it, skip)
}

func (d *decider) freeReleaseSlot(it *Item) {
	d.emit(EvReleaseSlotFreed, itemRef{ItemID: it.ID})
	d.fillReleaseSlot(it.Workstream)
}

func (s *State) sliceReleased(sl *Slice) {
	sl.ReleasePending, sl.Released, sl.ReleaseFailure = false, true, ""
	s.clearWaitsOn(sl)
}

type sliceReleaseDone struct {
	ItemID  string `json:"item_id"`
	SliceID string `json:"slice_id"`
	By      string `json:"by"`
	FlagID  string `json:"flag_id,omitempty"`
}

func (d *decider) finishSliceRelease(it *Item, sl *Slice) {
	for _, other := range d.s.pendingSliceReleases(it) {
		if other.ID != sl.ID {
			return
		}
	}
	// The gate's own slot hold makes releaseRequired true for a planned-release item; judge it as the ungated item that holds none.
	if it.Status != ItemExecuting || (d.releaseRequired(it) && !d.s.plannedReleaseFinishes(it)) {
		return
	}
	finished := true
	for _, sib := range d.s.itemSlices(it.ID) {
		if sib.Status != SliceMerged && sib.Status != SliceDropped {
			finished = false
			if sib.Status == SliceApproved && d.mergeNeedsReleaseSlot(sib, it) {
				return
			}
		}
	}
	if finished && d.s.plannedReleaseFinishes(it) && !d.s.deployOn(it.Workstream) {
		d.awaitPlannedRelease(it)
	} else if finished {
		d.finishMerged(it, d.s.droppedSlices(it, ""))
		if it.HoldsRelease {
			d.fillReleaseSlot(it.Workstream)
		}
	} else if it.HoldsRelease {
		d.freeReleaseSlot(it)
	}
}

func (d *decider) closeSliceReleaseRuns(it *Item, reason string) {
	for _, sl := range d.s.itemSlices(it.ID) {
		if sl.ReleaseRunID != "" {
			d.emit(EvRunClosed, runClosed{RunID: sl.ReleaseRunID, Reason: CloseSuperseded})
		}
	}
	for _, pending := range d.s.pendingSliceReleases(it) {
		d.closeOpenFlags(Subject{Kind: SubjectSlice, ID: pending.ID}, "", reason)
	}
}

func errorMessage(err error) string {
	var flowErr *Error
	if errors.As(err, &flowErr) {
		return flowErr.Message
	}
	return err.Error()
}

func (d *decider) wantsReleaseSlot(it *Item) bool {
	return !d.heldReleaseSlots[it.ID] && d.s.wantsReleaseSlot(it)
}

// wantsReleaseSlot reports whether an executing item that holds no Release slot competes for one: a slice release is
// pending, or an approved slice can merge only while the item holds a slot.
func (s *State) wantsReleaseSlot(it *Item) bool {
	if it.Status != ItemExecuting || it.HoldsRelease {
		return false
	}
	if len(s.pendingSliceReleases(it)) > 0 {
		return true
	}
	for _, sl := range s.itemSlices(it.ID) {
		if sl.Status == SliceApproved && s.mergeNeedsReleaseSlot(sl, it) {
			return true
		}
	}
	return false
}

func sliceReleaseFailureQuestion(sl *Slice, reason string) string {
	return fmt.Sprintf("Release of slice %s failed: %s. Its dependents keep waiting. Choose how to continue: %s. Answer with --choice CHOICE; a plain answer runs the slice release again.",
		sl.ID, reason, strings.Join(SliceReleaseChoices, ", "))
}

type ReleaseWait struct {
	Kind   string    `json:"kind"`
	RunID  string    `json:"run_id,omitempty"`
	Runner string    `json:"runner,omitempty"`
	FlagID string    `json:"flag_id,omitempty"`
	Owner  string    `json:"owner,omitempty"`
	WakeAt time.Time `json:"wake_at,omitzero"`
	Link   string    `json:"link,omitempty"`
	Text   string    `json:"text"`
}

type ReleaseWaitRef struct {
	Kind   string `json:"kind"`
	RunID  string `json:"run_id,omitempty"`
	FlagID string `json:"flag_id,omitempty"`
}

func (wait ReleaseWait) Ref() ReleaseWaitRef {
	return ReleaseWaitRef{Kind: wait.Kind, RunID: wait.RunID, FlagID: wait.FlagID}
}

func (s *State) releaseWait(it *Item) *ReleaseWait {
	if pending := s.pendingSliceReleases(it); len(pending) > 0 && it.Status == ItemExecuting {
		return &ReleaseWait{Kind: "slice", Text: "Waiting on the release of slice " + pending[0].ID}
	}
	if it.Status == ItemReleasing && !it.ReleaseWake.IsZero() && it.ReleaseRunID == "" {
		wake := it.ReleaseWake.UTC().Format(time.RFC3339)
		wait := &ReleaseWait{Kind: ReleaseWaitWaiting, WakeAt: it.ReleaseWake, Text: "Release is waiting; it can be claimed again from " + wake}
		if ws := s.Workstreams[it.Workstream]; !it.HoldsRelease && ws != nil && s.StageUsage(it.Workstream).Release >= ws.Limits().Release {
			wait.Text = "Release is waiting for a free Release slot; it is offered the next one freed from " + wake
		}
		if last := it.LastRelease; last != nil {
			wait.Link = last.Link
			if last.Summary != "" {
				wait.Text += ": " + last.Summary
			}
		}
		return wait
	}
	if !it.HoldsRelease || it.Status != ItemReleasing {
		return nil
	}
	for _, id := range it.Slices {
		if s.Slices[id].Status != SliceMerged && s.Slices[id].Status != SliceDropped {
			return nil
		}
	}
	if pending := s.pendingSliceReleases(it); len(pending) > 0 {
		return &ReleaseWait{Kind: "slice", Text: "Waiting on the release of slice " + pending[0].ID}
	}
	if run := s.Runs[it.ReleaseRunID]; run != nil && !run.Closed {
		return &ReleaseWait{Kind: "run", RunID: run.ID, Runner: run.RunnerID, Text: fmt.Sprintf("Release run %s by %s", run.ID, run.RunnerID)}
	}
	if flag := s.Flags[it.ReleaseSignoff]; flag != nil && !flag.Closed {
		return &ReleaseWait{Kind: "verify", FlagID: flag.ID, Owner: flag.Owner, Text: fmt.Sprintf("Verify ask %s waiting on %s", flag.ID, flag.Owner)}
	}
	if reason := s.releaseBlock(it); reason != "" {
		return &ReleaseWait{Kind: "blocked", Text: "Release cannot be claimed: " + reason}
	}
	return &ReleaseWait{Kind: "unclaimed", Text: "No release runner is dispatching for this workstream"}
}

func ReleaseSliceIDs(ids []string, dropped func(id string) bool) []string {
	var out []string
	for _, id := range ids {
		if !dropped(id) {
			out = append(out, id)
		}
	}
	if len(out) == 0 {
		return ids
	}
	return out
}

func (s *State) releaseBlock(it *Item) string {
	ids := ReleaseSliceIDs(it.Slices, func(id string) bool { return s.Slices[id] != nil && s.Slices[id].Status == SliceDropped })
	for _, id := range ids {
		if sl := s.Slices[id]; sl == nil || sl.PR == nil {
			return fmt.Sprintf("release slice %s has no PR", id)
		}
	}
	return ""
}

type ReleaseClaimRequest struct {
	Runner     string `json:"runner_id"`
	Workstream string `json:"workstream,omitempty"`
	Item       string `json:"item_id,omitempty"`
	Assigned   bool   `json:"assigned,omitempty"`
}

type ReleaseClaim = ItemClaim

func ReleaseClaimFrom(r Result) (ReleaseClaim, bool) {
	return itemClaimFrom(r, EvReleaseClaimed, "release")
}

func releaseClaimBand(it *Item) int {
	switch {
	case it.ReleaseStalls >= releaseResumeLimit:
		return 2
	case it.ReleaseAttempts == 0:
		return 1
	default:
		return 0
	}
}

func (e *Engine) ClaimRelease(ctx context.Context, actor, requestID string, req ReleaseClaimRequest) (Result, error) {
	ctx = e.requirePermission(ctx, "claim", Subject{Kind: SubjectItem, ID: req.Item}, req.Workstream)
	return e.executeClaim(ctx, actor, requestID, req.Workstream, EvReleaseClaimed, func(d *decider) error {
		if req.Runner == "" {
			return fail(CodeInvalid, "runner ID is required")
		}
		if req.Workstream != "" && d.s.Workstreams[req.Workstream] == nil {
			return errUnknown("workstream", req.Workstream)
		}
		if req.Workstream != "" && !d.s.usesStage(req.Workstream, StageRelease) {
			return fail(CodeConflict, "workstream %s does not use the Release stage", req.Workstream)
		}
		eligible := func(it *Item) error {
			if req.Workstream != "" && it.Workstream != req.Workstream {
				return fail(CodeConflict, "item %s is in workstream %s", it.ID, it.Workstream)
			}
			if !d.s.usesStage(it.Workstream, StageRelease) {
				return fail(CodeConflict, "workstream %s does not use the Release stage", it.Workstream)
			}
			if pending := d.s.pendingSliceReleases(it); len(pending) > 0 && (it.Status == ItemExecuting || it.Status == ItemReleasing) {
				return fail(CodeConflict, "item %s waits on the release of slice %s", it.ID, pending[0].ID)
			}
			woken := it.Status == ItemReleasing && !it.ReleaseWake.IsZero()
			if woken && d.now.Before(it.ReleaseWake) {
				return fail(CodeConflict, "item %s waits to release until %s", it.ID, it.ReleaseWake.UTC().Format(time.RFC3339))
			}
			if woken && !it.HoldsRelease && d.s.StageUsage(it.Workstream).Release >= d.s.Workstreams[it.Workstream].Limits().Release {
				return fail(CodeConflict, "item %s waits for a free release slot", it.ID)
			}
			if it.Status != ItemReleasing || (!it.HoldsRelease && !woken) {
				return fail(CodeConflict, "item %s is %s and does not hold a release slot", it.ID, it.Status)
			}
			for _, sl := range d.s.itemSlices(it.ID) {
				if sl.Status != SliceMerged && sl.Status != SliceDropped {
					return fail(CodeConflict, "slice %s of item %s has not merged", sl.ID, it.ID)
				}
			}
			if it.ReleaseRunID != "" {
				return fail(CodeConflict, "item %s has release run %s", it.ID, it.ReleaseRunID)
			}
			if reason := d.s.releaseBlock(it); reason != "" {
				return fail(CodeConflict, "item %s cannot be released: %s", it.ID, reason)
			}
			for _, flag := range d.s.openFlagsFor(Subject{Kind: SubjectItem, ID: it.ID}) {
				if req.Item == "" || flag.ID != it.ReleaseFailure {
					return fail(CodeConflict, "item %s waits on ask %s", it.ID, flag.ID)
				}
			}
			if message := assignmentBlock(it, req.Runner, req.Assigned); message != "" {
				return fail(CodeConflict, "%s", message)
			}
			return nil
		}
		sliceEligible := func(it *Item, sl *Slice) error {
			if req.Workstream != "" && it.Workstream != req.Workstream {
				return fail(CodeConflict, "item %s is in workstream %s", it.ID, it.Workstream)
			}
			if !it.HoldsRelease {
				return fail(CodeConflict, "item %s does not hold a release slot", it.ID)
			}
			if sl.ReleaseRunID != "" {
				return fail(CodeConflict, "slice %s has release run %s", sl.ID, sl.ReleaseRunID)
			}
			for _, flag := range d.s.openFlagsFor(Subject{Kind: SubjectSlice, ID: sl.ID}) {
				if flag.Ask.Valid() {
					return fail(CodeConflict, "slice %s waits on ask %s", sl.ID, flag.ID)
				}
			}
			for _, flag := range d.s.openFlagsFor(Subject{Kind: SubjectItem, ID: it.ID}) {
				return fail(CodeConflict, "item %s waits on ask %s", it.ID, flag.ID)
			}
			if message := assignmentBlock(it, req.Runner, req.Assigned); message != "" {
				return fail(CodeConflict, "%s", message)
			}
			return nil
		}
		pendingTarget := func(it *Item) (*Slice, error) {
			if it.Status != ItemExecuting && it.Status != ItemReleasing {
				return nil, nil
			}
			var first error
			for _, sl := range d.s.pendingSliceReleases(it) {
				err := sliceEligible(it, sl)
				if err == nil {
					return sl, nil
				}
				if first == nil {
					first = fail(CodeConflict, "item %s waits on the release of slice %s: %s", it.ID, sl.ID, errorMessage(err))
				}
			}
			return nil, first
		}
		var it *Item
		var target *Slice
		if req.Item != "" {
			it = d.s.Items[req.Item]
			if it == nil {
				return errUnknown("item", req.Item)
			}
			sl, err := pendingTarget(it)
			if err != nil {
				return err
			}
			if target = sl; target == nil {
				if err := eligible(it); err != nil {
					return err
				}
			}
		} else {
			type candidate struct {
				it *Item
				sl *Slice
			}
			var candidates []candidate
			for _, item := range d.s.Items {
				if !d.mayContribute(ctx, item.Workstream) {
					continue
				}
				if sl, _ := pendingTarget(item); sl != nil {
					candidates = append(candidates, candidate{item, sl})
				} else if eligible(item) == nil {
					candidates = append(candidates, candidate{it: item})
				}
			}
			if len(candidates) == 0 {
				return fail(CodeNoWork, "no eligible release items")
			}
			sort.Slice(candidates, func(i, j int) bool {
				a, b := candidates[i].it, candidates[j].it
				if aBand, bBand := releaseClaimBand(a), releaseClaimBand(b); aBand != bBand {
					return aBand < bBand
				}
				if a.Rank != b.Rank {
					return a.Rank < b.Rank
				}
				return a.ID < b.ID
			})
			it, target = candidates[0].it, candidates[0].sl
		}
		pin, err := e.claimSkill(ctx)
		if err != nil {
			return err
		}
		runID := d.nextRunID()
		if target != nil {
			runAs, assignedTo, assignedBy := d.s.claimIdentity(it)
			d.emit(EvReleaseClaimed, itemClaimed{SkillPin: pin, BundleHash: claimBundleHash("release", it.Workstream, target.ID, pin), Dispatcher: DispatcherFrom(ctx), TokenHash: d.issueRunToken(runID), RunAs: runAs, AssignedTo: assignedTo, AssignedBy: assignedBy, Workstream: it.Workstream, RunID: runID, ItemID: it.ID, SliceID: target.ID, RunnerID: req.Runner, LeaseUntil: d.now.Add(d.cfg.Lease)})
			return nil
		}
		if f := d.s.Flags[it.ReleaseFailure]; f != nil && !f.Closed {
			d.emit(EvFlagResolved, flagResolved{FlagID: f.ID, Answer: "superseded by release claim " + runID, Resolution: flagClosedWithoutAnswer})
		}
		if !it.HoldsRelease {
			d.emit(EvReleaseSlotTaken, itemRef{ItemID: it.ID})
		}
		runAs, assignedTo, assignedBy := d.s.claimIdentity(it)
		d.emit(EvReleaseClaimed, itemClaimed{SkillPin: pin, BundleHash: claimBundleHash("release", it.Workstream, it.ID, pin), Dispatcher: DispatcherFrom(ctx), TokenHash: d.issueRunToken(runID), RunAs: runAs, AssignedTo: assignedTo, AssignedBy: assignedBy, Workstream: it.Workstream, RunID: runID, ItemID: it.ID, RunnerID: req.Runner, LeaseUntil: d.now.Add(d.cfg.Lease)})
		return nil
	})
}

const (
	ReleaseOutcomeWaiting     = string(VerdictWaiting)
	ReleaseOutcomeNeedsPerson = string(VerdictNeedsPerson)
	ReleaseWaitWaiting        = "waiting"
)

type ReleaseReport struct {
	Outcome  string         `json:"outcome"`
	Summary  string         `json:"summary,omitempty"`
	Evidence string         `json:"evidence,omitempty"`
	Reason   string         `json:"reason,omitempty"`
	Ask      string         `json:"ask,omitempty"`
	Link     string         `json:"link,omitempty"`
	Wake     *WakeCondition `json:"wake,omitempty"`
}

func (p ReleaseReport) Validate() error {
	for _, field := range []struct{ name, text string }{{"summary", p.Summary}, {"evidence", p.Evidence}, {"reason", p.Reason}, {"ask", p.Ask}} {
		if ValidateReplyNotes([]ReviewReply{{Note: field.text}}) != nil {
			return fail(CodeInvalid, "release %s must be single-line text of at most 500 bytes", field.name)
		}
		if HoldsRunToken(field.text) {
			return fail(CodeInvalid, "release %s must not contain a run credential", field.name)
		}
	}
	if checkDeployLink("link", p.Link) != nil {
		return fail(CodeInvalid, "release link must be an absolute HTTP(S) URL without credentials of at most 500 bytes")
	}
	switch p.Outcome {
	case "released":
		evidence, err := url.Parse(p.Evidence)
		if strings.TrimSpace(p.Summary) == "" || err != nil || evidence.Hostname() == "" || evidence.User != nil || (evidence.Scheme != "https" && evidence.Scheme != "http") {
			return fail(CodeInvalid, "a released outcome needs a summary and an absolute HTTP(S) evidence URL without credentials")
		}
	case "failed":
		if strings.TrimSpace(p.Reason) == "" {
			return fail(CodeInvalid, "a failed outcome needs a reason")
		}
	case ReleaseOutcomeWaiting:
		if err := checkWake(p.Wake, "a waiting outcome"); err != nil {
			return err
		}
	case ReleaseOutcomeNeedsPerson:
		if strings.TrimSpace(p.Ask) == "" {
			return fail(CodeInvalid, "a needs_person outcome needs an ask for the owner")
		}
	default:
		return fail(CodeInvalid, "release outcome must be released, failed, waiting or needs_person")
	}
	if p.Wake != nil && p.Outcome != ReleaseOutcomeWaiting {
		return fail(CodeInvalid, "only a waiting outcome carries a wake condition")
	}
	if p.Ask != "" && p.Outcome != ReleaseOutcomeNeedsPerson {
		return fail(CodeInvalid, "only a needs_person outcome carries an ask")
	}
	if p.Link != "" && p.Outcome != ReleaseOutcomeWaiting && p.Outcome != ReleaseOutcomeNeedsPerson {
		return fail(CodeInvalid, "only a waiting or needs_person outcome carries a link")
	}
	return nil
}

// ValidateAt checks the report as Validate does and also that a wake condition falls in the window allowed at now.
func (p ReleaseReport) ValidateAt(now time.Time) error {
	if err := p.Validate(); err != nil {
		return err
	}
	if p.Wake != nil {
		if _, err := p.Wake.resolve(now); err != nil {
			return err
		}
	}
	return nil
}

func (p ReleaseReport) paused() bool {
	return p.Outcome == ReleaseOutcomeWaiting || p.Outcome == ReleaseOutcomeNeedsPerson
}

type releaseReported struct {
	RunID   string    `json:"run_id"`
	ItemID  string    `json:"item_id"`
	SliceID string    `json:"slice_id,omitempty"`
	FlagID  string    `json:"flag_id,omitempty"`
	Source  string    `json:"source,omitempty"`
	WakeAt  time.Time `json:"wake_at,omitzero"`
	ReleaseReport
}

type ReleaseOutcome struct {
	ReleaseReport
	At time.Time `json:"at"`
}

type releaseDone struct {
	DroppedSlices  []string        `json:"dropped_slices,omitempty"`
	ItemID         string          `json:"item_id"`
	By             string          `json:"by"`
	RunID          string          `json:"run_id,omitempty"`
	Signoff        string          `json:"signoff,omitempty"`
	SignoffLink    string          `json:"signoff_link,omitempty"`
	PlannedRelease string          `json:"planned_release,omitempty"`
	ExpectedWait   *ReleaseWaitRef `json:"expected_wait,omitempty"`
}

func (e *Engine) ReportRelease(ctx context.Context, actor, requestID, runID string, report ReleaseReport) (Result, error) {
	return e.ReportReleaseWithConfirmation(ctx, actor, requestID, runID, report, false)
}

func (e *Engine) ReportReleaseWithConfirmation(ctx context.Context, actor, requestID, runID string, report ReleaseReport, remoteTerminated bool) (Result, error) {
	ctx = e.requirePermission(ctx, "run", Subject{ID: runID}, "")
	return e.execute(ctx, actor, requestID, func(d *decider) error {
		r, err := d.openRun(runID)
		if err != nil {
			return err
		}
		if r.Stage != "release" {
			return fail(CodeConflict, "run %s is not a release run", r.ID)
		}
		if r.ReleaseSlice != "" {
			return d.reportSliceRelease(ctx, r, report, remoteTerminated)
		}
		it := d.s.Items[r.ItemID]
		if it == nil || it.ReleaseRunID != r.ID {
			return fail(CodeConflict, "release run %s no longer holds item %s", r.ID, r.ItemID)
		}
		if err := report.ValidateAt(d.now); err != nil {
			return err
		}
		var wakeAt time.Time
		if report.Wake != nil {
			if wakeAt, err = report.Wake.resolve(d.now); err != nil {
				return err
			}
		}
		var flag flagRaised
		switch {
		case report.Outcome == "failed":
			report.Summary = ""
			flag.Ask = AskDecide
			flag.Question = releaseFailureQuestion(it, report.Reason)
		case report.paused():
			report.Reason = ""
			if report.Outcome == ReleaseOutcomeNeedsPerson && !d.s.deployOpenFlag(it) {
				flag.Ask = AskDecide
				flag.Question = releaseNeedsPersonQuestion(it, report)
			}
		default:
			report.Reason = ""
			if it.needsRelease() {
				flag.Ask, flag.Answerer = AskVerify, AnswererItemOwner
				flag.CriteriaRevision = it.CriteriaRevision
				flag.Question = fmt.Sprintf("Release of %s reported: %s (%s). Answer %q to finish; other answers are refused.", it.ID, report.Summary, report.Evidence, SignoffAnswer)
				flag.Question += fmt.Sprintf(" Criteria revision %d: %q", it.CriteriaRevision, it.Criteria)
				if it.CriteriaRevisedBy != "" {
					flag.Question += fmt.Sprintf(" Revised by %s: %s", it.CriteriaRevisedBy, it.CriteriaRevisedReason)
				}
			}
		}
		if flag.Ask != "" {
			flag.FlagID, flag.Subject, flag.Owner = d.nextFlagID(), Subject{Kind: SubjectItem, ID: it.ID}, it.Owner
		}
		source := proposalClaimant
		if d.runGrant.RunID == r.ID {
			source = proposalRun
		}
		d.emit(EvReleaseReported, releaseReported{RunID: r.ID, ItemID: it.ID, FlagID: flag.FlagID, Source: source, WakeAt: wakeAt, ReleaseReport: report})
		d.emit(EvRunClosed, runClosed{RunID: r.ID, Reason: CloseReported, RemoteTerminated: confirmedDispatcherTermination(ctx, r, remoteTerminated, true)})
		switch {
		case flag.Ask != "":
			d.emit(EvFlagRaised, flag)
		case report.Outcome == ReleaseOutcomeWaiting:
			if it.HoldsRelease {
				d.freeReleaseSlot(it)
			}
		case report.paused():
		default:
			d.finishRelease(it, r.ID, "", "", nil)
		}
		return nil
	})
}

func releaseNeedsPersonQuestion(it *Item, report ReleaseReport) string {
	question := fmt.Sprintf("Release of %s needs you: %s", it.ID, report.Ask)
	if report.Link != "" {
		question += " (" + report.Link + ")"
	}
	return question + ". Answer when it can go on; the release is then claimed again."
}

func (d *decider) reportSliceRelease(ctx context.Context, r *Run, report ReleaseReport, remoteTerminated bool) error {
	it, sl := d.s.Items[r.ItemID], d.s.Slices[r.ReleaseSlice]
	if it == nil || sl == nil || sl.ReleaseRunID != r.ID {
		return fail(CodeConflict, "release run %s no longer holds slice %s", r.ID, r.ReleaseSlice)
	}
	if err := report.Validate(); err != nil {
		return err
	}
	if report.paused() {
		return fail(CodeInvalid, "the release of slice %s reports released or failed; %s is for item releases", sl.ID, report.Outcome)
	}
	if it.Status != ItemExecuting && it.Status != ItemReleasing {
		return fail(CodeConflict, "item %s is %s; the release of slice %s can no longer be reported", it.ID, it.Status, sl.ID)
	}
	var flag flagRaised
	if report.Outcome == "failed" {
		report.Summary = ""
		flag = flagRaised{FlagID: d.nextFlagID(), Subject: Subject{Kind: SubjectSlice, ID: sl.ID}, Ask: AskDecide, Owner: it.Owner, Question: sliceReleaseFailureQuestion(sl, report.Reason)}
	} else {
		report.Reason = ""
	}
	source := proposalClaimant
	if d.runGrant.RunID == r.ID {
		source = proposalRun
	}
	d.emit(EvReleaseReported, releaseReported{RunID: r.ID, ItemID: it.ID, SliceID: sl.ID, FlagID: flag.FlagID, Source: source, ReleaseReport: report})
	d.emit(EvRunClosed, runClosed{RunID: r.ID, Reason: CloseReported, RemoteTerminated: confirmedDispatcherTermination(ctx, r, remoteTerminated, true)})
	if flag.Ask != "" {
		d.emit(EvFlagRaised, flag)
	} else {
		d.finishSliceRelease(it, sl)
	}
	return nil
}

func (d *decider) finishRelease(it *Item, runID, signoff, signoffLink string, expected *ReleaseWaitRef) {
	d.emit(EvReleaseDone, releaseDone{ItemID: it.ID, By: d.actor, RunID: runID, Signoff: signoff, SignoffLink: signoffLink, ExpectedWait: expected, DroppedSlices: d.s.droppedSlices(it, "")})
	if it.HoldsRelease || it.ReleaseWake.IsZero() {
		d.fillReleaseSlot(it.Workstream)
	}
}

type ReleaseAttempt struct {
	RunID             string      `json:"run_id"`
	Runner            string      `json:"runner"`
	ClaimedAt         time.Time   `json:"claimed_at"`
	ClosedAt          time.Time   `json:"closed_at"`
	FailureResolution *HistoryAsk `json:"failure_resolution,omitempty"`
	GiveUpReason      string      `json:"give_up_reason,omitempty"`
	ActNext           string      `json:"act_next,omitempty"`
	ReleaseReport
}

type ReleaseHistory struct {
	Attempts []ReleaseAttempt `json:"attempts"`
}

func (s *State) ReleaseHistoryOf(itemID string) (ReleaseHistory, bool) {
	it := s.Items[itemID]
	if it == nil {
		return ReleaseHistory{Attempts: []ReleaseAttempt{}}, false
	}
	return s.releaseHistory(func(run *Run) bool { return run.ItemID == it.ID && run.ReleaseSlice == "" }), true
}

func (s *State) SliceReleaseHistoryOf(sliceID string) (ReleaseHistory, bool) {
	if s.Slices[sliceID] == nil {
		return ReleaseHistory{Attempts: []ReleaseAttempt{}}, false
	}
	return s.releaseHistory(func(run *Run) bool { return run.ReleaseSlice == sliceID }), true
}

func (s *State) releaseHistory(match func(*Run) bool) ReleaseHistory {
	h := ReleaseHistory{Attempts: []ReleaseAttempt{}}
	for _, run := range s.Runs {
		if run.Stage != "release" || !run.Closed || !match(run) {
			continue
		}
		attempt := ReleaseAttempt{RunID: run.ID, Runner: run.RunnerID, ClaimedAt: run.StartedAt, ClosedAt: run.ClosedAt}
		attempt.GiveUpReason, attempt.ActNext = s.giveUpOf(run.ID)
		if run.ReleaseOutcome != nil {
			attempt.ReleaseReport = run.ReleaseOutcome.ReleaseReport
		}
		if f := s.Flags[run.ReleaseFailure]; f != nil && f.Closed {
			attempt.FailureResolution = &HistoryAsk{ID: f.ID, Type: f.Ask, Question: f.Question, Answer: f.Answer, AnsweredBy: f.AnsweredBy, AnsweredAt: f.AnsweredAt.UTC()}
		}
		h.Attempts = append(h.Attempts, attempt)
	}
	sort.Slice(h.Attempts, func(i, j int) bool {
		a, b := h.Attempts[i], h.Attempts[j]
		if len(a.RunID) != len(b.RunID) {
			return len(a.RunID) < len(b.RunID)
		}
		return a.RunID < b.RunID
	})
	return h
}

func (s *State) applyReleaseReported(e Event) error {
	var p releaseReported
	if err := json.Unmarshal(e.Data, &p); err != nil {
		return err
	}
	it, run := s.Items[p.ItemID], s.Runs[p.RunID]
	if it == nil {
		return errUnknown("item", p.ItemID)
	}
	if run == nil {
		return errUnknown("run", p.RunID)
	}
	run.ReleaseOutcome = &ReleaseOutcome{ReleaseReport: p.ReleaseReport, At: e.At}
	if p.SliceID != "" {
		sl := s.Slices[p.SliceID]
		if sl == nil {
			return errUnknown("slice", p.SliceID)
		}
		sl.LastRelease, it.ReleaseStalls = run.ReleaseOutcome, 0
		if p.Outcome == "failed" {
			sl.ReleaseFailure, run.ReleaseFailure = p.FlagID, p.FlagID
		} else {
			s.sliceReleased(sl)
		}
		return nil
	}
	it.LastRelease, it.LastReleaseRun = run.ReleaseOutcome, run.ID
	it.ReleaseStalls = 0
	switch {
	case p.Outcome == "failed":
		it.ReleaseFailure, run.ReleaseFailure = p.FlagID, p.FlagID
	case p.Outcome == ReleaseOutcomeWaiting:
		it.ReleaseWake = p.WakeAt
	case p.paused():
	default:
		it.ReleaseSignoff, it.ReleaseReporter = p.FlagID, e.Actor
		it.ReleaseVerified = p.Source == proposalRun || p.Source == ""
	}
	return nil
}
