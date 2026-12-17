package flow

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"
)

const (
	EvWorkstreamBranchCheckSet       = "workstream_branch_check_set"
	EvSubmittedBranchMissingSeen     = "submitted_branch_missing_seen"
	EvSubmittedBranchMissingRaised   = "submitted_branch_missing_raised"
	EvSubmittedBranchMissingCleared  = "submitted_branch_missing_cleared"
	EvSubmittedBranchMissingSentBack = "submitted_branch_missing_sent_back"

	DefaultBranchCheckGrace = 15 * time.Minute
	maxBranchCheckGrace     = 7 * 24 * time.Hour
)

type BranchCheckSettings struct {
	Enabled bool   `json:"enabled"`
	Grace   string `json:"grace"`
}

var defaultBranchCheckSettings = BranchCheckSettings{Enabled: true, Grace: DefaultBranchCheckGrace.String()}

func DefaultBranchCheckSettings() BranchCheckSettings {
	return defaultBranchCheckSettings
}

func (s BranchCheckSettings) GraceDuration() time.Duration {
	grace, err := time.ParseDuration(s.Grace)
	if err != nil || grace <= 0 {
		return DefaultBranchCheckGrace
	}
	return grace
}

type PartialBranchCheck struct {
	Enabled *bool   `json:"enabled,omitempty"`
	Grace   *string `json:"grace,omitempty"`
}

func (p PartialBranchCheck) Check() (string, error) {
	if p.Grace == nil {
		return "", nil
	}
	grace, err := time.ParseDuration(*p.Grace)
	if err != nil || grace < time.Minute || grace > maxBranchCheckGrace {
		return "branch_check.grace", fail(CodeInvalid, "branch_check.grace must be a duration from 1m to %s", maxBranchCheckGrace)
	}
	return "", nil
}

var branchCheckFields = []settingField[PartialBranchCheck, BranchCheckSettings]{
	scalarSetting("branch_check.enabled", func(p *PartialBranchCheck) **bool { return &p.Enabled }, func(s *BranchCheckSettings) *bool { return &s.Enabled }),
	scalarSetting("branch_check.grace", func(p *PartialBranchCheck) **string { return &p.Grace }, func(s *BranchCheckSettings) *string { return &s.Grace }),
}

func (p PartialBranchCheck) empty() bool {
	return !slices.ContainsFunc(branchCheckFields, func(field settingField[PartialBranchCheck, BranchCheckSettings]) bool { return field.present(&p) })
}

func (ws Workstream) BranchCheckSettings() BranchCheckSettings {
	return resolveSettings(branchCheckFields, defaultBranchCheckSettings, ws.settingDefaults().BranchCheck, ws.OwnBranchCheck)
}

type workstreamBranchCheckSet struct {
	Workstream  string             `json:"workstream"`
	BranchCheck PartialBranchCheck `json:"branch_check"`
}

func (e *Engine) SetWorkstreamBranchCheck(ctx context.Context, actor, requestID, workstream string, settings PartialBranchCheck) (Result, error) {
	return e.manage(ctx, actor, requestID, workstream, func(d *decider, ws *Workstream) error {
		if settings.empty() {
			return fail(CodeInvalid, "give at least one branch-check setting")
		}
		if _, err := settings.Check(); err != nil {
			return err
		}
		submitted := resolveSettings(branchCheckFields, BranchCheckSettings{}, settings)
		own := resolveSettings(branchCheckFields, BranchCheckSettings{}, ws.OwnBranchCheck)
		for _, field := range branchCheckFields {
			if field.present(&settings) && (!field.present(&ws.OwnBranchCheck) || !field.equal(&own, &submitted)) {
				d.emit(EvWorkstreamBranchCheckSet, workstreamBranchCheckSet{Workstream: workstream, BranchCheck: settings})
				return nil
			}
		}
		return nil
	})
}

func (ws *Workstream) setBranchCheck(settings PartialBranchCheck) {
	submitted := resolveSettings(branchCheckFields, BranchCheckSettings{}, settings)
	for _, field := range branchCheckFields {
		if field.present(&settings) {
			field.save(&ws.OwnBranchCheck, &submitted)
		}
	}
}

