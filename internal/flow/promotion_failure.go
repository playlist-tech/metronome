package flow

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jystringfellow/metronome/internal/githubapp"
)

const (
	EvPromotionFailureRecorded = "promotion_failure_recorded"
	EvPromotionFailureCleared  = "promotion_failure_cleared"

	PromotionFailuresOff    = "off"
	PromotionFailuresRecord = "record"
	PromotionFailuresAsk    = "ask"

	PromotionFailureAskAfterDefault = 15 * time.Minute
	PromotionFailureAskAfterMin     = time.Minute
	PromotionFailureAskAfterMax     = 7 * 24 * time.Hour

	PromotionFailureHistory = "history"
	PromotionFailureMark    = "mark"

	PromotionFailureReasonLimit = 300

	PromotionFailurePromoted     = "promoted"
	PromotionFailureNotDraft     = "PR is no longer a draft"
	PromotionFailureBackToDraft  = "PR was moved back to draft"
	PromotionFailureNotEligible  = "draft promotion not eligible"
	PromotionFailurePRClosed     = "PR closed"
	PromotionFailurePRMerged     = "PR merged"
	PromotionFailurePRMissing    = "PR not found"
	PromotionFailureNewHead      = "new head"
	PromotionFailureLeftPROpen   = "slice left pr_open"
	PromotionFailureReportingOff = "promotion failure reporting turned off"
	PromotionFailureAsksOff      = "promotion failure asks turned off"
	PromotionAskNoFailure        = "no promotion failure recorded"

	PromotionAskRefusal = "promotion asks cannot be answered; fix the Metronome App's access to the repository or mark the PR ready for review by hand, and the ask closes by itself"
)

var promotionFailureClearReasons = []string{
	PromotionFailurePromoted, PromotionFailureNotDraft, PromotionFailureBackToDraft, PromotionFailureNotEligible,
	PromotionFailurePRClosed, PromotionFailurePRMerged, PromotionFailurePRMissing, PromotionFailureNewHead,
	PromotionFailureLeftPROpen, PromotionFailureReportingOff,
}

type PromotionFailure struct {
	Repo   string    `json:"repo"`
	Number int       `json:"number"`
	Head   string    `json:"head"`
	Path   string    `json:"path"`
	Reason string    `json:"reason"`
	Since  time.Time `json:"since"`
	AskID  string    `json:"ask_id,omitempty"`
}

type RecordPromotionFailureRequest struct {
	SliceID string `json:"slice_id"`
	Repo    string `json:"repo"`
	Number  int    `json:"number"`
	Head    string `json:"head"`
	Gen     int    `json:"gen"`
	Path    string `json:"path"`
	Reason  string `json:"reason"`
}

type ClearPromotionFailureRequest struct {
	SliceID string `json:"slice_id"`
	Repo    string `json:"repo"`
	Number  int    `json:"number"`
	Head    string `json:"head"`
	Gen     int    `json:"gen"`
	Reason  string `json:"reason"`
}

func (req RecordPromotionFailureRequest) RequestID() string {
	return holdRequestID("promotion-failure", req)
}

func (req ClearPromotionFailureRequest) RequestID() string {
	return holdRequestID("promotion-failure-cleared", req)
}

func (s ReviewSettings) PromotionFailureMode() string {
	if s.PromotionFailures == "" {
		return PromotionFailuresOff
	}
	return s.PromotionFailures
}

func (s ReviewSettings) PromotionFailureAskAfter() time.Duration {
	if s.PromotionFailureAskAfterSeconds == 0 {
		return PromotionFailureAskAfterDefault
	}
	return time.Duration(s.PromotionFailureAskAfterSeconds) * time.Second
}

func PromotionAskQuestion(f PromotionFailure) string {
	return fmt.Sprintf("Draft promotion of %s#%d has failed since %s: %s\nFix the Metronome App's access to %s, or mark the PR ready for review by hand. This ask closes by itself once the failure clears.",
		f.Repo, f.Number, f.Since.UTC().Format(time.RFC3339), f.Reason, f.Repo)
}

func PromotionFailureReason(text string) string {
	reason := strings.Join(strings.Fields(githubapp.Redact(text)), " ")
	if runes := []rune(reason); len(runes) > PromotionFailureReasonLimit {
		reason = strings.TrimSpace(string(runes[:PromotionFailureReasonLimit]))
	}
	return reason
}

func (f *PromotionFailure) SamePR(repo string, number int, head string) bool {
	return f != nil && f.Repo == repo && f.Number == number && f.Head == head
}

type promotionFailureRecorded struct {
	SliceID string `json:"slice_id"`
	PromotionFailure
}

func (e *Engine) RecordPromotionFailure(ctx context.Context, actor, requestID string, req RecordPromotionFailureRequest) (Result, error) {
	ctx = e.requirePermission(ctx, "github", Subject{}, "")
	return e.execute(ctx, actor, requestID, func(d *decider) error {
		req.Repo = d.s.CanonicalRepo(req.Repo)
		sl := d.s.Slices[req.SliceID]
		if sl == nil || !sl.onReviewHoldHead(req.Repo, req.Number, req.Head) || sl.PromotionFailureGen != req.Gen {
			return fail(CodeConflict, "slice %s promotion failure target or generation changed", req.SliceID)
		}
		mode := d.s.Workstreams[sl.Workstream].ReviewSettings().PromotionFailureMode()
		if mode != PromotionFailuresRecord && mode != PromotionFailuresAsk {
			return fail(CodeConflict, "promotion failure reporting is off for workstream %s", sl.Workstream)
		}
		if req.Path != PromotionFailureHistory && req.Path != PromotionFailureMark {
			return fail(CodeInvalid, "promotion failure path must be history or mark")
		}
		reason := strings.Join(strings.Fields(githubapp.Redact(req.Reason)), " ")
		if reason == "" || utf8.RuneCountInString(reason) > PromotionFailureReasonLimit {
			return fail(CodeInvalid, "promotion failure reason must be 1 to %d characters", PromotionFailureReasonLimit)
		}
		record := PromotionFailure{Repo: req.Repo, Number: req.Number, Head: req.Head, Path: req.Path, Reason: reason, Since: d.now}
		if previous := sl.PromotionFailure; previous.SamePR(req.Repo, req.Number, req.Head) {
			if previous.Path == req.Path && previous.Reason == reason {
				return nil
			}
			record.Since = previous.Since
			if mode == PromotionFailuresAsk {
				record.AskID = previous.AskID
			}
		} else if previous != nil {
			d.closePromotionAsk(sl, PromotionFailureNewHead)
		}
		d.emit(EvPromotionFailureRecorded, promotionFailureRecorded{SliceID: sl.ID, PromotionFailure: record})
		return nil
	})
}

