package api

import (
	"encoding/json"
	"net/http"
	"strconv"

	"github.com/jystringfellow/metronome/internal/flow"
)

const routeLoopOnly = "router batches require an in-process loop"

func StoredRouteLoopName(workstream, name string) string {
	return "stored route " + workstream + "/" + name
}

// RouteBatchResponse is what the host reads: the brief the router command is handed, and the handoff bookkeeping
// that never reaches the command.
type RouteBatchResponse struct {
	Batch    flow.RouteBatch        `json:"batch"`
	Handoffs []flow.RouteHandoffRef `json:"handoffs"`
	Expired  []flow.RouteHandoffRef `json:"expired"`
}

type RouteHandoffRequest struct {
	Refs []flow.RouteHandoffRef `json:"refs"`
}

type RouteReturnRequest struct {
	Ref    flow.RouteHandoffRef `json:"ref"`
	Reason string               `json:"reason"`
}

// RouteReleaseRequest asks the host to return every ask a router holds, because its loop can no longer run.
type RouteReleaseRequest struct {
	Reason string `json:"reason"`
}

// registerRouteLoop registers the routes the in-process stored-router host drives: read a batch of asks policy lets
// the router be handed, mark the handoff, return an ask to its owner, return every held ask when the loop can no
// longer run and settle an ask with a router's answer. They answer only in-process requests, so neither the router
// command, which holds no credential, nor any other client can drive them.
func registerRouteLoop(mux *routeMux, eng *flow.Engine) {
	const path = "/v1/workstreams/{name}/routes/{router}"
	local := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Context().Value(localRequest{}) != true {
				writeError(w, &flow.Error{Code: flow.CodeForbidden, Message: routeLoopOnly})
				return
			}
			next(w, r)
		}
	}
	decode := func(w http.ResponseWriter, r *http.Request, into any) bool {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(into); err != nil {
			writeError(w, &flow.Error{Code: flow.CodeInvalid, Message: "invalid request body"})
			return false
		}
		return true
	}
	mux.HandleFunc("GET "+path+"/batch", local(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		limit := flow.DefaultRouteBatch
		if value := r.URL.Query().Get("limit"); value != "" {
			parsed, err := strconv.Atoi(value)
			if err != nil {
				writeError(w, &flow.Error{Code: flow.CodeInvalid, Message: "invalid batch limit"})
				return
			}
			limit = parsed
		}
		batch, err := eng.RouteBatch(r.Context(), r.Header.Get(HeaderActor), r.PathValue("name"), r.PathValue("router"), limit)
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, RouteBatchResponse{Batch: batch, Handoffs: batch.Tokens, Expired: batch.Expired})
	}))
	mux.HandleFunc("POST "+path+"/handoff", local(func(w http.ResponseWriter, r *http.Request) {
		var req RouteHandoffRequest
		if !decode(w, r, &req) {
			return
		}
		out, err := eng.HandOffRoute(r.Context(), r.Header.Get(HeaderActor), r.PathValue("name"), r.PathValue("router"), req.Refs)
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, out)
	}))
	mux.HandleFunc("POST "+path+"/return", local(command(func(r *http.Request, c call, req RouteReturnRequest) (flow.Result, error) {
		return eng.ReturnRoute(r.Context(), c.actor, r.PathValue("name"), r.PathValue("router"), req.Ref, req.Reason)
	})))
	mux.HandleFunc("POST "+path+"/release", local(command(func(r *http.Request, c call, req RouteReleaseRequest) (flow.Result, error) {
		return eng.ReleaseRoute(r.Context(), c.actor, r.PathValue("name"), r.PathValue("router"), req.Reason)
	})))
	mux.HandleFunc("POST "+path+"/answer", local(func(w http.ResponseWriter, r *http.Request) {
		var req flow.RouteAnswer
		if !decode(w, r, &req) {
			return
		}
		out, err := eng.AnswerRouted(r.Context(), r.Header.Get(HeaderActor), "", r.PathValue("name"), r.PathValue("router"), req)
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, out)
	}))
}
