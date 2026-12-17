package flow

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	DefaultDropStreakThreshold = 3
	maxDropStreakThreshold     = 100
	dropStreakTier             = 2
	dropStreakDetailRuns       = 10
	dropStreakReasonRunes      = 240
)

func dropStreakDrops(reason string) bool {
	switch reason {
	case CloseReleased, CloseLeaseExpired, CloseSliceDropped:
		return true
	}
	return false
}

func dropStreakEnds(reason string) bool {
	switch reason {
	case CloseReported, CloseSubmitted, CloseProposed, CloseFlagged, CloseSuperseded:
		return true
	}
	return false
}

type dropLineage struct {
	subject string
	itemID  string
	slice   bool
	since   time.Time
	drops   []*Run
}

func (s *State) dropStreakSubject(workstream string, r *Run) (subject, itemID string, slice bool) {
	if id := cmp.Or(r.ReleaseSlice, r.SliceID); id != "" {
		sl := s.Slices[id]
		if sl == nil || sl.Workstream != workstream || sl.Status == SliceDropped || (sl.Status == SliceMerged && !sl.ReleasePending) {
			return "", "", false
		}
		if it := s.Items[sl.ItemID]; it == nil || it.Status == ItemDone || it.Status == ItemDropped {
			return "", "", false
		}
		return id, sl.ItemID, true
	}
	it := s.Items[r.ItemID]
	if it == nil || it.Workstream != workstream || it.Status == ItemDone || it.Status == ItemDropped {
		return "", "", false
	}
	return it.ID, it.ID, false
}

func runNumber(id string) int {
	n, _ := strconv.Atoi(strings.TrimPrefix(id, "R"))
	return n
}

func (s *State) DropStreakFindings(workstream string) []FlowFinding {
	ws := s.Workstreams[workstream]
	if ws == nil {
		return nil
	}
	threshold := ws.FlowHealthSettings().DropStreak.Threshold
	type closedRun struct {
		run     *Run
		lineage *dropLineage
	}
	lineages := map[string]*dropLineage{}
	var runs []closedRun
	for _, r := range s.Runs {
		if !r.Closed || r.Stage == "deploy" {
			continue
		}
		subject, itemID, slice := s.dropStreakSubject(workstream, r)
		if subject == "" {
			continue
		}
		if lineages[subject] == nil {
			lineages[subject] = &dropLineage{subject: subject, itemID: itemID, slice: slice}
		}
		runs = append(runs, closedRun{run: r, lineage: lineages[subject]})
	}
	slices.SortFunc(runs, func(a, b closedRun) int {
		return cmp.Or(a.run.ClosedAt.Compare(b.run.ClosedAt), cmp.Compare(runNumber(a.run.ID), runNumber(b.run.ID)))
	})
	// A superseded close means the work moved on without the run (a hand-proposed plan, a merge during rework), so it
	// ends the streak like a report does.
	for _, c := range runs {
		r, l := c.run, c.lineage
		if l.since.IsZero() {
			l.since = r.StartedAt
		}
		switch {
		case dropStreakDrops(r.ClosedReason):
			l.drops = append(l.drops, r)
		case dropStreakEnds(r.ClosedReason):
			l.drops, l.since = nil, r.ClosedAt
		}
	}
	var findings []FlowFinding
	for _, subject := range slices.Sorted(maps.Keys(lineages)) {
		if l := lineages[subject]; len(l.drops) >= threshold {
			findings = append(findings, l.finding())
		}
	}
	return findings
}

func (l *dropLineage) finding() FlowFinding {
	kind := "item"
	if l.slice {
		kind = "slice"
	}
	summary := fmt.Sprintf("%s %s: runs dropped %d times in a row, no report since %s", kind, l.subject, len(l.drops), l.since.UTC().Format(time.RFC3339))
	shown := l.drops[max(0, len(l.drops)-dropStreakDetailRuns):]
	lines := make([]string, 0, len(shown)+1)
	lines = append(lines, fmt.Sprintf("Latest dropped runs of %s %s (item %s on the board):", kind, l.subject, l.itemID))
	for _, r := range shown {
		line := fmt.Sprintf("- %s %s at %s", r.ID, r.ClosedReason, r.ClosedAt.UTC().Format(time.RFC3339))
		if reason := DisplayGiveUpReason(r.GiveUpReason); reason != "" {
			if runes := []rune(reason); len(runes) > dropStreakReasonRunes {
				reason = string(runes[:dropStreakReasonRunes-1]) + "…"
			}
			line += ": " + reason
		}
		if r.ActNext != "" {
			line += " (act next: " + r.ActNext + ")"
		}
		lines = append(lines, line)
	}
	return FlowFinding{
		Check: FlowCheckDropStreak, Key: l.subject, Summary: summary, Details: strings.Join(lines, "\n"), Tier: dropStreakTier,
		ItemID: l.itemID, Occurrence: l.drops[0].ID,
	}
}
