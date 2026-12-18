package api

import (
	"cmp"
	"net/http"
	"slices"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

type CycleFailedChecksMedians struct {
	Seconds           int64 `json:"seconds"`
	ReworkRunsSeconds int64 `json:"rework_runs_seconds"`
	RerunsSeconds     int64 `json:"reruns_seconds"`
}

type CycleTimeMedians struct {
	TotalSeconds                int64                    `json:"total_seconds"`
	WaitingOnCISeconds          int64                    `json:"waiting_on_ci_seconds"`
	FixingFailedChecks          CycleFailedChecksMedians `json:"fixing_failed_checks"`
	FixingReviewFeedbackSeconds int64                    `json:"fixing_review_feedback_seconds"`
	FixingBaseConflictsSeconds  int64                    `json:"fixing_base_conflicts_seconds"`
	WaitingForReviewerSeconds   int64                    `json:"waiting_for_reviewer_seconds"`
	WaitingForMergeSeconds      int64                    `json:"waiting_for_merge_seconds"`
	OtherSeconds                int64                    `json:"other_seconds"`
	ReviewRounds                int64                    `json:"review_rounds"`
	BaseConflicts               int64                    `json:"base_conflicts"`
}

type WorkstreamCycleTimes struct {
	Workstream string               `json:"workstream"`
	Counts     flow.CycleTimeCounts `json:"counts"`
	Medians    *CycleTimeMedians    `json:"medians,omitempty"`
}

type CycleTimesReport struct {
	Start       *time.Time             `json:"start,omitempty"`
	End         *time.Time             `json:"end,omitempty"`
	Workstreams []WorkstreamCycleTimes `json:"workstreams"`
}

type cyclePeriod struct {
	start, end *time.Time
}

func (p cyclePeriod) contains(at time.Time) bool {
	return !at.IsZero() && (p.start == nil || !at.Before(*p.start)) && (p.end == nil || at.Before(*p.end))
}

func parsePeriodBound(r *http.Request, name string) (*time.Time, error) {
	values, ok := r.URL.Query()[name]
	if !ok {
		return nil, nil
	}
	if len(values) != 1 {
		return nil, &flow.Error{Code: flow.CodeInvalid, Message: name + " may only be given once"}
	}
	at, err := time.Parse(time.RFC3339, values[0])
	if err != nil {
		return nil, &flow.Error{Code: flow.CodeInvalid, Message: name + " must be an RFC 3339 time"}
	}
	at = at.UTC()
	return &at, nil
}

func (s *server) cycleTimes(w http.ResponseWriter, r *http.Request) {
	archived, err := parseArchivedQuery(r)
	if err != nil {
		writeError(w, err)
		return
	}
	values := r.URL.Query()
	ws := values.Get("workstream")
	group, err := parseGroupQuery(r)
	if err != nil {
		writeError(w, err)
		return
	}
	var label string
	if values.Has("label") {
		if label, err = flow.NormaliseLabel(values.Get("label")); err != nil {
			writeError(w, err)
			return
		}
	}
	var period cyclePeriod
	if period.start, err = parsePeriodBound(r, "start"); err != nil {
		writeError(w, err)
		return
	}
	if period.end, err = parsePeriodBound(r, "end"); err != nil {
		writeError(w, err)
		return
	}
	if period.start != nil && period.end != nil && !period.start.Before(*period.end) {
		writeError(w, &flow.Error{Code: flow.CodeInvalid, Message: "start must be before end"})
		return
	}
	report, found := s.cycleTimesReport(boardQueryKey{archived: archived, workstream: ws, group: group, label: label}, period)
	if !found {
		writeError(w, &flow.Error{Code: flow.CodeNotFound, Message: "unknown workstream " + ws})
		return
	}
	writeJSON(w, http.StatusOK, report)
}

func (s *server) cycleTimesReport(query boardQueryKey, period cyclePeriod) (CycleTimesReport, bool) {
	report := CycleTimesReport{Start: period.start, End: period.end, Workstreams: []WorkstreamCycleTimes{}}
	found := false
	s.eng.View(func(st *flow.State) {
		if query.workstream != "" && st.Workstreams[query.workstream] == nil {
			return
		}
		found = true
		measured := map[string][]flow.Slice{}
		for name, ws := range st.Workstreams {
			if (!ws.Archived || query.archived) && (query.workstream == "" || name == query.workstream) && (query.group == "" || slices.Contains(ws.Groups, query.group)) {
				measured[name] = []flow.Slice{}
			}
		}
		for _, sl := range st.Slices {
			kept, ok := measured[sl.Workstream]
			if !ok {
				continue
			}
			if it := st.Items[sl.ItemID]; query.label != "" && (it == nil || !slices.Contains(it.Labels, query.label)) {
				continue
			}
			cycle := st.SliceCycleTime(sl.ID)
			if cycle == nil || (cycle.Split == nil && cycle.Excluded == nil) || !period.contains(cycle.MergedAt) {
				continue
			}
			measured[sl.Workstream] = append(kept, flow.Slice{ID: sl.ID, CycleTime: cycle})
		}
		for name, kept := range measured {
			entry := WorkstreamCycleTimes{Workstream: name}
			if counts := flow.CountCycleTimes(kept); counts != nil {
				entry.Counts = *counts
			}
			entry.Medians = cycleTimeMedians(kept)
			report.Workstreams = append(report.Workstreams, entry)
		}
	})
	slices.SortFunc(report.Workstreams, func(a, b WorkstreamCycleTimes) int { return cmp.Compare(a.Workstream, b.Workstream) })
	return report, found
}

func cycleTimeMedians(measured []flow.Slice) *CycleTimeMedians {
	var splits []flow.CycleSplit
	var counts []flow.CycleCounts
	for _, sl := range measured {
		if c := sl.CycleTime; c.Split != nil && c.Counts != nil {
			splits = append(splits, *c.Split)
			counts = append(counts, *c.Counts)
		}
	}
	if len(splits) == 0 {
		return nil
	}
	part := func(value func(flow.CycleSplit) int64) int64 {
		values := make([]int64, len(splits))
		for i, split := range splits {
			values[i] = value(split)
		}
		return lowerMedian(values)
	}
	count := func(value func(flow.CycleCounts) int) int64 {
		values := make([]int64, len(counts))
		for i, c := range counts {
			values[i] = int64(value(c))
		}
		return lowerMedian(values)
	}
	return &CycleTimeMedians{
		TotalSeconds:       part(func(s flow.CycleSplit) int64 { return s.TotalSeconds }),
		WaitingOnCISeconds: part(func(s flow.CycleSplit) int64 { return s.WaitingOnCISeconds }),
		FixingFailedChecks: CycleFailedChecksMedians{
			Seconds:           part(func(s flow.CycleSplit) int64 { return s.FixingFailedChecks.Seconds }),
			ReworkRunsSeconds: part(func(s flow.CycleSplit) int64 { return s.FixingFailedChecks.ReworkRunsSeconds }),
			RerunsSeconds:     part(func(s flow.CycleSplit) int64 { return s.FixingFailedChecks.RerunsSeconds }),
		},
		FixingReviewFeedbackSeconds: part(func(s flow.CycleSplit) int64 { return s.FixingReviewFeedbackSeconds }),
		FixingBaseConflictsSeconds:  part(func(s flow.CycleSplit) int64 { return s.FixingBaseConflictsSeconds }),
		WaitingForReviewerSeconds:   part(func(s flow.CycleSplit) int64 { return s.WaitingForReviewerSeconds }),
		WaitingForMergeSeconds:      part(func(s flow.CycleSplit) int64 { return s.WaitingForMergeSeconds }),
		OtherSeconds:                part(func(s flow.CycleSplit) int64 { return s.OtherSeconds }),
		ReviewRounds:                count(func(c flow.CycleCounts) int { return c.ReviewRounds }),
		BaseConflicts:               count(func(c flow.CycleCounts) int { return c.BaseConflicts }),
	}
}

func lowerMedian(values []int64) int64 {
	slices.Sort(values)
	return values[(len(values)-1)/2]
}
