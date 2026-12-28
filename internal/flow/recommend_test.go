package flow_test

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
)

func (h *harness) recommendMode(mode string) {
	h.t.Helper()
	h.ok(h.eng.SetWorkstreamRecommendation(ctx(), "operator", "", "default", flow.PartialRecommendationSettings{Mode: &mode}))
}

func (h *harness) recommendation(flagID string, edit func(*flow.RecommendationRequest)) flow.RecommendationRequest {
	h.t.Helper()
	var req flow.RecommendationRequest
	h.eng.View(func(s *flow.State) {
		f := s.Flags[flagID]
		if f == nil {
			h.t.Fatalf("no flag %s", flagID)
		}
		req.Owner = f.Owner
		switch f.Subject.Kind {
		case flow.SubjectItem:
			it := s.Items[f.Subject.ID]
			req.CriteriaRevision = it.CriteriaRevision
			if f.Ask == flow.AskApprove && (it.ProposalFlag == f.ID || (it.Amend != nil && it.Amend.Flag == f.ID)) {
				req.ProposalRevision = it.ActionPlanRevision()
			}
		case flow.SubjectSlice:
			req.CriteriaRevision = s.Slices[f.Subject.ID].CriteriaRevision
		}
	})
	req.Reason, req.Advisor, req.RunRef = "the advisor read the evidence", "advisor", "run-1"
	if edit != nil {
		edit(&req)
	}
	return req
}

func (h *harness) currentRecommendation(flagID string) (rec *flow.Recommendation) {
	h.eng.View(func(s *flow.State) {
		if current := s.CurrentRecommendation(flagID); current != nil {
			copy := *current
			rec = &copy
		}
	})
	return rec
}

func (h *harness) questionAsk() string {
	h.t.Helper()
	h.backlog(1)
	h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskAnswer, "Which database?", "pat"))
	return "F1"
}

func (h *harness) planApprovalAsk() string {
	h.t.Helper()
	h.backlog(1)
	h.ok(h.eng.StartPlan(ctx(), "test", "", "", "I1"))
	h.ok(h.eng.ProposePlan(ctx(), "test", "", "I1", []flow.SliceSpec{{Title: "slice 1", Repo: "acme/app", Approvers: []string{"rev"}}}, ""))
	return h.item("I1").ProposalFlag
}

func (h *harness) openAsk(ask flow.AskType) (flag string) {
	h.eng.View(func(s *flow.State) {
		for id, f := range s.Flags {
			if !f.Closed && f.Ask == ask {
				flag = id
			}
		}
	})
	return flag
}

func choiceOf(choice string) func(*flow.RecommendationRequest) {
	return func(req *flow.RecommendationRequest) { req.Choice = choice }
}

func answerOf(answer string) func(*flow.RecommendationRequest) {
	return func(req *flow.RecommendationRequest) { req.Answer = answer }
}

func abstaining(facts ...string) func(*flow.RecommendationRequest) {
	return func(req *flow.RecommendationRequest) { req.Abstain, req.MissingFacts = true, facts }
}

type resolvedLink struct {
	FlagID                 string `json:"flag_id"`
	Recommendation         string `json:"recommendation"`
	RecommendationDisplay  string `json:"recommendation_display"`
	RecommendationDecision string `json:"recommendation_decision"`
}

func (h *harness) resolution(flagID string) resolvedLink {
	h.t.Helper()
	for _, event := range h.loggedEvents(flow.EvFlagResolved) {
		var link resolvedLink
		if err := json.Unmarshal(event.Data, &link); err != nil {
			h.t.Fatal(err)
		}
		if link.FlagID == flagID {
			return link
		}
	}
	h.t.Fatalf("no flag_resolved for %s", flagID)
	return resolvedLink{}
}

