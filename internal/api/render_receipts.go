package api

import (
	"log/slog"
	"net/http"

	"github.com/jystringfellow/metronome/internal/flow"
)

type RenderReceiptRequest struct {
	Recommendation string `json:"recommendation"`
	Surface        string `json:"surface"`
}

func recordReadReceipt(r *http.Request, eng *flow.Engine, actor, flagID string, req RenderReceiptRequest) (flow.Result, error) {
	if req.Surface == flow.RenderSurfaceNotification {
		return flow.Result{}, &flow.Error{Code: flow.CodeInvalid, Message: "only the notification sender records a notification receipt"}
	}
	if req.Surface == flow.RenderSurfaceInbox || req.Surface == flow.RenderSurfaceMCPInbox {
		owner := ""
		eng.View(func(st *flow.State) {
			if f := st.Flags[flagID]; f != nil {
				owner = f.Owner
			}
		})
		if owner != actor {
			return flow.Result{}, &flow.Error{Code: flow.CodeForbidden, Message: "an inbox receipt is recorded only for the ask's owner"}
		}
	}
	return eng.RecordRenderReceipt(r.Context(), flow.RenderReceipt{FlagID: flagID, Recommendation: req.Recommendation, Surface: req.Surface, Recipient: actor})
}

func (s *server) recordInboxReceipts(r *http.Request, surface string, flags []flow.Flag) {
	// A HEAD reaches the GET handler but sends no body, so nothing was shown.
	if r.Method == http.MethodHead {
		return
	}
	actor := r.Header.Get(HeaderActor)
	if auth := flow.AuthFrom(r.Context()); actor == "" || actor != r.PathValue("owner") || auth != nil && auth.RunToken != "" {
		return
	}
	for _, f := range flags {
		if f.AdvisoryRecommendation == nil {
			continue
		}
		_, err := s.eng.RecordRenderReceipt(r.Context(), flow.RenderReceipt{FlagID: f.ID, Recommendation: f.AdvisoryRecommendation.ID, Surface: surface, Recipient: actor})
		if err != nil && flow.CodeOf(err) != flow.CodeConflict {
			slog.WarnContext(r.Context(), "render receipt not recorded", "flag", f.ID, "recommendation", f.AdvisoryRecommendation.ID, "surface", surface, "error", err)
		}
	}
}
