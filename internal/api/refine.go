package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"unicode/utf8"

	"github.com/jystringfellow/metronome/internal/flow"
)

type RefineClaimRequest = flow.RefineClaimRequest

type RefineStartRequest struct {
	Workstream string `json:"workstream,omitempty"`
	ItemID     string `json:"item_id,omitempty"`
	Runner     string `json:"runner,omitempty"`
	Unassign   bool   `json:"unassign,omitempty"`
}

type RefineDecideRequest struct {
	flow.RefineDecision
	RemoteTerminated bool `json:"remote_terminated,omitempty"`
}

func (req *RefineDecideRequest) UnmarshalJSON(data []byte) error {
	if !utf8.Valid(data) {
		return errors.New("refine decision must be valid UTF-8")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	type wire RefineDecideRequest
	return dec.Decode((*wire)(req))
}

type RefineSendBackRequest struct {
	Reason string `json:"reason"`
}

type RefineDropRequest struct {
	Reason string `json:"reason,omitempty"`
}

type RefineConfirmAboveRequest struct {
	ConfirmAbove int `json:"confirm_above"`
}

type RefineItem struct {
	BriefItem
	Tier          int  `json:"tier"`
	TierDefaulted bool `json:"tier_defaulted,omitempty"`
}

type RefineBrief struct {
	Claim        flow.RefineClaim   `json:"claim"`
	Item         RefineItem         `json:"item"`
	Repos        []string           `json:"repos"`
	ConfirmAbove int                `json:"confirm_above"`
	History      flow.RefineHistory `json:"history"`
	OwnerRule    string             `json:"owner_rule"`
}

const RefineOwnerRule = "keep the owner as it is unless there is a reason to change it; a new owner needs a workstream role (collaborator, owner or operator)"

const refineOwnerFormJSON = "; write a new owner in the same form as item.owner"

const RefineOwnerFormText = "; write a new owner in the same form as the owner line above"

// RefineBriefClaim is the claim section a refine brief has before its context is read.
func RefineBriefClaim(c flow.RefineClaim) Brief {
	return Brief{Claim: BriefClaim{SkillPin: c.SkillPin, BundleHash: c.BundleHash, Stage: c.Stage, ItemID: c.ItemID, RunID: c.RunID, Workstream: c.Workstream, RunAs: c.RunAs, AssignedTo: c.AssignedTo, AssignedBy: c.AssignedBy, LeaseUntil: c.LeaseUntil}}
}

// RefineContext projects the claimed item and the workstream's repositories and automatic-acceptance tier.
func RefineContext(c flow.RefineClaim, items []flow.Item, workstreams []flow.WorkstreamView) (RefineBrief, error) {
	p := RefineBrief{Claim: c, Repos: []string{}, ConfirmAbove: flow.DefaultRefineConfirmAbove, History: flow.RefineHistory{Asks: []flow.HistoryAsk{}}, OwnerRule: RefineOwnerRule + refineOwnerFormJSON}
	for _, ws := range workstreams {
		if ws.Name == c.Workstream {
			p.ConfirmAbove = ws.RefineConfirm
			p.Repos = append([]string{}, ws.Repos...)
		}
	}
	for _, it := range items {
		if it.ID == c.ItemID {
			p.Item = RefineItem{BriefItem: makeBriefItem(it), Tier: it.PredictedTier, TierDefaulted: it.TierDefaulted}
			return p, nil
		}
	}
	return p, fmt.Errorf("claimed refine item %s was not on the board", c.ItemID)
}

func (b Brief) WithRefine(p RefineBrief) Brief {
	b.Refine = &p
	b.Item = p.Item.BriefItem
	return b
}

func refineRunBrief(st *flow.State, run *flow.Run) (*Brief, error) {
	if st.Items[run.ItemID] == nil {
		return nil, &flow.Error{Code: flow.CodeNotFound, Message: "item " + run.ItemID + " missing from board"}
	}
	it := st.ItemView(run.ItemID)
	claim := flow.RefineClaim{SkillPin: run.SkillPin, BundleHash: run.BundleHash, Stage: flow.StageRefine, RunID: run.ID, ItemID: run.ItemID, Workstream: it.Workstream, RunAs: run.RunAs, AssignedTo: run.AssignedTo, AssignedBy: run.AssignedBy, LeaseUntil: run.LeaseUntil.UTC()}
	if claim.Workstream == "" {
		claim.Workstream = flow.DefaultWorkstream
	}
	p, err := RefineContext(claim, []flow.Item{it}, st.WorkstreamViews())
	if err != nil {
		return nil, &flow.Error{Code: flow.CodeNotFound, Message: err.Error()}
	}
	p.History = run.RefineHistory
	b := RefineBriefClaim(claim).WithRefine(p)
	return &b, nil
}

func registerRefine(mux *routeMux, eng *flow.Engine) {
	mux.HandleFunc("POST /v1/refine/starts", command(func(r *http.Request, c call, req RefineStartRequest) (flow.Result, error) {
		if req.Runner != "" || req.Unassign {
			return eng.StartRefineAssigning(r.Context(), c.actor, c.requestID, req.Workstream, req.ItemID, flow.RefineStartAssignment{Runner: req.Runner, Unassign: req.Unassign})
		}
		return eng.StartRefine(r.Context(), c.actor, c.requestID, req.Workstream, req.ItemID)
	}))
	mux.HandleFunc("POST /v1/refine/claims", command(func(r *http.Request, c call, req RefineClaimRequest) (flow.Result, error) {
		return eng.ClaimRefine(r.Context(), c.actor, c.requestID, req)
	}))
	mux.HandleFunc("POST /v1/runs/{id}/refine", command(func(r *http.Request, c call, req RefineDecideRequest) (flow.Result, error) {
		return eng.DecideRefine(r.Context(), c.actor, c.requestID, r.PathValue("id"), req.RefineDecision, req.RemoteTerminated)
	}))
	mux.HandleFunc("POST /v1/items/{id}/refine-accept", command(func(r *http.Request, c call, _ struct{}) (flow.Result, error) {
		return eng.AcceptRefine(r.Context(), c.actor, c.requestID, r.PathValue("id"))
	}))
	mux.HandleFunc("POST /v1/items/{id}/refine-send-back", command(func(r *http.Request, c call, req RefineSendBackRequest) (flow.Result, error) {
		return eng.SendBackRefine(r.Context(), c.actor, c.requestID, r.PathValue("id"), req.Reason)
	}))
	mux.HandleFunc("POST /v1/items/{id}/refine-drop", command(func(r *http.Request, c call, req RefineDropRequest) (flow.Result, error) {
		return eng.DropRefine(r.Context(), c.actor, c.requestID, r.PathValue("id"), req.Reason)
	}))
	mux.HandleFunc("POST /v1/workstreams/{name}/refine-confirm-above", command(func(r *http.Request, c call, req RefineConfirmAboveRequest) (flow.Result, error) {
		return eng.SetRefineConfirmAbove(r.Context(), c.actor, c.requestID, r.PathValue("name"), req.ConfirmAbove)
	}))
}
