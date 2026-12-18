package flow

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

const submittedNoPRTier = 1

type SubmittedNoPRCheck struct {
	FlowHealthCheck
	Threshold string `json:"threshold,omitempty"`
}

type PartialSubmittedNoPRCheck struct {
	PartialFlowHealthCheck
	Threshold *string `json:"threshold,omitempty"`
}

func (c SubmittedNoPRCheck) After() (time.Duration, bool) {
	if c.Threshold == "" || c.Threshold == StageAgeOff {
		return 0, false
	}
	threshold, err := time.ParseDuration(c.Threshold)
	return threshold, err == nil && threshold > 0
}

func (c *PartialSubmittedNoPRCheck) normalise() error {
	if c.Threshold == nil {
		return nil
	}
	normal, err := normaliseStageAgeThreshold(*c.Threshold)
	if err != nil {
		return fail(CodeInvalid, "flow_health.submitted_no_pr.threshold %s", err)
	}
	c.Threshold = &normal
	return nil
}

// SubmittedNoPRFindings reports the workstream's slices that have stayed submitted with no recorded PR for longer
// than the threshold, timed from the slice's move into submitted.
func (s *State) SubmittedNoPRFindings(workstream string, now time.Time) []FlowFinding {
	ws := s.Workstreams[workstream]
	if ws == nil {
		return nil
	}
	threshold, on := ws.FlowHealthSettings().SubmittedNoPR.After()
	if !on {
		return nil
	}
	var findings []FlowFinding
	for _, sl := range s.submittedWithoutPR(workstream) {
		it, mark := s.Items[sl.ItemID], s.sliceMoves[sl.ID]
		if s.intentionallyWaiting(sl, now) {
			continue
		}
		age := now.Sub(mark.At)
		if age <= threshold {
			continue
		}
		findings = append(findings, FlowFinding{
			Check: FlowCheckSubmittedNoPR, Key: sl.ID, Tier: submittedNoPRTier, ItemID: it.ID, Since: mark.At,
			Summary: fmt.Sprintf("%s slice %d submitted %s ago with no PR, threshold %s", stageAgeRef(it), sl.Seq, shortDuration(age), shortDuration(threshold)),
			Details: fmt.Sprintf("Slice %s of item %s was submitted at %s on branch %q and no PR has been recorded for it.",
				sl.ID, it.ID, mark.At.UTC().Format(time.RFC3339), sl.Branch),
		})
	}
	slices.SortFunc(findings, func(a, b FlowFinding) int {
		if c := a.Since.Compare(b.Since); c != 0 {
			return c
		}
		return strings.Compare(a.Key, b.Key)
	})
	return findings
}

// submittedWithoutPR lists the workstream's submitted slices with no recorded PR, whatever flow health's settings.
func (s *State) submittedWithoutPR(workstream string) []*Slice {
	var out []*Slice
	for _, id := range slices.Sorted(maps.Keys(s.Slices)) {
		sl := s.Slices[id]
		if sl.Workstream != workstream || sl.Status != SliceSubmitted || sl.PR != nil {
			continue
		}
		it := s.Items[sl.ItemID]
		if it == nil || it.Source == FlowHealthSource || s.sliceMoves[id].Status != string(SliceSubmitted) {
			continue
		}
		out = append(out, sl)
	}
	return out
}