type BranchMissing struct {
	Repo    string    `json:"repo"`
	Branch  string    `json:"branch"`
	Since   time.Time `json:"since"`
	FlagID  string    `json:"flag_id,omitempty"`
	AskedAt time.Time `json:"asked_at,omitzero"`
}

type SubmittedBranchRequest struct {
	SliceID string `json:"slice_id"`
	Repo    string `json:"repo"`
	Branch  string `json:"branch"`
	Present bool   `json:"present"`
}

type submittedBranchMissing struct {
	SliceID string `json:"slice_id"`
	Repo    string `json:"repo"`
	Branch  string `json:"branch"`
	FlagID  string `json:"flag_id,omitempty"`
}

type submittedBranchCleared struct {
	SliceID string `json:"slice_id"`
	Reason  string `json:"reason"`
}

func (sl *Slice) BranchCheckApplies() bool {
	return sl.Status == SliceSubmitted && sl.PR == nil && sl.Adopted == nil && !sl.Rework && sl.Repo != "" && sl.Branch != ""
}

func (sl *Slice) BranchMissingSince() (time.Time, bool) {
	held := sl.BranchMissing
	if held == nil || held.Repo != sl.Repo || held.Branch != sl.Branch {
		return time.Time{}, false
	}
	return held.Since, true
}

func (e *Engine) SubmittedBranchObserved(ctx context.Context, actor, requestID string, req SubmittedBranchRequest) (Result, error) {
	ctx = e.requirePermission(ctx, "github", Subject{}, "")
	return e.execute(ctx, actor, requestID, func(d *decider) error {
		sl := d.s.Slices[req.SliceID]
		if sl == nil {
			return errUnknown("slice", req.SliceID)
		}
		if !sl.BranchCheckApplies() {
			return fail(CodeConflict, "slice %s is not a submitted slice without a PR", sl.ID)
		}
		if req.Repo != sl.Repo || req.Branch != sl.Branch {
			return fail(CodeConflict, "branch read is for %s %s but the slice submitted %s %s", req.Repo, req.Branch, sl.Repo, sl.Branch)
		}
		settings := d.s.Workstreams[sl.Workstream].BranchCheckSettings()
		if req.Present || !settings.Enabled {
			if sl.BranchMissing == nil {
				return fail(CodeConflict, "no missing-branch marker to clear")
			}
			reason := "the branch is present in the repository"
			if !req.Present {
				reason = "the branch check is off"
			}
			d.clearBranchMissing(sl, reason)
			return nil
		}
		since, seen := sl.BranchMissingSince()
		if !seen {
			d.clearBranchMissing(sl, "the slice submitted a different branch")
			d.emit(EvSubmittedBranchMissingSeen, submittedBranchMissing{SliceID: sl.ID, Repo: sl.Repo, Branch: sl.Branch})
			return nil
		}
		if sl.BranchMissing.FlagID != "" {
			return fail(CodeConflict, "already asked about branch %s in %s", sl.Branch, sl.Repo)
		}
		if grace := settings.GraceDuration(); d.now.Sub(since) < grace {
			return fail(CodeConflict, "branch %s has been missing from %s for less than the %s grace", sl.Branch, sl.Repo, grace)
		}
		owner := ""
		if it := d.s.Items[sl.ItemID]; it != nil {
			owner = it.Owner
		}
		question := fmt.Sprintf(
			"Slice %s was submitted on branch %s, but that branch has not been in %s since %s, so Metronome cannot find its PR. "+
				"To correct the submission, push the work to branch %s in %s or open its PR there; Metronome then links it and closes this ask. "+
				"To send the slice back to a runner, answer this ask: the slice returns to Execute for another claim and keeps its history.",
			sl.ID, sl.Branch, sl.Repo, since.UTC().Format(time.RFC3339), sl.Branch, sl.Repo)
		id := d.raiseFlag(Subject{Kind: SubjectSlice, ID: sl.ID}, AskDecide, owner, question)
		d.emit(EvSubmittedBranchMissingRaised, submittedBranchMissing{SliceID: sl.ID, Repo: sl.Repo, Branch: sl.Branch, FlagID: id})
		return nil
	})
}

