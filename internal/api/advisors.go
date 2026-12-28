package api

import (
	"net/http"
	"strconv"

	"github.com/jystringfellow/metronome/internal/flow"
)

const advisorLoopOnly = "advisor batches require an in-process loop"

// registerAdvisorLoop registers the routes the in-process stored-advisor host drives: read a batch of open asks,
// record the asks dispatched to and finished by a command run, attach the replies as the advisor's registered actor,
// and advance the cursor. They answer only in-process requests, so neither the advisor command, which holds no
// credential, nor any other client can drive them.
func registerAdvisorLoop(mux *routeMux, eng *flow.Engine) {
	const path = "/v1/workstreams/{name}/advisors/{advisor}"
	local := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Context().Value(localRequest{}) != true {
				writeError(w, &flow.Error{Code: flow.CodeForbidden, Message: advisorLoopOnly})
				return
			}
			next(w, r)
		}
	}
	mux.HandleFunc("GET "+path+"/batch", local(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		limit := flow.DefaultAdvisorBatch
		if value := r.URL.Query().Get("limit"); value != "" {
			parsed, err := strconv.Atoi(value)
			if err != nil {
				writeError(w, &flow.Error{Code: flow.CodeInvalid, Message: "invalid batch limit"})
				return
			}
			limit = parsed
		}
		batch, err := eng.AdvisorBatch(r.Context(), r.Header.Get(HeaderActor), r.PathValue("name"), r.PathValue("advisor"), limit)
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, batch)
	}))
	mux.HandleFunc("POST "+path+"/advance", local(command(func(r *http.Request, c call, req AdvisorAdvanceRequest) (flow.Result, error) {
		return eng.AdvanceAdvisor(r.Context(), c.actor, r.PathValue("name"), r.PathValue("advisor"), req.AdvisorRevision, req.Asks)
	})))
	mux.HandleFunc("POST "+path+"/dispatched", local(command(func(r *http.Request, c call, req AdvisorAdvanceRequest) (flow.Result, error) {
		return eng.DispatchAdvisor(r.Context(), c.actor, r.PathValue("name"), r.PathValue("advisor"), req.Asks)
	})))
	mux.HandleFunc("POST "+path+"/finished", local(command(func(r *http.Request, c call, req AdvisorAdvanceRequest) (flow.Result, error) {
		return eng.FinishAdvisor(r.Context(), c.actor, r.PathValue("name"), r.PathValue("advisor"), req.Asks)
	})))
	mux.HandleFunc("POST "+path+"/failed", local(command(func(r *http.Request, c call, req AdvisorAdvanceRequest) (flow.Result, error) {
		return eng.FailAdvisor(r.Context(), c.actor, r.PathValue("name"), r.PathValue("advisor"), req.Asks)
	})))
	mux.HandleFunc("POST "+path+"/attach", local(command(func(r *http.Request, c call, req flow.AdvisorAttach) (flow.Result, error) {
		return eng.AttachAdvisorRecommendation(r.Context(), c.actor, c.requestID, r.PathValue("name"), r.PathValue("advisor"), req)
	})))
}
