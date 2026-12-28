package flow

import "context"

// AcceptRecommendationAround runs AcceptRecommendation with between called after the ask is read and before it
// settles.
func AcceptRecommendationAround(ctx context.Context, e *Engine, actor, requestID, flagID, expected string, between func()) (Result, error) {
	e.mu.Lock()
	settle, pinned, err := e.acceptance(ctx, actor, requestID, flagID, expected)
	e.mu.Unlock()
	if err != nil {
		return Result{}, err
	}
	between()
	return e.settleAcceptance(ctx, actor, requestID, flagID, pinned, settle)
}
