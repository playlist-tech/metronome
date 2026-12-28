package flow

import (
	"context"
	"fmt"
	"slices"
	"time"
)

const (
	RenderSurfaceInbox        = "inbox"
	RenderSurfaceBoard        = "board"
	RenderSurfaceMCPInbox     = "mcp_inbox"
	RenderSurfaceNotification = "notification"
)

var RenderSurfaces = []string{RenderSurfaceInbox, RenderSurfaceBoard, RenderSurfaceMCPInbox, RenderSurfaceNotification}

const renderReceiptPrefix = "render-receipt:"

// RenderReceipt records that a surface displayed an ask's current recommendation to a recipient. The time is the
// event's own time, so a repeat render of the same recommendation on the same surface for the same recipient matches
// the first receipt and records nothing.
type RenderReceipt struct {
	FlagID         string `json:"flag_id"`
	Recommendation string `json:"recommendation"`
	Surface        string `json:"surface"`
	Recipient      string `json:"recipient"`
}

func (r RenderReceipt) RequestID() string {
	return fmt.Sprintf("%s%s:%s:%s", renderReceiptPrefix, r.Recommendation, r.Surface, r.Recipient)
}

func (r RenderReceipt) check() error {
	if !slices.Contains(RenderSurfaces, r.Surface) {
		return fail(CodeInvalid, "render receipt surface %q is not one of inbox, board, mcp_inbox or notification", r.Surface)
	}
	if !ValidActor(r.Recipient) {
		return fail(CodeInvalid, "a render receipt needs a recipient of at most 200 characters without control characters")
	}
	if r.FlagID == "" || r.Recommendation == "" {
		return fail(CodeInvalid, "a render receipt needs flag_id and recommendation")
	}
	return nil
}

// validateRenderReceipt checks r against the recommendation ask r.FlagID displays at now.
func (s *State) validateRenderReceipt(r RenderReceipt, now time.Time) error {
	if err := r.check(); err != nil {
		return err
	}
	f := s.Flags[r.FlagID]
	if f == nil {
		return errUnknown("flag", r.FlagID)
	}
	shown := s.shownRecommendation(f, now)
	if shown == nil {
		return fail(CodeConflict, "ask %s displays no recommendation, so it takes no render receipt", f.ID)
	}
	if shown.ID != r.Recommendation {
		return fail(CodeConflict, "recommendation %s is not the current recommendation of ask %s, so it takes no render receipt", r.Recommendation, f.ID)
	}
	return nil
}

func (s *State) applyRenderReceipt(event Event) error {
	r, err := decodeSlackReceipt[RenderReceipt](event.Data)
	if err != nil {
		return err
	}
	if event.Actor != SystemActor || event.Auth != nil || event.ID != eventID(r.RequestID(), 0) {
		return fail(CodeConflict, "invalid render receipt")
	}
	// The receipt was validated against the ask's displayed recommendation at the command's clock when it was
	// recorded. Whether that recommendation is still current depends on the time it is judged at (a wait recorded
	// after the attach changes the ask's token while it is active and not once it lapses), so apply does not judge it
	// again: it checks only the receipt's own shape and that the ask still holds the recommendation it names, which
	// replay reproduces exactly. A wait that starts and lapses between the attach and the receipt cannot make a
	// recorded receipt fail replay.
	if err := r.check(); err != nil {
		return err
	}
	f := s.Flags[r.FlagID]
	if f == nil {
		return errUnknown("flag", r.FlagID)
	}
	rec := f.recommendation
	if f.Closed || rec == nil || rec.ID != r.Recommendation {
		return fail(CodeConflict, "recommendation %s is not the recommendation ask %s holds, so it takes no render receipt", r.Recommendation, f.ID)
	}
	rec.rendered = true
	if !slices.Contains(rec.renderedTo, r.Recipient) {
		rec.renderedTo = append(rec.renderedTo, r.Recipient)
	}
	return nil
}

// RecordRenderReceipt records that a surface displayed the ask's current recommendation to the recipient. A repeat
// for the same recommendation, surface and recipient records nothing and returns the original receipt.
func (e *Engine) RecordRenderReceipt(ctx context.Context, r RenderReceipt) (Result, error) {
	if _, scoped := ctx.Value(runGrantKey{}).(RunGrant); scoped {
		return Result{}, fail(CodeForbidden, "a run token cannot record a render receipt")
	}
	if err := r.check(); err != nil {
		return Result{}, err
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.recordSlackReceipt(ctx, r.RequestID(), EvRenderReceipt, r, func(now time.Time) error {
		return e.state.validateRenderReceipt(r, now)
	})
}
