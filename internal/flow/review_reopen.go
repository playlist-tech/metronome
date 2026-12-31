package flow

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"
)

const EvReviewThreadReopened = "review_thread_reopened"

type ThreadReopen struct {
	Count     int    `json:"count"`
	CommentID string `json:"comment_id,omitempty"`
	AskFlagID string `json:"ask_flag_id,omitempty"`
	// AskCommentID is the pushback the latest cap ask covered. It outlives the ask, so the
	// same pushback does not raise the ask again once the owner has answered it.
	AskCommentID string `json:"ask_comment_id,omitempty"`
}

type ReviewThreadReopenedRequest struct {
	SliceID   string `json:"slice_id"`
	Repo      string `json:"repo"`
	Number    int    `json:"number"`
	ThreadID  string `json:"thread_id"`
	CommentID string `json:"comment_id"`
	Capped    bool   `json:"capped,omitempty"`
	Count     int    `json:"count,omitempty"`
	FlagID    string `json:"flag_id,omitempty"`
}

type ReviewReopenAskClearedRequest struct {
	SliceID  string `json:"slice_id"`
	Repo     string `json:"repo"`
	Number   int    `json:"number"`
	ThreadID string `json:"thread_id"`
}

// reopenPrompt is the owner's cap ask. Under review.resolved_replies poller only a thread the
// poller resolved can reopen, so the ask says Metronome resolved it; under any the thread may
// have been resolved by a person or a reviewer bot, so the ask does not name a resolver.
func reopenPrompt(req ReviewThreadReopenedRequest, mode string) string {
	resolved := "after it was resolved"
	if mode == ResolvedRepliesPoller {
		resolved = "after Metronome resolved it"
	}
	return fmt.Sprintf("Review thread %s on %s#%d was reopened %d times %s and the reviewer still disagrees, so Metronome will not start more rework for it. Decide how to settle the thread: fix it by hand, reply, or resolve it on GitHub.", req.ThreadID, req.Repo, req.Number, req.Count, resolved)
}

func (e *Engine) ReviewThreadReopened(ctx context.Context, actor, requestID string, req ReviewThreadReopenedRequest) (Result, error) {
	ctx = e.requirePermission(ctx, "github", Subject{}, "")
	return e.execute(ctx, actor, requestID, func(d *decider) error {
		sl := d.s.Slices[req.SliceID]
		req.Repo = d.s.CanonicalRepo(req.Repo)
		if sl == nil || !sl.MatchesPR(req.Repo, req.Number) {
			return fail(CodeConflict, "review reopen target changed")
		}
		if req.ThreadID == "" || req.CommentID == "" {
			return fail(CodeInvalid, "thread and comment IDs required")
		}
		state := sl.ThreadReopens[req.ThreadID]
		limit := d.s.Workstreams[sl.Workstream].ReviewSettings().ReopenCap
		if !req.Capped {
			if state.CommentID == req.CommentID {
				return nil
			}
			if state.Count >= limit {
				return fail(CodeConflict, "thread %s reached the reopen cap", req.ThreadID)
			}
			req.Count, req.FlagID = state.Count+1, ""
			d.emit(EvReviewThreadReopened, req)
			return nil
		}
		if state.Count < limit {
			return fail(CodeConflict, "thread %s has not reached the reopen cap", req.ThreadID)
		}
		if state.AskFlagID != "" || state.AskCommentID == req.CommentID {
			return nil
		}
		owner := d.s.Items[sl.ItemID].Owner
		for _, candidates := range [][]string{d.s.Workstreams[sl.Workstream].ReviewSettings().FallbackApprovers, d.s.Workstreams[sl.Workstream].Owners, d.cfg.Operators} {
			if owner != "" {
				break
			}
			ordered := slices.Clone(candidates)
			slices.Sort(ordered)
			if len(ordered) > 0 {
				owner = ordered[0]
			}
		}
		if owner == "" {
			owner = d.actor
			d.note("%s: no reopen owner configured; routing review decision to poller actor %s", sl.ID, owner)
		}
		req.Count = state.Count
		req.FlagID = d.raiseFlagUntil(Subject{Kind: SubjectSlice, ID: sl.ID}, AskDecide, owner, reopenPrompt(req, d.s.Workstreams[sl.Workstream].ReviewSettings().ResolvedRepliesMode()), time.Time{})
		d.emit(EvReviewThreadReopened, req)
		return nil
	})
}

func (e *Engine) ReviewReopenAskCleared(ctx context.Context, actor, requestID string, req ReviewReopenAskClearedRequest) (Result, error) {
	ctx = e.requirePermission(ctx, "github", Subject{}, "")
	return e.execute(ctx, actor, requestID, func(d *decider) error {
		sl := d.s.Slices[req.SliceID]
		req.Repo = d.s.CanonicalRepo(req.Repo)
		if sl == nil || !sl.MatchesPR(req.Repo, req.Number) {
			return fail(CodeConflict, "review reopen target changed")
		}
		state := sl.ThreadReopens[req.ThreadID]
		if state.AskFlagID == "" {
			return nil
		}
		if f := d.s.Flags[state.AskFlagID]; f != nil && !f.Closed && !d.closedFlags[f.ID] {
			d.markClosed(f.ID)
			d.emit(EvFlagResolved, flagResolved{FlagID: f.ID, Answer: "thread resolved by someone else", Resolution: flagClosedWithoutAnswer})
		}
		// Forget the settled ask so later polls stop sending the clear.
		d.emit(EvReviewThreadReopened, ReviewThreadReopenedRequest{SliceID: req.SliceID, Repo: req.Repo, Number: req.Number, ThreadID: req.ThreadID, Capped: true})
		return nil
	})
}

// clearReopenAsk forgets a reopen-cap ask once its flag is settled, so a later
// pushback on the same capped thread can raise a fresh ask.
func (sl *Slice) clearReopenAsk(flagID string) {
	for threadID, state := range sl.ThreadReopens {
		if state.AskFlagID == flagID {
			state.AskFlagID = ""
			sl.ThreadReopens[threadID] = state
		}
	}
}

func (s *State) applyThreadReopened(e Event) error {
	var req ReviewThreadReopenedRequest
	if err := json.Unmarshal(e.Data, &req); err != nil {
		return err
	}
	sl := s.Slices[req.SliceID]
	if sl == nil {
		return errUnknown("slice", req.SliceID)
	}
	if sl.ThreadReopens == nil {
		sl.ThreadReopens = map[string]ThreadReopen{}
	}
	state := sl.ThreadReopens[req.ThreadID]
	if req.Capped {
		state.AskFlagID = req.FlagID
		if req.CommentID != "" {
			state.AskCommentID = req.CommentID
		}
	} else {
		state.Count, state.CommentID = req.Count, req.CommentID
	}
	sl.ThreadReopens[req.ThreadID] = state
	sl.Version++
	return nil
}