func (e *Engine) ClearPromotionFailure(ctx context.Context, actor, requestID string, req ClearPromotionFailureRequest) (Result, error) {
	ctx = e.requirePermission(ctx, "github", Subject{}, "")
	return e.execute(ctx, actor, requestID, func(d *decider) error {
		req.Repo = d.s.CanonicalRepo(req.Repo)
		if !slices.Contains(promotionFailureClearReasons, req.Reason) {
			return fail(CodeInvalid, "invalid promotion failure clear reason %q", req.Reason)
		}
		sl := d.s.Slices[req.SliceID]
		if sl == nil {
			return fail(CodeNotFound, "unknown slice %s", req.SliceID)
		}
		if sl.PromotionFailure == nil {
			return nil
		}
		if sl.PromotionFailureGen != req.Gen || !sl.PromotionFailure.SamePR(req.Repo, req.Number, req.Head) {
			return fail(CodeConflict, "slice %s promotion failure target or generation changed", req.SliceID)
		}
		d.emit(EvPromotionFailureCleared, req)
		d.closePromotionAsk(sl, req.Reason)
		return nil
	})
}

func (d *decider) clearPromotionFailure(sl *Slice, reason string) {
	f := sl.PromotionFailure
	d.emit(EvPromotionFailureCleared, ClearPromotionFailureRequest{SliceID: sl.ID, Repo: f.Repo, Number: f.Number, Head: f.Head, Gen: sl.PromotionFailureGen, Reason: reason})
	d.closePromotionAsk(sl, reason)
}

func (d *decider) closePromotionAsk(sl *Slice, reason string) {
	d.closeOpenFlags(Subject{Kind: SubjectSlice, ID: sl.ID}, AskPromotion, reason)
}

func (d *decider) clearWorkstreamPromotionFailures(workstream string) {
	for _, sl := range sortedSlices(d.s) {
		if sl.Workstream == workstream && sl.PromotionFailure != nil {
			d.clearPromotionFailure(sl, PromotionFailureReportingOff)
		}
	}
}

func (d *decider) tickPromotionFailures() {
	for _, sl := range sortedSlices(d.s) {
		f := sl.PromotionFailure
		if f == nil {
			continue
		}
		review := d.s.Workstreams[sl.Workstream].ReviewSettings()
		switch {
		case review.PromotionFailureMode() == PromotionFailuresOff:
			d.clearPromotionFailure(sl, PromotionFailureReportingOff)
		case sl.Status != SlicePROpen:
			d.clearPromotionFailure(sl, PromotionFailureLeftPROpen)
		case !sl.MatchesPR(f.Repo, f.Number):
			d.clearPromotionFailure(sl, PromotionFailurePRMissing)
		case sl.PR.HeadSHA != f.Head:
			d.clearPromotionFailure(sl, PromotionFailureNewHead)
		case review.PromotionFailureMode() != PromotionFailuresAsk:
			d.closePromotionAsk(sl, PromotionFailureAsksOff)
		case f.AskID == "" && sl.PR.ChecksGreen && d.now.Sub(f.Since) >= review.PromotionFailureAskAfter():
			if item := d.s.Items[sl.ItemID]; item != nil && item.Owner != "" {
				d.raiseFlag(Subject{Kind: SubjectSlice, ID: sl.ID}, AskPromotion, item.Owner, PromotionAskQuestion(*f))
			}
		}
	}
}

func (d *decider) tickPromotionAsk(f *Flag) {
	if sl := d.s.Slices[f.Subject.ID]; !f.Closed && f.Ask == AskPromotion && (sl == nil || sl.PromotionFailure == nil) {
		d.closeOpenFlags(f.Subject, AskPromotion, PromotionAskNoFailure)
	}
}

func (s *State) applyPromotionFailure(e Event) error {
	if e.Type == EvPromotionFailureCleared {
		sl, err := s.sliceFor(e.Data)
		if err != nil {
			return err
		}
		sl.PromotionFailure = nil
		sl.PromotionFailureGen++
		return nil
	}
	var record promotionFailureRecorded
	if err := json.Unmarshal(e.Data, &record); err != nil {
		return err
	}
	sl := s.Slices[record.SliceID]
	if sl == nil {
		return errUnknown("slice", record.SliceID)
	}
	sl.PromotionFailure = &record.PromotionFailure
	sl.PromotionFailureGen++
	return nil
}

func (s *State) notePromotionAsk(p flagRaised) {
	if sl := s.Slices[p.Subject.ID]; p.Ask == AskPromotion && p.Subject.Kind == SubjectSlice && sl != nil && sl.PromotionFailure != nil {
		sl.PromotionFailure.AskID = p.FlagID
	}
}