func TestRecommendationSettingDefaultsOffAndInheritsLikeReleaseSettings(t *testing.T) {
	h := newHarness(t, nil)
	flag := h.questionAsk()
	var settings flow.RecommendationSettings
	var source string
	view := func() {
		h.eng.View(func(s *flow.State) {
			settings = s.Workstreams["default"].RecommendationSettings()
			source = s.Workstreams["default"].SourcesForSettings()["recommendation.mode"]
		})
	}
	view()
	if settings.Mode != flow.RecommendationOff || source != flow.SettingSourceBuiltIn {
		t.Fatal(settings, source)
	}
	if !slices.Contains(flow.WorkstreamSettingFields, "recommendation.mode") {
		t.Fatal(flow.WorkstreamSettingFields)
	}
	before := h.eng.LastSeq()
	_, err := h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, answerOf("postgres")))
	wantCode(t, err, flow.CodeConflict)
	if !strings.Contains(err.Error(), "recommendation.mode off") || h.eng.LastSeq() != before || h.currentRecommendation(flag) != nil {
		t.Fatal(err)
	}
	bad := "maybe"
	_, err = h.eng.SetWorkstreamRecommendation(ctx(), "operator", "", "default", flow.PartialRecommendationSettings{Mode: &bad})
	wantCode(t, err, flow.CodeInvalid)
	_, err = h.eng.SetWorkstreamRecommendation(ctx(), "sam", "", "default", flow.PartialRecommendationSettings{Mode: new(flow.RecommendationRecord)})
	wantCode(t, err, flow.CodeForbidden)
	h.recommendMode(flow.RecommendationRecord)
	view()
	if settings.Mode != flow.RecommendationRecord || source != flow.SettingSourceWorkstream {
		t.Fatal(settings, source)
	}
	h.eng = h.reload()
	view()
	if settings.Mode != flow.RecommendationRecord {
		t.Fatal("the setting did not replay", settings)
	}
	h.ok(h.eng.InheritWorkstreamSettings(ctx(), "operator", "", "default", []string{"recommendation.mode"}))
	view()
	if settings.Mode != flow.RecommendationOff || source != flow.SettingSourceBuiltIn {
		t.Fatal(settings, source)
	}

	defaults := newHarness(t, func(cfg *flow.Config) {
		cfg.WorkstreamDefaults.Recommendation = flow.PartialRecommendationSettings{Mode: new(flow.RecommendationShow)}
	})
	defaults.backlog(1)
	defaults.eng.View(func(s *flow.State) {
		settings = s.Workstreams["default"].RecommendationSettings()
		source = s.Workstreams["default"].SourcesForSettings()["recommendation.mode"]
	})
	if settings.Mode != flow.RecommendationShow || source != flow.SettingSourceDefaults {
		t.Fatal(settings, source)
	}
	if _, err := (flow.WorkstreamDefaults{Recommendation: flow.PartialRecommendationSettings{Mode: &bad}}).Canonical(); flow.CodeOf(err) != flow.CodeInvalid {
		t.Fatal(err)
	}
}

func TestRecommendationAttachRequiresTheAsksWorkstreamRole(t *testing.T) {
	h := newHarness(t, nil)
	flag := h.questionAsk()
	h.recommendMode(flow.RecommendationRecord)
	h.ok(h.eng.AddOwner(ctx(), "operator", "", "default", "wsowner"))
	h.ok(h.eng.AddCollaborator(ctx(), "operator", "", "default", "carol"))
	for _, actor := range []string{"stranger", "rev", ""} {
		_, err := h.eng.AttachRecommendation(ctx(), actor, "", flag, h.recommendation(flag, answerOf("postgres")))
		wantCode(t, err, flow.CodeForbidden)
		if !strings.Contains(err.Error(), "who may attach: an owner or active collaborator of the ask's workstream, or an instance operator") {
			t.Fatal(err)
		}
	}
	for _, actor := range []string{"operator", "wsowner", "carol"} {
		h.ok(h.eng.AttachRecommendation(ctx(), actor, "", flag, h.recommendation(flag, answerOf("postgres from "+actor))))
		if rec := h.currentRecommendation(flag); rec == nil || rec.By != actor || rec.Answer != "postgres from "+actor {
			t.Fatal(actor, rec)
		}
	}
}

