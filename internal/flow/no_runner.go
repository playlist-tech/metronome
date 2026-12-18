package flow

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	noRunnerTier = 1
	// Slice IDs are engine-generated (I<n>.<m>), so this many keeps Details well inside the 4000-rune finding limit.
	noRunnerDetailWaiters = 20
)

type stageClaimant struct {
	runner   string
	assigned bool
}

// NoRunnerFindings never counts capacity against a claimant: a full stage, a dispatcher at its concurrency, a paused
// dispatcher and WIP limits are waits, not dead ends. fileDispatchers are the workstream's instance-file dispatchers.
func (s *State) NoRunnerFindings(workstream string, now time.Time, fileDispatchers []DispatcherSpec) []FlowFinding {
	if s.Workstreams[workstream] == nil {
		return nil
	}
	dispatchers, claimants := s.stageClaimants(workstream, StageExecute, fileDispatchers)
	waiters := map[string][]string{}
	for _, b := range s.SliceBlockers(workstream) {
		if b.End == BlockerActionable && b.Kind == BlockerSlice {
			waiters[b.ID] = append(waiters[b.ID], b.SliceID)
		}
	}
	var findings []FlowFinding
	for _, id := range slices.Sorted(maps.Keys(s.Slices)) {
		sl := s.Slices[id]
		if sl.Workstream != workstream || !s.noRunnerCandidate(sl, now) {
			continue
		}
		it := s.Items[sl.ItemID]
		reason := stageClaimReason(it, "Execute", dispatchers, claimants)
		if reason == "" {
			continue
		}
		findings = append(findings, s.noRunnerFinding(it, sl, reason, waiters[sl.ID]))
	}
	slices.SortFunc(findings, func(a, b FlowFinding) int {
		if c := a.Since.Compare(b.Since); c != 0 {
			return c
		}
		return strings.Compare(a.Key, b.Key)
	})
	return findings
}

// stageClaimants lists the stored and instance-file dispatchers of the stage and the runners checked in for it.
func (s *State) stageClaimants(workstream, stage string, fileDispatchers []DispatcherSpec) (int, []stageClaimant) {
	ws := s.Workstreams[workstream]
	dispatchers := 0
	var claimants []stageClaimant
	for _, name := range slices.Sorted(maps.Keys(ws.Dispatchers)) {
		if spec := ws.Dispatchers[name]; spec.Stage == stage {
			dispatchers++
			claimants = append(claimants, stageClaimant{runner: spec.Runner, assigned: spec.Assigned})
		}
	}
	for _, spec := range fileDispatchers {
		if spec.Stage == stage && ws.Dispatchers[spec.Name] == nil {
			dispatchers++
			claimants = append(claimants, stageClaimant{runner: spec.Runner, assigned: spec.Assigned})
		}
	}
	for _, checkIn := range s.checkIns {
		if checkIn.Stage == stage && (checkIn.Workstream == workstream || checkIn.Workstream == "") {
			claimants = append(claimants, stageClaimant{runner: checkIn.Runner})
		}
	}
	return dispatchers, claimants
}

func (s *State) noRunnerCandidate(sl *Slice, now time.Time) bool {
	return s.noRunnerCandidateIgnoringWait(sl, now) && !s.intentionallyWaiting(sl, now)
}

func (s *State) noRunnerCandidateIgnoringWait(sl *Slice, now time.Time) bool {
	it := s.Items[sl.ItemID]
	if it == nil || it.Source == FlowHealthSource || it.Status == ItemDone || it.Status == ItemDropped {
		return false
	}
	if !sl.claimable() || s.heldFromClaim(sl) || s.ReworkStop(sl, now) != "" || s.openAskOn(sl) {
		return false
	}
	_, waiting := s.SliceBlockerOf(sl.ID)
	return !waiting
}

func (s *State) openAskOn(sl *Slice) bool {
	slice, item := Subject{Kind: SubjectSlice, ID: sl.ID}, Subject{Kind: SubjectItem, ID: sl.ItemID}
	it := s.Items[sl.ItemID]
	for _, flag := range s.Flags {
		// The plan gate's auto-approve notice is an acknowledgement, not a gate: it stays open until a slice is claimed.
		if it != nil && it.AutoApproval != nil && flag.ID == it.AutoApproval.NoticeID {
			continue
		}
		if !flag.Closed && !flag.withdrawn && (flag.Subject == slice || flag.Subject == item) {
			return true
		}
	}
	return false
}

func stageClaimReason(it *Item, stage string, dispatchers int, claimants []stageClaimant) string {
	if a := it.Assignment; a != nil {
		if slices.ContainsFunc(claimants, func(c stageClaimant) bool { return c.runner == a.Runner }) {
			return ""
		}
		return fmt.Sprintf("assigned to runner %s, and no %s dispatcher or checked-in runner is %s", a.Runner, stage, a.Runner)
	}
	if slices.ContainsFunc(claimants, func(c stageClaimant) bool { return !c.assigned }) {
		return ""
	}
	if dispatchers > 0 {
		return fmt.Sprintf("unassigned, and every %s dispatcher takes assigned work only", stage)
	}
	return fmt.Sprintf("unassigned, and the workstream has no %s dispatcher", stage)
}

func (s *State) noRunnerFinding(it *Item, sl *Slice, reason string, waiters []string) FlowFinding {
	state := "parked"
	if sl.Status == SliceQueued && sl.HoldsExecute {
		state = "queued"
	}
	since := s.sliceMoves[sl.ID].At
	summary := fmt.Sprintf("%s slice %d %s and %s", stageAgeRef(it), sl.Seq, state, reason)
	details := fmt.Sprintf("Slice %s of item %s has been %s since %s with no unmet dependency, hold or open ask. No Execute dispatcher or runner checked in for Execute would claim it: it is %s.",
		sl.ID, it.ID, sl.Status, since.UTC().Format(time.RFC3339), reason)
	if len(waiters) > 0 {
		summary += fmt.Sprintf("; %d waiting behind it", len(waiters))
		details += " Waiting behind it: " + strings.Join(waiters[:min(len(waiters), noRunnerDetailWaiters)], ", ")
		if more := len(waiters) - noRunnerDetailWaiters; more > 0 {
			details += fmt.Sprintf(" and %d more", more)
		}
		details += "."
	}
	return FlowFinding{Check: FlowCheckNoRunner, Key: sl.ID, Summary: noRunnerSummary(summary), Details: details, Tier: noRunnerTier, ItemID: it.ID, Since: since}
}

func noRunnerSummary(summary string) string {
	if len(summary) <= maxFindingSummaryBytes {
		return summary
	}
	cut := maxFindingSummaryBytes - len("…")
	for cut > 0 && !utf8.RuneStart(summary[cut]) {
		cut--
	}
	return summary[:cut] + "…"
}
