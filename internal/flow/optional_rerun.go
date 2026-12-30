package flow

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"
)

// MaxOptionalRerunChecks bounds the checks, and separately the runs, one optional re-run request may name.
const MaxOptionalRerunChecks = 100

// ValidOptionalRerunCheck reports whether name is a check name an optional re-run request may carry.
func ValidOptionalRerunCheck(name string) bool {
	return strings.TrimSpace(name) != "" && singleLineText(name, 200)
}

// OptionalRerun is a slice's per-head record of the one re-run of its failing optional checks under
// merge.on_optional_red: rerun. It is kept apart from ChecksRerun and ReworkGuard, so it never spends or delays
// their attempts at a head.
type OptionalRerun struct {
	HeadSHA  string    `json:"head_sha"`
	At       time.Time `json:"at"`
	FailedAt time.Time `json:"failed_at,omitzero"`
	Checks   []string  `json:"checks"`
	Runs     []int64   `json:"runs,omitempty"`
}

func (r *OptionalRerun) AtHead(headSHA string) bool { return r != nil && r.HeadSHA == headSHA }

// OptionalRerunRequest names the failing optional checks, and the GitHub Actions runs holding them, to re-run once at a head.
type OptionalRerunRequest struct {
	SliceID  string    `json:"slice_id"`
	HeadSHA  string    `json:"head_sha"`
	FailedAt time.Time `json:"failed_at,omitzero"`
	Checks   []string  `json:"checks"`
	Runs     []int64   `json:"runs,omitempty"`
}

// OptionalChecksRerunRequested records the one re-run of a head's failing optional checks the provider accepted.
func (e *Engine) OptionalChecksRerunRequested(ctx context.Context, actor, requestID string, req OptionalRerunRequest) (Result, error) {
	ctx = e.requirePermission(ctx, "github", Subject{}, "")
	return e.execute(ctx, actor, requestID, func(d *decider) error {
		sl, err := d.mergeHead(req.SliceID, req.HeadSHA)
		if err != nil {
			return err
		}
		ws := d.s.Workstreams[sl.Workstream]
		if ws == nil || !ws.MergeSettings().RerunsOptional() {
			return fail(CodeConflict, "merge.on_optional_red is not rerun")
		}
		checks := slices.Clone(req.Checks)
		slices.Sort(checks)
		checks = slices.Compact(checks)
		if len(checks) == 0 || len(checks) > MaxOptionalRerunChecks || slices.ContainsFunc(checks, func(name string) bool { return !ValidOptionalRerunCheck(name) }) {
			return fail(CodeInvalid, "invalid optional checks")
		}
		runs := slices.Clone(req.Runs)
		slices.Sort(runs)
		runs = slices.Compact(runs)
		if len(runs) > MaxOptionalRerunChecks || slices.ContainsFunc(runs, func(run int64) bool { return run <= 0 }) {
			return fail(CodeInvalid, "invalid optional check runs")
		}
		if sl.OptionalRerun.AtHead(req.HeadSHA) {
			return fail(CodeConflict, "optional checks already re-run at this head")
		}
		d.emit(EvOptionalChecksRerunRequested, OptionalRerunRequest{SliceID: sl.ID, HeadSHA: req.HeadSHA, FailedAt: req.FailedAt, Checks: checks, Runs: runs})
		return nil
	})
}

func (s *State) applyOptionalRerun(e Event) error {
	var p OptionalRerunRequest
	if err := json.Unmarshal(e.Data, &p); err != nil {
		return err
	}
	sl := s.Slices[p.SliceID]
	if sl == nil {
		return errUnknown("slice", p.SliceID)
	}
	sl.OptionalRerun = &OptionalRerun{HeadSHA: p.HeadSHA, At: e.At, FailedAt: p.FailedAt, Checks: slices.Clone(p.Checks), Runs: slices.Clone(p.Runs)}
	return nil
}