func TestRecommendationRefusals(t *testing.T) {
	h := newHarness(t, nil)
	plan := h.planApprovalAsk()
	h.recommendMode(flow.RecommendationRecord)
	h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskAnswer, "Which database?", "pat"))
	question := "F2"
	long := strings.Repeat("x", flow.MaxRecommendationReasonRunes+1)
	token := flow.RunTokenPrefix + "R1_" + strings.Repeat("a", 43)
	for name, tc := range map[string]struct {
		flag string
		edit func(*flow.RecommendationRequest)
		code flow.ErrorCode
		want string
	}{
		"wrong owner":               {question, func(r *flow.RecommendationRequest) { r.Owner, r.Answer = "sam", "x" }, flow.CodeConflict, "owned by pat, not sam"},
		"old criteria revision":     {question, func(r *flow.RecommendationRequest) { r.CriteriaRevision, r.Answer = 7, "x" }, flow.CodeConflict, "not 7"},
		"old plan revision":         {plan, func(r *flow.RecommendationRequest) { r.ProposalRevision, r.Choice = 1, flow.RecommendationApprove }, flow.CodeConflict, "plan for I1 is at revision"},
		"plan revision on question": {question, func(r *flow.RecommendationRequest) { r.ProposalRevision, r.Answer = 3, "x" }, flow.CodeInvalid, "takes no proposal_revision"},
		"choice not offered":        {plan, choiceOf("merge"), flow.CodeInvalid, `does not offer the choice "merge"; it offers approve, send-back`},
		"choice on a free ask":      {question, choiceOf(flow.RecommendationApprove), flow.CodeInvalid, "offers no fixed choices"},
		"answer on a choice ask":    {plan, answerOf("looks good"), flow.CodeInvalid, "offers fixed choices (approve, send-back)"},
		"nothing recommended":       {question, nil, flow.CodeInvalid, "exactly one of a choice, an answer or an abstention"},
		"two recommended":           {question, func(r *flow.RecommendationRequest) { r.Answer, r.Abstain = "x", true }, flow.CodeInvalid, "exactly one of"},
		"no reason":                 {question, func(r *flow.RecommendationRequest) { r.Answer, r.Reason = "x", " " }, flow.CodeInvalid, "needs a reason"},
		"no advisor":                {question, func(r *flow.RecommendationRequest) { r.Answer, r.Advisor = "x", "" }, flow.CodeInvalid, "needs a advisor"},
		"long reason":               {question, func(r *flow.RecommendationRequest) { r.Answer, r.Reason = "x", long }, flow.CodeInvalid, "reason is longer than 2000 characters"},
		"control in answer":         {question, answerOf("x\x00y"), flow.CodeInvalid, "answer must be valid UTF-8 without control characters"},
		"multi-line advisor":        {question, func(r *flow.RecommendationRequest) { r.Answer, r.Advisor = "x", "a\nb" }, flow.CodeInvalid, "single lines"},
		"credential in reason":      {question, func(r *flow.RecommendationRequest) { r.Answer, r.Reason = "x", "use "+token }, flow.CodeInvalid, "reason holds a run credential"},
		"credential in integrity":   {question, func(r *flow.RecommendationRequest) { r.Answer, r.Integrity = "x", token }, flow.CodeInvalid, "integrity document holds a run credential"},
		"large integrity": {question, func(r *flow.RecommendationRequest) {
			r.Answer, r.Integrity = "x", strings.Repeat("y", flow.MaxRecommendationIntegrityBytes+1)
		}, flow.CodeInvalid, "larger than 16384 bytes"},
		"control in integrity":    {question, func(r *flow.RecommendationRequest) { r.Answer, r.Integrity = "x", "\x1b[0m" }, flow.CodeInvalid, "integrity document must be valid UTF-8"},
		"confidence out of range": {question, func(r *flow.RecommendationRequest) { r.Answer, r.Confidence = "x", new(1.5) }, flow.CodeInvalid, "between 0 and 1"},
		"too many facts on answer": {question, func(r *flow.RecommendationRequest) {
			r.Answer, r.MissingFacts = "x", strings.Split("a b c d e f g h i j k", " ")
		}, flow.CodeInvalid, "at most 10 missing facts"},
		"too many facts": {question, abstaining(strings.Split("a b c d e f g h i j k", " ")...), flow.CodeInvalid, "at most 10 missing facts"},
		"blank fact":     {question, abstaining(""), flow.CodeInvalid, "needs a missing fact"},
		"unknown ask":    {"F99", answerOf("x"), flow.CodeNotFound, "F99"},
	} {
		t.Run(name, func(t *testing.T) {
			req := flow.RecommendationRequest{}
			if tc.flag != "F99" {
				req = h.recommendation(tc.flag, tc.edit)
			} else {
				tc.edit(&req)
			}
			before := h.eng.LastSeq()
			_, err := h.eng.AttachRecommendation(ctx(), "operator", "", tc.flag, req)
			wantCode(t, err, tc.code)
			if !strings.Contains(err.Error(), tc.want) || h.eng.LastSeq() != before {
				t.Fatalf("%v; want %q", err, tc.want)
			}
		})
	}
	t.Run("closed ask", func(t *testing.T) {
		h.ok(h.eng.ResolveFlag(ctx(), "pat", "", question, "postgres"))
		_, err := h.eng.AttachRecommendation(ctx(), "operator", "", question, h.recommendation(question, answerOf("x")))
		wantCode(t, err, flow.CodeConflict)
		if !strings.Contains(err.Error(), "already closed") {
			t.Fatal(err)
		}
	})
	t.Run("timed-out ask", func(t *testing.T) {
		h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskAnswer, "Which cache?", "pat"))
		req := h.recommendation("F3", answerOf("x"))
		h.tickPastAskTimeout()
		_, err := h.eng.AttachRecommendation(ctx(), "operator", "", "F3", req)
		wantCode(t, err, flow.CodeConflict)
	})
	t.Run("run token", func(t *testing.T) {
		h := newHarness(t, nil)
		h.backlog(1)
		h.approvedItem("I1", 1)
		claimed := h.ok(h.eng.Claim(ctx(), "laptop", "", "laptop", "", ""))
		h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskAnswer, "Which database?", "pat"))
		h.recommendMode(flow.RecommendationRecord)
		grant, err := h.eng.RunGrant(claimed.RunToken)
		if err != nil {
			t.Fatal(err)
		}
		flag := h.openAsk(flow.AskAnswer)
		_, err = h.eng.AttachRecommendation(flow.WithRunGrant(ctx(), grant), grant.Actor, "", flag, h.recommendation(flag, answerOf("x")))
		wantCode(t, err, flow.CodeForbidden)
	})
}