func (d *decider) clearBranchMissing(sl *Slice, reason string) {
	if sl.BranchMissing == nil {
		return
	}
	if id := sl.BranchMissing.FlagID; id != "" {
		d.closeFlagID(id, "closed: "+reason)
	}
	d.emit(EvSubmittedBranchMissingCleared, submittedBranchCleared{SliceID: sl.ID, Reason: reason})
}

func (d *decider) sendBackMissingBranch(f *Flag) {
	if f.Subject.Kind != SubjectSlice {
		return
	}
	sl := d.s.Slices[f.Subject.ID]
	if sl == nil || sl.BranchMissing == nil || sl.BranchMissing.FlagID != f.ID || !sl.BranchCheckApplies() {
		return
	}
	d.emit(EvSubmittedBranchMissingSentBack, submittedBranchMissing{SliceID: sl.ID, Repo: sl.Repo, Branch: sl.Branch, FlagID: f.ID})
}

func (d *decider) tickBranchMissing() {
	for _, sl := range sortedSlices(d.s) {
		if sl.BranchMissing == nil {
			continue
		}
		if f := d.s.Flags[sl.BranchMissing.FlagID]; f != nil && f.Closed && f.resolution == flagAnswered && sl.BranchCheckApplies() {
			d.sendBackMissingBranch(f)
			continue
		}
		switch {
		case sl.Status == SliceMerged || sl.Status == SliceDropped:
			d.clearBranchMissing(sl, "slice is "+string(sl.Status))
		case sl.PR != nil || sl.Adopted != nil:
			d.clearBranchMissing(sl, "a PR was found for the slice")
		case !sl.BranchCheckApplies():
			d.clearBranchMissing(sl, "slice is no longer waiting for its PR")
		case sl.BranchMissing.Repo != sl.Repo || sl.BranchMissing.Branch != sl.Branch:
			d.clearBranchMissing(sl, "the slice submitted a different branch")
		case !d.s.Workstreams[sl.Workstream].BranchCheckSettings().Enabled:
			d.clearBranchMissing(sl, "the branch check is off")
		case sl.BranchMissing.FlagID != "" && d.flagClosedUnanswered(sl.BranchMissing.FlagID):
			d.clearBranchMissing(sl, "the missing-branch ask closed without an answer")
		}
	}
}

func (d *decider) flagClosedUnanswered(id string) bool {
	f := d.s.Flags[id]
	return f == nil || (f.Closed && f.resolution != flagAnswered)
}

func (s *State) applySubmittedBranch(e Event) error {
	if e.Type == EvWorkstreamBranchCheckSet {
		var p workstreamBranchCheckSet
		if err := json.Unmarshal(e.Data, &p); err != nil {
			return err
		}
		ws := s.Workstreams[p.Workstream]
		if ws == nil {
			return errUnknown("workstream", p.Workstream)
		}
		ws.setBranchCheck(p.BranchCheck)
		return nil
	}
	if e.Type == EvSubmittedBranchMissingCleared {
		var p submittedBranchCleared
		if err := json.Unmarshal(e.Data, &p); err != nil {
			return err
		}
		sl := s.Slices[p.SliceID]
		if sl == nil {
			return errUnknown("slice", p.SliceID)
		}
		sl.BranchMissing = nil
		sl.Version++
		return nil
	}
	var p submittedBranchMissing
	if err := json.Unmarshal(e.Data, &p); err != nil {
		return err
	}
	sl := s.Slices[p.SliceID]
	if sl == nil {
		return errUnknown("slice", p.SliceID)
	}
	switch e.Type {
	case EvSubmittedBranchMissingSeen:
		sl.BranchMissing = &BranchMissing{Repo: p.Repo, Branch: p.Branch, Since: e.At}
	case EvSubmittedBranchMissingRaised:
		if sl.BranchMissing == nil {
			return fmt.Errorf("slice %s has no missing-branch marker", p.SliceID)
		}
		next := *sl.BranchMissing
		next.FlagID, next.AskedAt = p.FlagID, e.At
		sl.BranchMissing = &next
	case EvSubmittedBranchMissingSentBack:
		sl.BranchMissing = nil
		sl.Status, sl.StalledAt = SliceStalled, e.At
		sl.Resume = ResumeAnswered
	}
	sl.Version++
	return nil
}