func TestRecommendationIsAdvisoryOnly(t *testing.T) {
	for _, choice := range []string{flow.DeployChoiceRunAgain, flow.DeployChoiceFixForward, flow.DeployChoiceRevert, flow.DeployChoiceDeployDone, flow.DeployChoiceDrop} {
		t.Run(choice, func(t *testing.T) {
			h := newHarness(t, nil)
			flag := h.failedDeploy()
			question, timeout, resolved := h.deployQuestion(flag), h.flag(flag).TimeoutAt, len(h.loggedEvents(flow.EvFlagResolved))
			h.recommendMode(flow.RecommendationRecord)
			h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, choiceOf(choice))))
			h.ok(h.eng.Tick(ctx()))
			if !h.flagOpen(flag) || !slices.Equal(h.deployChoices("I1"), flow.DeployChoices) || h.deployQuestion(flag) != question || !h.flag(flag).TimeoutAt.Equal(timeout) {
				t.Fatal("a recommendation changed the ask")
			}
			if acceptedRunAgain(t, h.eng.EventsAfter(0, 0)) != nil || len(h.loggedEvents(flow.EvFlagResolved)) != resolved {
				t.Fatal("a recommendation was acted on")
			}
		})
	}
	t.Run("plan approval keeps its gate", func(t *testing.T) {
		h := newHarness(t, nil)
		flag := h.planApprovalAsk()
		h.recommendMode(flow.RecommendationRecord)
		before := h.flag(flag)
		h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, choiceOf(flow.RecommendationApprove))))
		h.ok(h.eng.Tick(ctx()))
		after := h.flag(flag)
		if after.Closed || after.Question != before.Question || after.Owner != before.Owner || !after.TimeoutAt.Equal(before.TimeoutAt) || h.item("I1").Status != flow.ItemPlanning {
			t.Fatal(before, after)
		}
	})
}

func TestRecommendationRecordModeShowsNothing(t *testing.T) {
	h := newHarness(t, nil)
	flag := h.questionAsk()
	h.recommendMode(flow.RecommendationRecord)
	const reason = "the table has nine rows and an index already"
	h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, func(r *flow.RecommendationRequest) {
		r.Answer, r.Reason, r.Integrity = "use the existing index", reason, `{"signed": "opaque"}`
	})))
	var surfaces []any
	h.eng.View(func(s *flow.State) {
		surfaces = append(surfaces, s.FlagView(s.Flags[flag]), s.ItemView("I1"), s.Flags)
	})
	surfaces = append(surfaces, h.inbox("pat"))
	for _, surface := range surfaces {
		data, err := json.Marshal(surface)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), reason) || strings.Contains(string(data), "existing index") {
			t.Fatalf("record mode displayed the recommendation: %s", data)
		}
	}
	rec := h.currentRecommendation(flag)
	if rec == nil || rec.Integrity != `{"signed": "opaque"}` || rec.Reason != reason {
		t.Fatal(rec)
	}
}

func TestRecommendationReplacementAbstentionAndStaleness(t *testing.T) {
	t.Run("a newer recommendation replaces the current one", func(t *testing.T) {
		h := newHarness(t, nil)
		flag := h.questionAsk()
		h.recommendMode(flow.RecommendationRecord)
		h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, answerOf("postgres"))))
		h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, abstaining("expected row count", "latency budget"))))
		rec := h.currentRecommendation(flag)
		if rec == nil || rec.ID != flag+".r2" || rec.Replaces != flag+".r1" || !rec.Abstain || rec.Choice != "" || rec.Answer != "" || !slices.Equal(rec.MissingFacts, []string{"expected row count", "latency budget"}) {
			t.Fatal(rec)
		}
		if attached := h.loggedEvents(flow.EvRecommendationAttached); len(attached) != 2 || !strings.Contains(string(attached[0].Data), `"answer":"postgres"`) {
			t.Fatal(attached)
		}
		h.ok(h.eng.ResolveFlag(ctx(), "pat", "", flag, "sqlite"))
		if link := h.resolution(flag); link != (resolvedLink{FlagID: flag, Recommendation: flag + ".r2", RecommendationDisplay: flow.RecommendationRecord, RecommendationDecision: flow.RecommendationAbstained}) {
			t.Fatal(link)
		}
	})
	t.Run("an owner change", func(t *testing.T) {
		h := newHarness(t, nil)
		flag := h.questionAsk()
		h.recommendMode(flow.RecommendationRecord)
		h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, answerOf("postgres"))))
		h.ok(h.eng.SetOwner(ctx(), "pat", "", "I1", "sam"))
		if h.flag(flag).Owner != "sam" || h.currentRecommendation(flag) != nil {
			t.Fatal("an owner change left the recommendation current")
		}
		h.eng = h.reload()
		if h.currentRecommendation(flag) != nil {
			t.Fatal("staleness did not replay")
		}
		h.ok(h.eng.ResolveFlag(ctx(), "sam", "", flag, "sqlite"))
		if link := h.resolution(flag); link.Recommendation != "" || link.RecommendationDecision != "" {
			t.Fatal(link)
		}
		if len(h.loggedEvents(flow.EvRecommendationAttached)) != 1 {
			t.Fatal("the stale recommendation left the event log")
		}
	})
	t.Run("an owner handoff and back", func(t *testing.T) {
		h := newHarness(t, nil)
		flag := h.questionAsk()
		h.recommendMode(flow.RecommendationRecord)
		h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, answerOf("postgres"))))
		h.ok(h.eng.SetOwner(ctx(), "pat", "", "I1", "sam"))
		h.ok(h.eng.SetOwner(ctx(), "sam", "", "I1", "pat"))
		if h.flag(flag).Owner != "pat" || h.currentRecommendation(flag) != nil {
			t.Fatal("handing the ask back to its first owner made the stale recommendation current again")
		}
		h.eng = h.reload()
		if h.currentRecommendation(flag) != nil {
			t.Fatal("staleness after a handoff and back did not replay")
		}
		h.ok(h.eng.ResolveFlag(ctx(), "pat", "", flag, "sqlite"))
		if link := h.resolution(flag); link.Recommendation != "" || link.RecommendationDecision != "" {
			t.Fatal(link)
		}
	})
	t.Run("a criteria revision", func(t *testing.T) {
		h := newHarness(t, nil)
		h.backlog(1)
		h.approvedItem("I1", 1)
		h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskAnswer, "Which database?", "pat"))
		flag := h.openAsk(flow.AskAnswer)
		h.recommendMode(flow.RecommendationRecord)
		req := h.recommendation(flag, answerOf("postgres"))
		h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, req))
		revision := h.item("I1").CriteriaRevision
		h.ok(h.eng.ReviseCriteria(ctx(), "pat", "", flow.ReviseCriteriaRequest{Target: flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, Criteria: []string{"data is stored"}, Reason: "clarify", Revision: &revision}))
		if h.currentRecommendation(flag) != nil {
			t.Fatal("a criteria revision left the recommendation current")
		}
		_, err := h.eng.AttachRecommendation(ctx(), "operator", "", flag, req)
		wantCode(t, err, flow.CodeConflict)
		h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, answerOf("postgres"))))
		if rec := h.currentRecommendation(flag); rec == nil || rec.ID != flag+".r2" || rec.Replaces != "" {
			t.Fatal(rec)
		}
	})
	t.Run("a new plan revision", func(t *testing.T) {
		h := newHarness(t, nil)
		flag := h.planApprovalAsk()
		h.recommendMode(flow.RecommendationRecord)
		h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, choiceOf(flow.RecommendationApprove))))
		h.ok(h.eng.ProposePlan(ctx(), "test", "", "I1", []flow.SliceSpec{{Title: "slice 1", Repo: "acme/app", Approvers: []string{"rev"}}, {Title: "slice 2", Repo: "acme/app"}}, ""))
		if h.currentRecommendation(flag) != nil {
			t.Fatal("the superseded approval ask kept a recommendation")
		}
		if link := h.resolution(flag); link.Recommendation != flag+".r1" || link.RecommendationDecision != flow.RecommendationNoDecision {
			t.Fatal(link)
		}
		if next := h.item("I1").ProposalFlag; next == flag || h.currentRecommendation(next) != nil {
			t.Fatal("the new approval ask inherited a recommendation")
		}
	})
}

func TestRecommendationResolutionLink(t *testing.T) {
	t.Run("plan approval without listed choices", func(t *testing.T) {
		for name, tc := range map[string]struct {
			recommend, want string
			decide          func(h *harness)
		}{
			"approve as recommended": {flow.RecommendationApprove, flow.RecommendationEqual, func(h *harness) { h.ok(h.eng.ApprovePlan(ctx(), "pat", "", "I1", nil)) }},
			"approve against advice": {flow.RecommendationSendBack, flow.RecommendationDiffers, func(h *harness) { h.ok(h.eng.ApprovePlan(ctx(), "pat", "", "I1", nil)) }},
			"decline as recommended": {flow.RecommendationSendBack, flow.RecommendationEqual, func(h *harness) { h.ok(h.eng.SendBackPlan(ctx(), "pat", "", "I1", "too broad")) }},
			"decline against advice": {flow.RecommendationApprove, flow.RecommendationDiffers, func(h *harness) { h.ok(h.eng.SendBackPlan(ctx(), "pat", "", "I1", "too broad")) }},
		} {
			t.Run(name, func(t *testing.T) {
				h := newHarness(t, nil)
				flag := h.planApprovalAsk()
				h.recommendMode(flow.RecommendationRecord)
				h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, choiceOf(tc.recommend))))
				tc.decide(h)
				if link := h.resolution(flag); link != (resolvedLink{FlagID: flag, Recommendation: flag + ".r1", RecommendationDisplay: flow.RecommendationRecord, RecommendationDecision: tc.want}) {
					t.Fatal(link)
				}
			})
		}
	})
	t.Run("amend approval without listed choices", func(t *testing.T) {
		for name, tc := range map[string]struct {
			recommend, want string
			approve         bool
		}{
			"approve": {flow.RecommendationApprove, flow.RecommendationEqual, true},
			"decline": {flow.RecommendationApprove, flow.RecommendationDiffers, false},
		} {
			t.Run(name, func(t *testing.T) {
				h := amendHarness(t, false, true)
				claim, result := claimAmend(h, "planner", "", "I1")
				h.ok(h.eng.ProposePlanForRun(amendToken(h, result), "planner", "", claim.RunID, "I1", amendPatch()))
				it := h.item("I1")
				flag, revision := it.Amend.Flag, it.Amend.Revision
				if flag == "" {
					t.Fatal("the amend raised no approval ask")
				}
				h.recommendMode(flow.RecommendationShow)
				req := h.recommendation(flag, choiceOf(tc.recommend))
				if req.ProposalRevision != revision {
					t.Fatal(req)
				}
				h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, req))
				if tc.approve {
					h.ok(h.eng.ApprovePlanAtRevision(ctx(), "pat", "", "I1", nil, &revision))
				} else {
					h.ok(h.eng.SendBackPlanAtRevision(ctx(), "pat", "", "I1", "Revise", &revision))
				}
				if link := h.resolution(flag); link != (resolvedLink{FlagID: flag, Recommendation: flag + ".r1", RecommendationDisplay: flow.RecommendationShow, RecommendationDecision: tc.want}) {
					t.Fatal(link)
				}
			})
		}
	})
	t.Run("failed deploy choices", func(t *testing.T) {
		for name, tc := range map[string]struct {
			recommend, choice, text, want string
		}{
			"plain answer runs again":   {flow.DeployChoiceRunAgain, "", "try again", flow.RecommendationEqual},
			"choice equals":             {flow.DeployChoiceRevert, flow.DeployChoiceRevert, "because", flow.RecommendationEqual},
			"choice differs":            {flow.DeployChoiceRevert, flow.DeployChoiceFixForward, "because", flow.RecommendationDiffers},
			"plain answer against drop": {flow.DeployChoiceDrop, "", "try again", flow.RecommendationDiffers},
			// A plain answer whose text merely reads like a choice answer still runs the deploy again.
			"plain answer reading like drop":            {flow.DeployChoiceDrop, "", "drop: not yet", flow.RecommendationDiffers},
			"plain answer reading like drop runs again": {flow.DeployChoiceRunAgain, "", "drop: not yet", flow.RecommendationEqual},
		} {
			t.Run(name, func(t *testing.T) {
				h := newHarness(t, nil)
				flag := h.failedDeploy()
				h.recommendMode(flow.RecommendationRecord)
				h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, choiceOf(tc.recommend))))
				if tc.choice == "" {
					h.ok(h.eng.ResolveFlag(ctx(), "pat", "", flag, tc.text))
				} else {
					h.ok(h.eng.ResolveDeployFailure(ctx(), "pat", "", flag, tc.choice, tc.text, ""))
				}
				if link := h.resolution(flag); link.Recommendation != flag+".r1" || link.RecommendationDecision != tc.want {
					t.Fatal(link)
				}
			})
		}
	})
	t.Run("free-text answers are not compared", func(t *testing.T) {
		h := newHarness(t, nil)
		flag := h.questionAsk()
		h.recommendMode(flow.RecommendationRecord)
		h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, answerOf("postgres"))))
		h.ok(h.eng.ResolveFlag(ctx(), "pat", "", flag, "postgres"))
		if link := h.resolution(flag); link.RecommendationDecision != flow.RecommendationNotCompared || link.Recommendation != flag+".r1" {
			t.Fatal(link)
		}
	})
	t.Run("closure without a person's decision", func(t *testing.T) {
		h := newHarness(t, nil)
		flag := h.planApprovalAsk()
		h.recommendMode(flow.RecommendationRecord)
		h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, abstaining("budget"))))
		h.ok(h.eng.DropPlan(ctx(), "pat", "", "I1"))
		if link := h.resolution(flag); link.RecommendationDecision != flow.RecommendationNoDecision || link.Recommendation != flag+".r1" {
			t.Fatal(link)
		}
	})
	t.Run("a timeout records no decision", func(t *testing.T) {
		h := newHarness(t, nil)
		flag := h.questionAsk()
		h.recommendMode(flow.RecommendationRecord)
		h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, answerOf("postgres"))))
		h.tickPastAskTimeout()
		if h.flag(flag).Outcome != "timed_out" || len(h.loggedEvents(flow.EvFlagResolved)) != 0 {
			t.Fatal(h.flag(flag))
		}
	})
	t.Run("an ask without a recommendation records no link", func(t *testing.T) {
		h := newHarness(t, nil)
		flag := h.questionAsk()
		h.recommendMode(flow.RecommendationRecord)
		h.ok(h.eng.ResolveFlag(ctx(), "pat", "", flag, "postgres"))
		for _, event := range h.loggedEvents(flow.EvFlagResolved) {
			if strings.Contains(string(event.Data), "recommendation") {
				t.Fatal(string(event.Data))
			}
		}
	})
}

func TestRecommendationRequestRetryReturnsTheOriginalResult(t *testing.T) {
	h := newHarness(t, nil)
	flag := h.questionAsk()
	h.recommendMode(flow.RecommendationRecord)
	req := h.recommendation(flag, answerOf("postgres"))
	first := h.ok(h.eng.AttachRecommendation(ctx(), "operator", "advice-1", flag, req))
	h.eng = h.reload()
	again := h.ok(h.eng.AttachRecommendation(ctx(), "operator", "advice-1", flag, req))
	if !again.Duplicate || len(again.Events) != 1 || again.Events[0].ID != first.Events[0].ID {
		t.Fatal(again)
	}
	changed := req
	changed.Answer = "sqlite"
	_, err := h.eng.AttachRecommendation(ctx(), "operator", "advice-1", flag, changed)
	wantCode(t, err, flow.CodeConflict)
	if len(h.loggedEvents(flow.EvRecommendationAttached)) != 1 {
		t.Fatal("a retry recorded a second recommendation")
	}
}

func TestRecommendationEventsAreKnown(t *testing.T) {
	for _, event := range []string{flow.EvRecommendationAttached, flow.EvWorkstreamRecommendationSet} {
		if !flow.KnownEventType(event) {
			t.Fatal(event)
		}
	}
}

func TestRecommendationChoicesOnAPlanThatCannotBeSentBack(t *testing.T) {
	attach := func(h *harness, flag string, edit func(*flow.RecommendationRequest)) error {
		h.t.Helper()
		_, err := h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, edit))
		return err
	}
	for _, scenario := range []string{"backlog authored", "replaced by hand"} {
		t.Run(scenario, func(t *testing.T) {
			h := newHarness(t, nil)
			h.ok(h.eng.SyncBacklog(ctx(), "pat", "", "", []flow.BacklogItem{{Ref: "ACME-1", Title: "Export", Owner: "pat", Slices: gateTestSlices}}))
			h.ok(h.eng.StartPlan(ctx(), "pat", "", "default", "I1"))
			if scenario == "replaced by hand" {
				h.ok(h.eng.ProposePlan(ctx(), "test", "", "I1", gateTestSlices, "sam"))
			}
			h.recommendMode(flow.RecommendationRecord)
			flag := h.item("I1").ProposalFlag
			before := h.eng.LastSeq()
			err := attach(h, flag, choiceOf(flow.RecommendationSendBack))
			wantCode(t, err, flow.CodeInvalid)
			if !strings.Contains(err.Error(), `does not offer the choice "send-back"; it offers approve`) || h.eng.LastSeq() != before {
				t.Fatal(err)
			}
			if _, err := h.eng.SendBackPlan(ctx(), "pat", "", "I1", "split it"); flow.CodeOf(err) != flow.CodeConflict {
				t.Fatal("the plan could be sent back", err)
			}
			h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, choiceOf(flow.RecommendationApprove))))
			h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, abstaining("who reads the export"))))
			if rec := h.currentRecommendation(flag); rec == nil || !rec.Abstain {
				t.Fatal(rec)
			}
		})
	}
	both := func(t *testing.T, h *harness, flag string) {
		t.Helper()
		for _, choice := range []string{flow.RecommendationSendBack, flow.RecommendationApprove} {
			h.ok(h.eng.AttachRecommendation(ctx(), "operator", "", flag, h.recommendation(flag, choiceOf(choice))))
			if rec := h.currentRecommendation(flag); rec == nil || rec.Choice != choice {
				t.Fatal(choice, rec)
			}
		}
	}
	t.Run("planner proposal", func(t *testing.T) {
		h := newHarness(t, nil)
		flag := h.planApprovalAsk()
		h.recommendMode(flow.RecommendationRecord)
		both(t, h, flag)
	})
	t.Run("amend", func(t *testing.T) {
		h := amendHarness(t, false, true)
		claim, result := claimAmend(h, "planner", "", "I1")
		h.ok(h.eng.ProposePlanForRun(amendToken(h, result), "planner", "", claim.RunID, "I1", amendPatch()))
		it := h.item("I1")
		if it.Amend == nil || it.Amend.Flag == "" || it.ProposalFlag == it.Amend.Flag {
			t.Fatal(it.Amend)
		}
		h.recommendMode(flow.RecommendationRecord)
		both(t, h, it.Amend.Flag)
	})
}
