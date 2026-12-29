package flow_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/instance"
)

func advisorHarness(t *testing.T) *harness {
	t.Helper()
	return advisorHarnessWith(t, nil)
}

func advisorHarnessWith(t *testing.T, edit func(*flow.Config)) *harness {
	t.Helper()
	registry, err := (instance.Config{
		Commands: []instance.RegisteredCommand{
			{Name: "advice", Kind: "advise", Command: []string{"true"}, Actor: "operator", Params: []instance.Parameter{{Name: "model", Pattern: "[a-z]+"}}},
			{Name: "chat", Kind: "publish", Command: []string{"true"}},
		},
	}).LoopPolicy(nil)
	if err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, func(cfg *flow.Config) {
		cfg.Loops = registry
		if edit != nil {
			edit(cfg)
		}
	})
	h.ok(h.eng.SeedOwners(ctx(), "operator", map[string][]string{"default": {"owner"}}))
	return h
}

func adviceSpec(edit func(*flow.AdvisorSpec)) flow.AdvisorSpec {
	spec := flow.DefaultAdvisorSpec()
	spec.Name, spec.Command = "advice", "advice"
	if edit != nil {
		edit(&spec)
	}
	return spec
}

func (h *harness) addAdvisor(edit func(*flow.AdvisorSpec)) {
	h.t.Helper()
	h.recommendMode(flow.RecommendationRecord)
	h.ok(h.eng.AddAdvisor(ctx(), "owner", "", "default", adviceSpec(edit)))
}

func (h *harness) storedAdvisor() *flow.StoredAdvisor {
	var found *flow.StoredAdvisor
	h.eng.View(func(st *flow.State) {
		if a := st.Workstreams["default"].Advisors["advice"]; a != nil {
			copy := *a
			found = &copy
		}
	})
	return found
}

func (h *harness) advisorBatch() flow.AdvisorBatch {
	h.t.Helper()
	batch, err := h.eng.AdvisorBatch(ctx(), "operator", "default", "advice", 50)
	if err != nil {
		h.t.Fatal(err)
	}
	return batch
}

func (h *harness) advanceAdvisor(batch flow.AdvisorBatch) {
	h.t.Helper()
	h.recordAdvisor(func(ctx context.Context, actor, workstream, name string, asks []flow.AdvisorDelivered) (flow.Result, error) {
		return h.eng.AdvanceAdvisor(ctx, actor, workstream, name, 0, asks)
	}, batch)
}

// recordAdvisor records batch's asks through one of the engine's advisor record calls: DispatchAdvisor,
// FinishAdvisor or AdvanceAdvisor.
func (h *harness) recordAdvisor(record func(context.Context, string, string, string, []flow.AdvisorDelivered) (flow.Result, error), batch flow.AdvisorBatch) {
	h.t.Helper()
	var asks []flow.AdvisorDelivered
	for _, ask := range batch.Asks {
		asks = append(asks, flow.AdvisorDelivered{FlagID: ask.FlagID, Token: ask.Token})
	}
	h.ok(record(ctx(), "operator", "default", "advice", asks))
}

func batchFlags(batch flow.AdvisorBatch) []string {
	var flags []string
	for _, ask := range batch.Asks {
		flags = append(flags, ask.FlagID)
	}
	return flags
}

func (h *harness) attachAdvice(ask flow.AdvisorAsk, edit func(*flow.AdvisorReply)) (flow.Result, error) {
	reply := flow.AdvisorReply{FlagID: ask.FlagID, Token: ask.Token, Reason: "the advisor read the evidence", Confidence: "medium"}
	if len(ask.Choices) > 0 {
		reply.Choice = ask.Choices[0].ID
	} else {
		reply.Answer = "postgres"
	}
	if edit != nil {
		edit(&reply)
	}
	revision := h.storedAdvisor().CursorRevision
	return h.eng.AttachAdvisorRecommendation(ctx(), "operator", flow.AdvisorRequestID("default", "advice", revision, ask.FlagID, ask.Token, ask.Delivery), "default", "advice",
		flow.AdvisorAttach{AdvisorReply: reply, AdvisorRevision: revision, Delivery: ask.Delivery, Resend: advisorResend(ask)})
}

func advisorResend(ask flow.AdvisorAsk) string {
	switch {
	case ask.Recheck:
		return flow.RecommendationRecheck
	case ask.Retry:
		return flow.RecommendationRetry
	}
	return ""
}

func TestAdvisorManagement(t *testing.T) {
	h := advisorHarness(t)
	refused(h, flow.CodeConflict, "recommendation.mode off", func() (flow.Result, error) {
		return h.eng.AddAdvisor(ctx(), "owner", "", "default", adviceSpec(nil))
	})
	h.recommendMode(flow.RecommendationRecord)
	for want, edit := range map[string]func(*flow.AdvisorSpec){
		"command chat is not registered for advise":   func(s *flow.AdvisorSpec) { s.Command = "chat" },
		"command missing is not registered":           func(s *flow.AdvisorSpec) { s.Command = "missing" },
		"command advice has an undeclared parameter":  func(s *flow.AdvisorSpec) { s.Params = map[string]string{"token": "x"} },
		"command advice has an invalid parameter":     func(s *flow.AdvisorSpec) { s.Params = map[string]string{"model": "Big!"} },
		"batch must be 1 to 50":                       func(s *flow.AdvisorSpec) { s.Batch = 51 },
		"concurrency must be 1 to 4":                  func(s *flow.AdvisorSpec) { s.Concurrency = 0 },
		"timeout must be a duration from 1s to 30m0s": func(s *flow.AdvisorSpec) { s.Timeout = "31m" },
		"max_failures must be 1 to 20":                func(s *flow.AdvisorSpec) { s.MaxFailures = 0 },
		"recheck must be empty or a duration":         func(s *flow.AdvisorSpec) { s.Recheck = "10s" },
		"every must be a positive duration":           func(s *flow.AdvisorSpec) { s.Every = "soon" },
		"only a source can be a watcher":              func(s *flow.AdvisorSpec) { s.Watch = &flow.WatchSpec{} },
	} {
		refused(h, flow.CodeInvalid, want, func() (flow.Result, error) {
			return h.eng.AddAdvisor(ctx(), "owner", "", "default", adviceSpec(edit))
		})
	}
	for _, actor := range []string{"stranger", ""} {
		refused(h, flow.CodeForbidden, "owner or operator", func() (flow.Result, error) {
			return h.eng.AddAdvisor(ctx(), actor, "", "default", adviceSpec(nil))
		})
	}
	h.ok(h.eng.AddAdvisor(ctx(), "owner", "", "default", adviceSpec(func(s *flow.AdvisorSpec) { s.Params = map[string]string{"model": "small"} })))
	added := h.storedAdvisor()
	if added == nil || added.Every != "1m" || added.Batch != 10 || added.Concurrency != 1 || added.Timeout != "2m" || added.MaxFailures != 5 || added.Recheck != "" || added.Paused {
		t.Fatalf("added advisor: %+v", added)
	}
	refused(h, flow.CodeConflict, "a stored loop with this name already exists", func() (flow.Result, error) {
		return h.eng.AddAdvisor(ctx(), "owner", "", "default", adviceSpec(nil))
	})
	publisher := flow.DefaultPublisherSpec()
	publisher.Name, publisher.Command = "advice", "chat"
	refused(h, flow.CodeConflict, "a stored loop with this name already exists", func() (flow.Result, error) {
		return h.eng.AddPublisher(ctx(), "owner", "", "default", publisher)
	})
	before := h.eng.LastSeq()
	h.ok(h.eng.SetAdvisor(ctx(), "owner", "", "default", "advice", flow.AdvisorPatch{}))
	if h.eng.LastSeq() != before {
		t.Fatal("an unchanged advisor wrote an event")
	}
	recheck, batch := "1h", 3
	h.ok(h.eng.SetAdvisor(ctx(), "operator", "", "default", "advice", flow.AdvisorPatch{Recheck: &recheck, Batch: &batch}))
	if set := h.storedAdvisor(); set.Recheck != "1h" || set.Batch != 3 || set.Params["model"] != "small" || set.Revision <= added.Revision {
		t.Fatalf("set advisor: %+v", set)
	}
	h.ok(h.eng.PauseAdvisor(ctx(), "owner", "", "default", "advice"))
	paused := h.storedAdvisor()
	if !paused.Paused {
		t.Fatal("advisor not paused")
	}
	if _, err := h.eng.AdvisorBatch(ctx(), "operator", "default", "advice", 10); flow.CodeOf(err) != flow.CodeConflict {
		t.Fatal("a paused advisor offered a batch", err)
	}
	h.ok(h.eng.ResumeAdvisor(ctx(), "owner", "", "default", "advice"))
	resumed := h.storedAdvisor()
	if resumed.Paused || resumed.Revision <= paused.Revision {
		t.Fatalf("resumed advisor: %+v", resumed)
	}
	// Resuming a running advisor still writes an event and a new revision, which restarts a host loop stopped
	// after repeated failures.
	h.ok(h.eng.ResumeAdvisor(ctx(), "owner", "", "default", "advice"))
	if again := h.storedAdvisor(); again.Paused || again.Revision <= resumed.Revision {
		t.Fatalf("resume on a running advisor: %+v", again)
	}
	h.eng = h.reload()
	if replayed := h.storedAdvisor(); replayed == nil || replayed.Recheck != "1h" || replayed.Paused {
		t.Fatalf("replayed advisor: %+v", replayed)
	}
	h.ok(h.eng.RemoveAdvisor(ctx(), "owner", "", "default", "advice"))
	if h.storedAdvisor() != nil {
		t.Fatal("advisor not removed")
	}
	for _, event := range []string{flow.EvAdvisorSet, flow.EvAdvisorRemoved, flow.EvAdvisorPaused, flow.EvAdvisorResumed, flow.EvAdvisorAdvanced, flow.EvAdvisorDispatched, flow.EvAdvisorFinished, flow.EvAdvisorFailed} {
		if !flow.KnownEventType(event) {
			t.Fatal(event)
		}
	}
}

func TestAdvisorWithNoAdvisorChangesNothing(t *testing.T) {
	h := advisorHarness(t)
	flag := h.questionAsk()
	h.recommendMode(flow.RecommendationRecord)
	h.ok(h.eng.ResolveFlag(ctx(), "pat", "", flag, "sqlite"))
	if link := h.resolution(flag); link != (resolvedLink{FlagID: flag}) {
		t.Fatal(link)
	}
	if _, err := h.eng.AdvisorBatch(ctx(), "operator", "default", "advice", 10); flow.CodeOf(err) != flow.CodeNotFound {
		t.Fatal(err)
	}
}

func TestAdvisorTriggers(t *testing.T) {
	t.Run("an ask raised for a person, then its owner and criteria change", func(t *testing.T) {
		h := advisorHarness(t)
		h.addAdvisor(nil)
		if batch := h.advisorBatch(); len(batch.Asks) != 0 || batch.SchemaVersion != flow.AdvisorSchemaVersion {
			t.Fatalf("empty workstream batch: %+v", batch)
		}
		h.backlog(1)
		h.approvedItem("I1", 1)
		h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskAnswer, "Which database?", "pat"))
		flag := h.openAsk(flow.AskAnswer)
		first := h.advisorBatch()
		if !slices.Equal(batchFlags(first), []string{flag}) || first.Asks[0].Delivery != 1 || first.Asks[0].Recheck {
			t.Fatalf("raised ask batch: %+v", first)
		}
		ask := first.Asks[0]
		if ask.Owner != flow.AdvisorOwnerID("default", "pat") || strings.Contains(ask.Owner, "pat") || ask.RaisedSeq == 0 || ask.ItemID != "I1" || ask.Kind != flow.AskAnswer {
			t.Fatalf("ask identity: %+v", ask)
		}
		h.advanceAdvisor(first)
		if again := h.advisorBatch(); len(again.Asks) != 0 {
			t.Fatalf("an unchanged ask was sent again: %+v", again.Asks)
		}
		h.ok(h.eng.SetOwner(ctx(), "pat", "", "I1", "sam"))
		owner := h.advisorBatch()
		if !slices.Equal(batchFlags(owner), []string{flag}) || owner.Asks[0].Token == ask.Token || owner.Asks[0].Owner != flow.AdvisorOwnerID("default", "sam") || owner.Asks[0].Delivery != 1 {
			t.Fatalf("owner change batch: %+v", owner.Asks)
		}
		h.advanceAdvisor(owner)
		h.ok(h.eng.SetOwner(ctx(), "sam", "", "I1", "pat"))
		back := h.advisorBatch()
		if !slices.Equal(batchFlags(back), []string{flag}) || back.Asks[0].Token == ask.Token {
			t.Fatalf("an owner handoff and back reused the first token: %+v", back.Asks)
		}
		h.advanceAdvisor(back)
		revision := h.item("I1").CriteriaRevision
		h.ok(h.eng.ReviseCriteria(ctx(), "pat", "", flow.ReviseCriteriaRequest{Target: flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, Criteria: []string{"data is stored"}, Reason: "clarify", Revision: &revision}))
		criteria := h.advisorBatch()
		if !slices.Equal(batchFlags(criteria), []string{flag}) || criteria.Asks[0].CriteriaRevision == ask.CriteriaRevision {
			t.Fatalf("criteria revision batch: %+v", criteria.Asks)
		}
		h.advanceAdvisor(criteria)
		h.eng = h.reload()
		if replayed := h.advisorBatch(); len(replayed.Asks) != 0 {
			t.Fatalf("the cursor did not replay: %+v", replayed.Asks)
		}
	})
	t.Run("a new proposal revision", func(t *testing.T) {
		h := advisorHarness(t)
		flag := h.planApprovalAsk()
		h.addAdvisor(nil)
		first := h.advisorBatch()
		if !slices.Equal(batchFlags(first), []string{flag}) || first.Asks[0].ProposalSeq == 0 || first.Asks[0].ProposalAt.IsZero() {
			t.Fatalf("plan ask batch: %+v", first.Asks)
		}
		h.advanceAdvisor(first)
		h.ok(h.eng.ProposePlan(ctx(), "test", "", "I1", []flow.SliceSpec{{Title: "slice 1", Repo: "acme/app", Approvers: []string{"rev"}}, {Title: "slice 2", Repo: "acme/app"}}, ""))
		next := h.item("I1").ProposalFlag
		revised := h.advisorBatch()
		if !slices.Equal(batchFlags(revised), []string{next}) || revised.Asks[0].ProposalSeq <= first.Asks[0].ProposalSeq {
			t.Fatalf("revised plan batch: %+v", revised.Asks)
		}
	})
	t.Run("an unchanged ask is sent again only after the recheck interval", func(t *testing.T) {
		h := advisorHarness(t)
		h.addAdvisor(func(s *flow.AdvisorSpec) { s.Recheck = "1h" })
		flag := h.questionAsk()
		first := h.advisorBatch()
		h.advanceAdvisor(first)
		h.clock.advance(59 * time.Minute)
		if early := h.advisorBatch(); len(early.Asks) != 0 {
			t.Fatalf("rechecked before the interval: %+v", early.Asks)
		}
		h.clock.advance(time.Minute)
		recheck := h.advisorBatch()
		if !slices.Equal(batchFlags(recheck), []string{flag}) || !recheck.Asks[0].Recheck || recheck.Asks[0].Delivery != 2 || recheck.Asks[0].Token != first.Asks[0].Token {
			t.Fatalf("recheck batch: %+v", recheck.Asks)
		}
		if flow.AdvisorRequestID("default", "advice", 1, flag, first.Asks[0].Token, 1) == flow.AdvisorRequestID("default", "advice", 1, flag, first.Asks[0].Token, 2) {
			t.Fatal("a recheck delivery reused the first delivery's request ID")
		}
	})
	t.Run("a closed ask and a paused advisor", func(t *testing.T) {
		h := advisorHarness(t)
		h.addAdvisor(nil)
		flag := h.questionAsk()
		h.ok(h.eng.ResolveFlag(ctx(), "pat", "", flag, "sqlite"))
		if batch := h.advisorBatch(); len(batch.Asks) != 0 {
			t.Fatalf("a decided ask was offered: %+v", batch.Asks)
		}
	})
}

func TestAdvisorChoicesAreTheAsksChoices(t *testing.T) {
	ids := func(ask flow.AdvisorAsk) []string {
		out := []string{}
		for _, choice := range ask.Choices {
			if choice.Label == "" {
				t.Fatalf("choice without a label: %+v", choice)
			}
			out = append(out, choice.ID)
		}
		return out
	}
	t.Run("a free-text ask lists no choices", func(t *testing.T) {
		h := advisorHarness(t)
		h.addAdvisor(nil)
		h.questionAsk()
		batch := h.advisorBatch()
		data, _ := json.Marshal(batch.Asks[0])
		if len(batch.Asks[0].Choices) != 0 || !bytes.Contains(data, []byte(`"choices":[]`)) {
			t.Fatalf("free-text choices: %s", data)
		}
		_, err := h.attachAdvice(batch.Asks[0], func(r *flow.AdvisorReply) { r.Answer, r.Choice = "", "approve" })
		wantCode(t, err, flow.CodeInvalid)
		h.ok(h.attachAdvice(batch.Asks[0], nil))
	})
	t.Run("a plan proposal offers approve and send-back", func(t *testing.T) {
		h := advisorHarness(t)
		h.planApprovalAsk()
		h.addAdvisor(nil)
		ask := h.advisorBatch().Asks[0]
		if got := ids(ask); !slices.Equal(got, []string{flow.RecommendationApprove, flow.RecommendationSendBack}) {
			t.Fatal(got)
		}
		// Each delivery attaches at most one recommendation, so each choice goes in as its own delivery.
		for i, choice := range ids(ask) {
			ask.Delivery = i + 1
			h.ok(h.attachAdvice(ask, func(r *flow.AdvisorReply) { r.Choice = choice; r.Reason = "choose " + choice }))
			if rec := h.currentRecommendation(ask.FlagID); rec == nil || rec.Choice != choice {
				t.Fatal(choice, rec)
			}
		}
	})
	t.Run("a backlog-authored plan offers approve only", func(t *testing.T) {
		h := advisorHarness(t)
		h.ok(h.eng.SyncBacklog(ctx(), "pat", "", "", []flow.BacklogItem{{Ref: "ACME-1", Title: "Export", Owner: "pat", Slices: gateTestSlices}}))
		h.ok(h.eng.StartPlan(ctx(), "pat", "", "default", "I1"))
		h.addAdvisor(nil)
		ask := h.advisorBatch().Asks[0]
		if got := ids(ask); !slices.Equal(got, []string{flow.RecommendationApprove}) {
			t.Fatal(got)
		}
		_, err := h.attachAdvice(ask, func(r *flow.AdvisorReply) { r.Choice = flow.RecommendationSendBack })
		wantCode(t, err, flow.CodeInvalid)
		h.ok(h.attachAdvice(ask, nil))
	})
}

func TestAdvisorAttach(t *testing.T) {
	t.Run("attaches as the registered actor, once per delivery", func(t *testing.T) {
		h := advisorHarness(t)
		h.addAdvisor(nil)
		flag := h.questionAsk()
		ask := h.advisorBatch().Asks[0]
		first := h.ok(h.attachAdvice(ask, func(r *flow.AdvisorReply) { r.Integrity = strings.Repeat("x", flow.MaxRecommendationIntegrityBytes) }))
		again := h.ok(h.attachAdvice(ask, func(r *flow.AdvisorReply) { r.Integrity = strings.Repeat("x", flow.MaxRecommendationIntegrityBytes) }))
		if len(first.Events) != 1 || !again.Duplicate || len(h.loggedEvents(flow.EvRecommendationAttached)) != 1 {
			t.Fatalf("a duplicated delivery attached twice: %+v / %+v", first, again)
		}
		rec := h.currentRecommendation(flag)
		if rec == nil || rec.By != "operator" || rec.Advisor != "advice" || rec.Owner != "pat" || rec.ConfidenceLevel != "medium" || rec.Answer != "postgres" {
			t.Fatalf("attached recommendation: %+v", rec)
		}
	})
	t.Run("an attach before a failed advance replays after a resume, not after a change", func(t *testing.T) {
		h := advisorHarness(t)
		h.addAdvisor(nil)
		flag := h.questionAsk()
		ask := h.advisorBatch().Asks[0]
		// The host attached, then its advance failed, so the cursor never moved.
		first := h.ok(h.attachAdvice(ask, nil))
		if len(first.Events) != 1 {
			t.Fatalf("first attach: %+v", first)
		}
		cursor := h.storedAdvisor().CursorRevision
		revision := h.storedAdvisor().Revision
		h.ok(h.eng.ResumeAdvisor(ctx(), "owner", "", "default", "advice"))
		if after := h.storedAdvisor(); after.Revision <= revision || after.CursorRevision != cursor {
			t.Fatalf("resume must restart the loop without resetting the cursor: revision %d -> %d, cursor revision %d -> %d", revision, after.Revision, cursor, after.CursorRevision)
		}
		h.eng = h.reload()
		if reloaded := h.storedAdvisor().CursorRevision; reloaded != cursor {
			t.Fatalf("cursor revision after reload: %d, want %d", reloaded, cursor)
		}
		resumed := h.advisorBatch()
		if !slices.Equal(batchFlags(resumed), []string{flag}) || resumed.Asks[0].Token != ask.Token || resumed.Asks[0].Delivery != ask.Delivery {
			t.Fatalf("the unadvanced ask after a resume: %+v", resumed.Asks)
		}
		again := h.ok(h.attachAdvice(resumed.Asks[0], nil))
		if !again.Duplicate || len(h.loggedEvents(flow.EvRecommendationAttached)) != 1 {
			t.Fatalf("an attach replayed after a resume recorded a second recommendation: %+v", again)
		}
		// A change resets the cursor, so the same ask comes back as a new delivery that attaches again.
		model := map[string]string{"model": "large"}
		h.ok(h.eng.SetAdvisor(ctx(), "owner", "", "default", "advice", flow.AdvisorPatch{SourcePatch: flow.SourcePatch{Params: &model}}))
		if h.storedAdvisor().CursorRevision == cursor {
			t.Fatal("a changed definition kept the cursor revision")
		}
		changed := h.advisorBatch()
		if !slices.Equal(batchFlags(changed), []string{flag}) {
			t.Fatalf("re-offer after a change: %+v", changed.Asks)
		}
		next := h.ok(h.attachAdvice(changed.Asks[0], func(r *flow.AdvisorReply) { r.Answer = "sqlite" }))
		if next.Duplicate || len(h.loggedEvents(flow.EvRecommendationAttached)) != 2 {
			t.Fatalf("a changed definition replayed the earlier attach: %+v", next)
		}
	})
	t.Run("a stale token is refused", func(t *testing.T) {
		h := advisorHarness(t)
		h.addAdvisor(nil)
		h.questionAsk()
		ask := h.advisorBatch().Asks[0]
		h.ok(h.eng.SetOwner(ctx(), "pat", "", "I1", "sam"))
		before := h.eng.LastSeq()
		_, err := h.attachAdvice(ask, nil)
		wantCode(t, err, flow.CodeConflict)
		if !strings.Contains(err.Error(), "stale") || h.eng.LastSeq() != before {
			t.Fatal(err)
		}
		forged := ask
		forged.Token = "v1.forged"
		_, err = h.attachAdvice(forged, nil)
		wantCode(t, err, flow.CodeConflict)
	})
	t.Run("an ask outside the advisor's workstream or a paused advisor is refused", func(t *testing.T) {
		h := advisorHarness(t)
		h.addAdvisor(nil)
		h.questionAsk()
		ask := h.advisorBatch().Asks[0]
		h.ok(h.eng.CreateWorkstream(ctx(), "operator", "", "other", flow.PartialLimits{}))
		_, err := h.eng.AttachAdvisorRecommendation(ctx(), "operator", "", "other", "advice", flow.AdvisorAttach{AdvisorReply: flow.AdvisorReply{FlagID: ask.FlagID, Token: ask.Token, Answer: "postgres", Reason: "r"}})
		wantCode(t, err, flow.CodeNotFound)
		h.ok(h.eng.PauseAdvisor(ctx(), "owner", "", "default", "advice"))
		_, err = h.attachAdvice(ask, nil)
		wantCode(t, err, flow.CodeConflict)
	})
	t.Run("a reply that is not exactly one recommendation is refused", func(t *testing.T) {
		h := advisorHarness(t)
		h.addAdvisor(nil)
		h.questionAsk()
		ask := h.advisorBatch().Asks[0]
		for name, edit := range map[string]func(*flow.AdvisorReply){
			"two kinds":       func(r *flow.AdvisorReply) { r.Abstain = true },
			"no reason":       func(r *flow.AdvisorReply) { r.Reason = "" },
			"bad confidence":  func(r *flow.AdvisorReply) { r.Confidence = "certain" },
			"large integrity": func(r *flow.AdvisorReply) { r.Integrity = strings.Repeat("x", flow.MaxRecommendationIntegrityBytes+1) },
			"too many facts":  func(r *flow.AdvisorReply) { r.MissingFacts = make([]string, flow.MaxRecommendationMissingFacts+1) },
			"long fact": func(r *flow.AdvisorReply) {
				r.MissingFacts = []string{strings.Repeat("x", flow.MaxRecommendationMissingFactRunes+1)}
			},
		} {
			if _, err := h.attachAdvice(ask, edit); flow.CodeOf(err) != flow.CodeInvalid {
				t.Errorf("%s: %v", name, err)
			}
		}
		h.ok(h.attachAdvice(ask, func(r *flow.AdvisorReply) {
			r.Answer, r.Abstain, r.MissingFacts = "", true, []string{"expected row count"}
		}))
	})
	t.Run("the batch carries no person's name beyond the question", func(t *testing.T) {
		h := advisorHarness(t)
		h.addAdvisor(nil)
		h.planApprovalAsk()
		batch := h.advisorBatch()
		for i := range batch.Asks {
			batch.Asks[i].Question = ""
		}
		data, _ := json.Marshal(batch)
		for _, name := range []string{`"pat"`, `"rev"`, `:"owner"`, `"test"`, "proposed_by", "approvers\":["} {
			if bytes.Contains(data, []byte(name)) {
				t.Fatalf("batch carries %s: %s", name, data)
			}
		}
	})
}

func TestAdvisorNoRecommendationInTime(t *testing.T) {
	for _, tc := range []struct {
		name, missing string
		prepare       func(h *harness)
	}{
		{"never sent", flow.AdvisorMissingNeverSent, func(h *harness) {}},
		// Dispatched to a run that has not finished: the command is still running.
		{"in flight", flow.AdvisorMissingInFlight, func(h *harness) { h.recordAdvisor(h.eng.DispatchAdvisor, h.advisorBatch()) }},
		{"in flight across a set", flow.AdvisorMissingInFlight, func(h *harness) {
			h.recordAdvisor(h.eng.DispatchAdvisor, h.advisorBatch())
			model := map[string]string{"model": "large"}
			h.ok(h.eng.SetAdvisor(ctx(), "owner", "", "default", "advice", flow.AdvisorPatch{SourcePatch: flow.SourcePatch{Params: &model}}))
			if again := h.advisorBatch(); len(again.Asks) != 1 || again.Asks[0].Delivery != 1 {
				h.t.Fatalf("the set did not offer the handed ask again: %+v", again.Asks)
			}
		}},
		{"in flight again after a finished run", flow.AdvisorMissingInFlight, func(h *harness) {
			batch := h.advisorBatch()
			h.recordAdvisor(h.eng.DispatchAdvisor, batch)
			h.recordAdvisor(h.eng.FinishAdvisor, batch)
			h.recordAdvisor(h.eng.DispatchAdvisor, batch)
		}},
		// The run failed outright: the ask waits to be offered again, which is not the same as a run still going.
		{"run failed", flow.AdvisorMissingRunFailed, func(h *harness) {
			batch := h.advisorBatch()
			h.recordAdvisor(h.eng.DispatchAdvisor, batch)
			h.recordAdvisor(h.eng.FailAdvisor, batch)
			if again := h.advisorBatch(); len(again.Asks) != 1 || !again.Asks[0].Retry {
				h.t.Fatalf("a failed run did not leave the ask offered as a retry: %+v", again.Asks)
			}
		}},
		{"in flight again after a failed run", flow.AdvisorMissingInFlight, func(h *harness) {
			batch := h.advisorBatch()
			h.recordAdvisor(h.eng.DispatchAdvisor, batch)
			h.recordAdvisor(h.eng.FailAdvisor, batch)
			h.recordAdvisor(h.eng.DispatchAdvisor, batch)
		}},
		{"finished after a failed run", flow.AdvisorMissingFinished, func(h *harness) {
			batch := h.advisorBatch()
			h.recordAdvisor(h.eng.DispatchAdvisor, batch)
			h.recordAdvisor(h.eng.FailAdvisor, batch)
			h.recordAdvisor(h.eng.FinishAdvisor, batch)
		}},
		{"run failed across a set", flow.AdvisorMissingRunFailed, func(h *harness) {
			batch := h.advisorBatch()
			h.recordAdvisor(h.eng.DispatchAdvisor, batch)
			h.recordAdvisor(h.eng.FailAdvisor, batch)
			model := map[string]string{"model": "large"}
			h.ok(h.eng.SetAdvisor(ctx(), "owner", "", "default", "advice", flow.AdvisorPatch{SourcePatch: flow.SourcePatch{Params: &model}}))
		}},
		// The run finished and named no recommendation for the ask; the cursor has not moved yet.
		{"finished without a recommendation", flow.AdvisorMissingFinished, func(h *harness) {
			batch := h.advisorBatch()
			h.recordAdvisor(h.eng.DispatchAdvisor, batch)
			h.recordAdvisor(h.eng.FinishAdvisor, batch)
			if again := h.advisorBatch(); len(again.Asks) != 1 {
				h.t.Fatalf("finishing a run moved the cursor: %+v", again.Asks)
			}
		}},
		{"finished and advanced", flow.AdvisorMissingFinished, func(h *harness) {
			batch := h.advisorBatch()
			h.recordAdvisor(h.eng.DispatchAdvisor, batch)
			h.advanceAdvisor(batch)
		}},
		{"finished across a set", flow.AdvisorMissingFinished, func(h *harness) {
			h.advanceAdvisor(h.advisorBatch())
			model := map[string]string{"model": "large"}
			h.ok(h.eng.SetAdvisor(ctx(), "owner", "", "default", "advice", flow.AdvisorPatch{SourcePatch: flow.SourcePatch{Params: &model}}))
		}},
		{"never sent across a set", flow.AdvisorMissingNeverSent, func(h *harness) {
			model := map[string]string{"model": "large"}
			h.ok(h.eng.SetAdvisor(ctx(), "owner", "", "default", "advice", flow.AdvisorPatch{SourcePatch: flow.SourcePatch{Params: &model}}))
		}},
		{"stale", flow.AdvisorMissingStale, func(h *harness) {
			h.ok(h.attachAdvice(h.advisorBatch().Asks[0], nil))
			h.ok(h.eng.SetOwner(ctx(), "pat", "", "I1", "sam"))
			h.ok(h.eng.SetOwner(ctx(), "sam", "", "I1", "pat"))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := advisorHarness(t)
			h.addAdvisor(nil)
			flag := h.questionAsk()
			ask := h.advisorBatch().Asks[0]
			tc.prepare(h)
			h.ok(h.eng.ResolveFlag(ctx(), "pat", "", flag, "sqlite"))
			var link struct {
				resolvedLink
				Missing string `json:"recommendation_missing"`
			}
			for _, event := range h.loggedEvents(flow.EvFlagResolved) {
				if json.Unmarshal(event.Data, &link) != nil || link.FlagID != flag {
					continue
				}
			}
			if link.RecommendationDecision != flow.RecommendationNoneInTime || link.Recommendation != "" || link.RecommendationDisplay != flow.RecommendationRecord || link.Missing != tc.missing {
				t.Fatalf("resolution: %+v", link)
			}
			before := h.eng.LastSeq()
			late := ask
			late.Delivery = 99
			_, err := h.attachAdvice(late, nil)
			wantCode(t, err, flow.CodeConflict)
			if !strings.Contains(err.Error(), "decided") || h.eng.LastSeq() != before {
				t.Fatal("advice after the decision", err)
			}
		})
	}
	t.Run("advice in time is compared as before", func(t *testing.T) {
		h := advisorHarness(t)
		h.addAdvisor(nil)
		flag := h.questionAsk()
		h.ok(h.attachAdvice(h.advisorBatch().Asks[0], nil))
		h.ok(h.eng.ResolveFlag(ctx(), "pat", "", flag, "sqlite"))
		if link := h.resolution(flag); link.Recommendation != flag+".r1" || link.RecommendationDecision != flow.RecommendationNotCompared {
			t.Fatal(link)
		}
	})
}

func TestAdvisorAdvanceRefusals(t *testing.T) {
	h := advisorHarness(t)
	h.addAdvisor(nil)
	h.questionAsk()
	ask := h.advisorBatch().Asks[0]
	delivered := []flow.AdvisorDelivered{{FlagID: ask.FlagID, Token: ask.Token}}
	for name, call := range map[string]func() (flow.Result, error){
		"stranger": func() (flow.Result, error) {
			return h.eng.AdvanceAdvisor(ctx(), "stranger", "default", "advice", 0, delivered)
		},
		"unknown ask": func() (flow.Result, error) {
			return h.eng.AdvanceAdvisor(ctx(), "operator", "default", "advice", 0, []flow.AdvisorDelivered{{FlagID: "F99", Token: "v1.x"}})
		},
		"duplicate": func() (flow.Result, error) {
			return h.eng.AdvanceAdvisor(ctx(), "operator", "default", "advice", 0, append(delivered, delivered...))
		},
		"empty": func() (flow.Result, error) {
			return h.eng.AdvanceAdvisor(ctx(), "operator", "default", "advice", 0, nil)
		},
		"stranger dispatch": func() (flow.Result, error) {
			return h.eng.DispatchAdvisor(ctx(), "stranger", "default", "advice", delivered)
		},
		"stranger finish": func() (flow.Result, error) {
			return h.eng.FinishAdvisor(ctx(), "stranger", "default", "advice", delivered)
		},
		"unknown ask finish": func() (flow.Result, error) {
			return h.eng.FinishAdvisor(ctx(), "operator", "default", "advice", []flow.AdvisorDelivered{{FlagID: "F99", Token: "v1.x"}})
		},
		"stale definition": func() (flow.Result, error) {
			return h.eng.AdvanceAdvisor(flow.WithLoopRevision(ctx(), "default", "advice", 1), "operator", "default", "advice", 0, delivered)
		},
	} {
		before := h.eng.LastSeq()
		if _, err := call(); err == nil || h.eng.LastSeq() != before {
			t.Errorf("%s: %v", name, err)
		}
	}
	// An advance from a loop running a replaced definition, or for a batch read before the advisor was
	// reconfigured, records nothing and names the reason, so the host leaves those asks offered.
	revision := h.storedAdvisor().CursorRevision
	model := map[string]string{"model": "large"}
	h.ok(h.eng.SetAdvisor(ctx(), "owner", "", "default", "advice", flow.AdvisorPatch{SourcePatch: flow.SourcePatch{Params: &model}}))
	for name, call := range map[string]func() (flow.Result, error){
		"batch before the reconfigure": func() (flow.Result, error) {
			return h.eng.AdvanceAdvisor(ctx(), "operator", "default", "advice", revision, delivered)
		},
		"loop of the replaced definition": func() (flow.Result, error) {
			return h.eng.AdvanceAdvisor(flow.WithLoopRevision(ctx(), "default", "advice", revision), "operator", "default", "advice", 0, delivered)
		},
	} {
		before := h.eng.LastSeq()
		_, err := call()
		if flow.ReasonOf(err) != flow.ReasonAdvisorReconfigured || h.eng.LastSeq() != before {
			t.Errorf("%s: %v", name, err)
		}
	}
	if asks := h.advisorBatch().Asks; len(asks) != 1 || asks[0].FlagID != ask.FlagID {
		t.Fatalf("the reconfigured advisor is not offered the ask: %v", batchFlags(h.advisorBatch()))
	}
	h.ok(h.eng.AdvanceAdvisor(ctx(), "operator", "default", "advice", h.storedAdvisor().CursorRevision, delivered))
	if asks := h.advisorBatch().Asks; len(asks) != 0 {
		t.Fatalf("an advance at the current revision left the ask offered: %v", batchFlags(h.advisorBatch()))
	}
}

// The golden fixture pins the batch the host writes to an advisor's stdin and a reply it accepts, so an advisor
// can be built and tested against the format without a server. Regenerate the batch with
// METRONOME_UPDATE_GOLDEN=1 go test ./internal/flow -run TestAdvisorGoldenSchema.
// goldenAdvisorHarness builds one workstream in which every context part, related item and ref an advisor batch can
// carry is present on at least one open ask, so the golden batch pins the shape of a present part and not only of a
// missing one.
func goldenAdvisorHarness(t *testing.T) *harness {
	t.Helper()
	h := advisorHarness(t)
	h.ok(h.eng.SetReleaseSettings(ctx(), "operator", "", flow.DefaultWorkstream, flow.PartialReleaseSettings{Deploy: new(true)}))
	h.addAdvisor(nil)
	items := []flow.BacklogItem{
		{Ref: "ACME-1", Title: "item 1", Owner: "pat", PredictedTier: intp(2)},
		{Ref: "ACME-2", Title: "item 2", Owner: "pat", PredictedTier: intp(2), Intent: "Let people export their records.",
			Details: "Exports run nightly and must finish before the morning report.", Criteria: []string{"records are exported"},
			Labels: []string{"export"}, After: []string{"ACME-1"}},
	}
	for i := 3; i <= 5; i++ {
		items = append(items, flow.BacklogItem{Ref: "ACME-" + strconv.Itoa(i), Title: "item " + strconv.Itoa(i), Owner: "pat", PredictedTier: intp(2)})
	}
	// I3 and I4 also depend on I1. I2's guide slice depends on I3, so I3 is a dependency of I2 and not its sibling;
	// I4 shares I1 with I2 and depends on nothing else of it, so it is I2's sibling.
	items[2].After = []string{"ACME-1"}
	items[3].After = []string{"ACME-1"}
	h.intake(items...)
	return h
}

func (h *harness) goldenAsks() {
	h.t.Helper()
	item := func(id string) flow.Subject { return flow.Subject{Kind: flow.SubjectItem, ID: id} }
	// I1 is merged and deploying, so it carries a pull request and a deploy ref.
	h.ok(h.eng.StartPlan(ctx(), "pat", "", "", "I1"))
	h.ok(h.eng.ProposePlan(ctx(), "planner", "", "I1", []flow.SliceSpec{{Title: "Export", Repo: "acme/app", Approvers: []string{"rev"}}}, "approver"))
	h.ok(h.eng.ApprovePlan(ctx(), "pat", "", "I1", intp(2)))
	h.ok(h.eng.PRMerged(ctx(), "github", "", h.claimAndApprove(), "abc1234"))
	h.ok(h.eng.RaiseFlag(ctx(), "pat", "", item("I1"), flow.AskAnswer, "Which rollout order?", "pat"))
	// I2 was sent back once before its two-slice plan was approved, depends on I1 and waits on purpose.
	h.ok(h.eng.StartPlan(ctx(), "pat", "", "", "I2"))
	specs := []flow.SliceSpec{
		{Title: "Export", Repo: "acme/app", Criteria: []string{"records are exported"}, Notes: "keep the nightly window", Approvers: []string{"rev"}},
		{Title: "Guide", Repo: "acme/docs", Criteria: []string{"usage is documented"}, AfterItems: []string{"ACME-3"}},
	}
	h.ok(h.eng.ProposePlan(ctx(), "planner", "", "I2", specs[:1], "approver"))
	h.ok(h.eng.SendBackPlan(ctx(), "pat", "", "I2", "Split the guide into its own slice."))
	h.ok(h.eng.ProposePlan(ctx(), "planner", "", "I2", specs, "approver"))
	h.ok(h.eng.ApprovePlan(ctx(), "pat", "", "I2", intp(2)))
	h.ok(h.eng.SetIntentionalWait(ctx(), "pat", "", item("I2"), "Waiting for the export schema review", h.clock.Now().Add(24*time.Hour)))
	h.ok(h.eng.SetIntentionalWait(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectSlice, ID: "I2.2"}, "Waiting for the style guide", h.clock.Now().Add(48*time.Hour)))
	h.ok(h.eng.RaiseFlag(ctx(), "pat", "", item("I2"), flow.AskAnswer, "Which database?", "pat"))
	h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectSlice, ID: "I2.2"}, flow.AskAnswer, "Which format should the guide show?", "pat"))
	// Asks raised from here on carry the workstream's shared rules: one on every subject, and one limited to the
	// subjects its owner approves. The asks above were raised before the rules were added and carry none.
	h.ok(h.eng.AddRule(ruleAuth("owner"), "owner", "", "default", flow.RuleSpec{Trigger: flow.EvFlagRaised}))
	h.ok(h.eng.ShareRule(ruleAuth("owner"), "owner", "", "default", "N1"))
	h.ok(h.eng.AddRule(ruleAuth("pat"), "pat", "", "default", flow.RuleSpec{Trigger: flow.EvItemDone, ApproverOnly: true}))
	h.ok(h.eng.ShareRule(ruleAuth("pat"), "pat", "", "default", "N2"))
	// I3's criteria are longer than a part may be, so the criteria part is cut.
	h.approvedItem("I3", 1)
	var criteria []string
	for i := range 40 {
		criteria = append(criteria, strings.Repeat("the export keeps every row ", 10)+strconv.Itoa(i))
	}
	revision := h.item("I3").CriteriaRevision
	h.ok(h.eng.ReviseCriteria(ctx(), "pat", "", flow.ReviseCriteriaRequest{Target: item("I3"), Criteria: criteria, Reason: "clarify", Revision: &revision}))
	h.ok(h.eng.RaiseFlag(ctx(), "pat", "", item("I3"), flow.AskAnswer, "Which compression?", "pat"))
	// I4 has a plan approval ask.
	h.ok(h.eng.StartPlan(ctx(), "pat", "", "", "I4"))
	h.ok(h.eng.ProposePlanWithDecisions(ctx(), "planner", "", "I4", []flow.SliceSpec{{Title: "slice 1", Repo: "acme/app", Approvers: []string{"rev"}, AfterItems: []string{"ACME-1"}}},
		exampleDecisions(), ""))
	// I5 has an amend approval ask: its plan was approved and a planner proposed an amendment.
	h.ok(h.eng.StartPlan(ctx(), "planner", "", "", "I5"))
	h.ok(h.eng.ProposePlanWithDecisions(ctx(), "planner", "", "I5", amendSpecs, exampleDecisions(), ""))
	approved := h.item("I5").ProposalRevision
	h.ok(h.eng.ApprovePlanDecisions(ctx(), "pat", "", "I5", nil, &approved, amendAnswer(2, "JSON")))
	result := h.ok(h.eng.ClaimPlan(flow.WithAuth(ctx(), "https://example.com", "planner"), "planner", "", "laptop", "", "I5"))
	claim, ok := flow.PlanClaimFrom(result)
	if !ok || claim.ItemID != "I5" {
		h.t.Fatal(claim, result)
	}
	h.ok(h.eng.ProposePlanForRun(amendToken(h, result), "planner", "", claim.RunID, "I5", amendPatch()))
	// I6 depends on ACME-404, which is not in Metronome. Intake keeps such a ref only while the target is still in
	// the source, so the item is written as an event, the way a replayed log carries it.
	events := []flow.Event{{ID: "golden-I6", Type: flow.EvItemAdded, At: h.clock.Now(), Actor: "pat",
		Data: json.RawMessage(`{"item_id":"I6","ref":"ACME-6","title":"item 6","owner":"pat","predicted_tier":2,"rank":6,"after":["ACME-404"]}`)}}
	// More items depend on I5 than an ask's related list carries, so I5's amend ask lists the first of them and is
	// marked related_truncated. They are written the same way, as the Ready limit holds intake to fewer.
	for i := 7; i < 7+flow.MaxAdvisorRelated+1; i++ {
		n := strconv.Itoa(i)
		events = append(events, flow.Event{ID: "golden-I" + n, Type: flow.EvItemAdded, At: h.clock.Now(), Actor: "pat",
			Data: json.RawMessage(`{"item_id":"I` + n + `","ref":"ACME-` + n + `","title":"item ` + n + `","owner":"pat","predicted_tier":2,"rank":` + n + `,"after":["ACME-5"]}`)})
	}
	if _, err := h.store.Append(ctx(), events); err != nil {
		h.t.Fatal(err)
	}
	h.eng = h.reload()
	h.ok(h.eng.RaiseFlag(ctx(), "pat", "", item("I6"), flow.AskAnswer, "Which vendor?", "pat"))
	// An earlier ask on I1 was answered, so I1's open ask carries it.
	h.ok(h.eng.RaiseFlag(ctx(), "pat", "", item("I1"), flow.AskAnswer, "Which region first?", "pat"))
	h.ok(h.eng.ResolveFlag(ctx(), "pat", "", "F13", "eu-west"))
	// I6 has more answered asks than the part carries, so its open ask carries the newest of them, marked truncated.
	for i := range flow.MaxAdvisorAnsweredAsks + 1 {
		h.ok(h.eng.RaiseFlag(ctx(), "pat", "", item("I6"), flow.AskAnswer, "Which vendor region "+strconv.Itoa(i+1)+"?", "pat"))
		h.ok(h.eng.ResolveFlag(ctx(), "pat", "", "F"+strconv.Itoa(14+i), "region "+strconv.Itoa(i+1)))
	}
}

func relatedAs(ask flow.AdvisorAsk, relation string) []flow.AdvisorRelated {
	var out []flow.AdvisorRelated
	for _, related := range ask.Related {
		if related.Relation == relation {
			out = append(out, related)
		}
	}
	return out
}

func TestAdvisorGoldenSchema(t *testing.T) {
	h := goldenAdvisorHarness(t)
	h.goldenAsks()
	batch := h.advisorBatch()
	got, err := json.MarshalIndent(batch, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	got = append(got, '\n')
	path := filepath.Join("testdata", "advisor", "batch.json")
	if os.Getenv("METRONOME_UPDATE_GOLDEN") == "1" {
		if err := os.WriteFile(path, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("advisor batch schema changed; bump schema_version if it is incompatible and regenerate %s:\n%s", path, got)
	}
	// The plan ask and the amend ask differ in the id of the part that carries what they decide, not only its label.
	byFlag := map[string]flow.AdvisorAsk{}
	for _, ask := range batch.Asks {
		byFlag[ask.FlagID] = ask
	}
	planPart, amendPart := advisorPart(t, byFlag["F9"], flow.AdvisorPartProposal), advisorPart(t, byFlag["F11"], flow.AdvisorPartAmendment)
	if planPart.ID == amendPart.ID || planPart.Missing || amendPart.Missing {
		t.Fatalf("plan part %+v and amendment part %+v", planPart, amendPart)
	}
	if byFlag["F9"].ProposalKind != flow.AdvisorProposalPlan || byFlag["F11"].ProposalKind != flow.AdvisorProposalAmendment {
		t.Fatalf("proposal kinds: plan ask %q, amend ask %q", byFlag["F9"].ProposalKind, byFlag["F11"].ProposalKind)
	}
	// A slice ask carries its item's dependencies and its slice's own after_items; an unresolved one keeps its ref
	// and reason.
	if related := relatedAs(byFlag["F6"], flow.AdvisorRelationDependsOn); len(related) != 2 || related[0].ItemID != "I1" || related[1].ItemID != "I3" || related[1].Ref != "ACME-3" {
		t.Fatalf("slice ask related: %+v", related)
	}
	if related := relatedAs(byFlag["F5"], flow.AdvisorRelationDependsOn); len(related) != 1 || related[0].ItemID != "I1" {
		t.Fatalf("item ask related: %+v", related)
	}
	if related := byFlag["F12"].Related; len(related) != 1 || related[0].ItemID != "" || related[0].Ref != "ACME-404" || related[0].Reason != "not in Metronome" {
		t.Fatalf("unresolved related: %+v", related)
	}
	// I2, I3 and I4 depend on I1; I4 shares I1 with I2, and the guide slice's sibling is the export slice. I3, which
	// I2's guide slice already depends on, is listed as a dependency of the item ask and the slice ask and never also
	// as a sibling of either.
	if related := relatedAs(byFlag["F2"], flow.AdvisorRelationDependedOnBy); len(related) != 3 || related[0].ItemID != "I2" || related[1].ItemID != "I3" || related[2].ItemID != "I4" {
		t.Fatalf("depended on by: %+v", related)
	}
	if related := relatedAs(byFlag["F5"], flow.AdvisorRelationSibling); len(related) != 1 || related[0].ItemID != "I4" || related[0].SliceID != "" {
		t.Fatalf("item siblings: %+v", related)
	}
	for _, flag := range []string{"F5", "F6"} {
		for _, related := range relatedAs(byFlag[flag], flow.AdvisorRelationSibling) {
			if related.ItemID == "I3" && related.SliceID == "" {
				t.Fatalf("ask %s lists I3, which its item already depends on, as a sibling: %+v", flag, byFlag[flag].Related)
			}
		}
	}
	if related := relatedAs(byFlag["F6"], flow.AdvisorRelationSibling); len(related) != 2 || related[0].SliceID != "I2.1" || related[0].SliceStatus != flow.SliceQueued ||
		related[1].ItemID != "I4" || related[1].SliceID != "" {
		t.Fatalf("slice siblings: %+v", related)
	}
	// The amend ask also carries the plan as approved; the plan ask, which has no approved plan yet, does not.
	if plan := advisorPart(t, byFlag["F11"], flow.AdvisorPartPlan); plan.Missing || !strings.Contains(string(plan.Data), `"I5.1"`) || !strings.Contains(string(plan.Data), `"answer":"JSON"`) {
		t.Fatalf("amend ask plan part: %+v", plan)
	}
	for flag, absent := range map[string]string{"F9": flow.AdvisorPartAmendment, "F11": flow.AdvisorPartProposal, "F2": flow.AdvisorPartPlan} {
		for _, part := range byFlag[flag].Context {
			if part.ID == absent || (flag == "F9" && part.ID == flow.AdvisorPartPlan) {
				t.Fatalf("ask %s carries a %s part: %+v", flag, absent, part)
			}
		}
	}
	reply, err := os.ReadFile(filepath.Join("testdata", "advisor", "reply.json"))
	if err != nil {
		t.Fatal(err)
	}
	var parsed struct {
		Recommendations []flow.AdvisorReply `json:"recommendations"`
	}
	dec := json.NewDecoder(bytes.NewReader(reply))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&parsed); err != nil || len(parsed.Recommendations) != 3 {
		t.Fatal(parsed, err)
	}
	for i, rec := range parsed.Recommendations {
		if err := rec.Check(); err != nil {
			t.Fatal(i, err)
		}
		ask := byFlag[rec.FlagID]
		if ask.Token == "" || rec.Token != ask.Token {
			t.Fatalf("golden reply %d does not echo the golden batch: %+v", i, rec)
		}
		h.ok(h.attachAdvice(ask, func(r *flow.AdvisorReply) { *r = rec }))
	}
}

func TestAdvisorNoRecommendationInTimeOnTimeout(t *testing.T) {
	for _, advisor := range []bool{true, false} {
		h := advisorHarness(t)
		h.recommendMode(flow.RecommendationRecord)
		if advisor {
			h.addAdvisor(nil)
		}
		flag := h.questionAsk()
		h.tickPastAskTimeout()
		timedOut := h.loggedEvents(flow.EvFlagTimedOut)
		if len(timedOut) != 1 {
			t.Fatalf("advisor %t: timed out %d", advisor, len(timedOut))
		}
		var link struct {
			FlagID   string `json:"flag_id"`
			Decision string `json:"recommendation_decision"`
			Missing  string `json:"recommendation_missing"`
		}
		if err := json.Unmarshal(timedOut[0].Data, &link); err != nil || link.FlagID != flag {
			t.Fatal(string(timedOut[0].Data), err)
		}
		if advisor && (link.Decision != flow.RecommendationNoneInTime || link.Missing != flow.AdvisorMissingNeverSent) {
			t.Fatalf("timeout with an advisor: %s", timedOut[0].Data)
		}
		if !advisor && string(timedOut[0].Data) != `{"flag_id":"`+flag+`"}` {
			t.Fatalf("timeout without an advisor changed: %s", timedOut[0].Data)
		}
	}
}

func TestAdvisorBatchHandsNothingToAnActorThatCannotAttach(t *testing.T) {
	h := advisorHarness(t)
	h.addAdvisor(nil)
	h.questionAsk()
	for _, actor := range []string{"stranger", ""} {
		batch, err := h.eng.AdvisorBatch(ctx(), actor, "default", "advice", 10)
		wantCode(t, err, flow.CodeForbidden)
		if len(batch.Asks) != 0 || !strings.Contains(err.Error(), "owner or active collaborator") {
			t.Fatalf("%q was handed %+v: %v", actor, batch.Asks, err)
		}
	}
	for _, actor := range []string{"operator", "owner"} {
		if batch, err := h.eng.AdvisorBatch(ctx(), actor, "default", "advice", 10); err != nil || len(batch.Asks) != 1 {
			t.Fatalf("%s: %+v %v", actor, batch.Asks, err)
		}
	}
}

func TestAdvisorReofferAfterAChangeAttachesNewAdvice(t *testing.T) {
	t.Run("a changed definition", func(t *testing.T) {
		h := advisorHarness(t)
		h.addAdvisor(nil)
		flag := h.questionAsk()
		first := h.advisorBatch()
		h.ok(h.attachAdvice(first.Asks[0], nil))
		h.advanceAdvisor(first)
		model := map[string]string{"model": "large"}
		h.ok(h.eng.SetAdvisor(ctx(), "owner", "", "default", "advice", flow.AdvisorPatch{SourcePatch: flow.SourcePatch{Params: &model}}))
		again := h.advisorBatch()
		if !slices.Equal(batchFlags(again), []string{flag}) || again.Asks[0].Delivery != first.Asks[0].Delivery || again.Asks[0].Token != first.Asks[0].Token {
			t.Fatalf("re-offer after a change: %+v", again.Asks)
		}
		h.ok(h.attachAdvice(again.Asks[0], func(r *flow.AdvisorReply) { r.Answer = "sqlite" }))
		if rec := h.currentRecommendation(flag); rec == nil || rec.ID != flag+".r2" || rec.Answer != "sqlite" {
			t.Fatalf("the re-offered advice was not attached: %+v", rec)
		}
	})
	t.Run("a token the ask returns to", func(t *testing.T) {
		h := advisorHarness(t)
		h.addAdvisor(nil)
		flag := h.questionAsk()
		first := h.advisorBatch()
		h.ok(h.attachAdvice(first.Asks[0], nil))
		h.advanceAdvisor(first)
		item := flow.Subject{Kind: flow.SubjectItem, ID: "I1"}
		h.ok(h.eng.SetIntentionalWait(ctx(), "pat", "", item, "waiting on the vendor", h.clock.Now().Add(24*time.Hour)))
		waiting := h.advisorBatch()
		if !slices.Equal(batchFlags(waiting), []string{flag}) || waiting.Asks[0].Token == first.Asks[0].Token {
			t.Fatalf("wait batch: %+v", waiting.Asks)
		}
		h.ok(h.attachAdvice(waiting.Asks[0], func(r *flow.AdvisorReply) { r.Answer = "mysql" }))
		h.advanceAdvisor(waiting)
		h.ok(h.eng.ClearIntentionalWait(ctx(), "pat", "", item))
		back := h.advisorBatch()
		if !slices.Equal(batchFlags(back), []string{flag}) || back.Asks[0].Token != first.Asks[0].Token || back.Asks[0].Delivery != 2 || back.Asks[0].Recheck {
			t.Fatalf("returned token batch: %+v", back.Asks)
		}
		h.ok(h.attachAdvice(back.Asks[0], func(r *flow.AdvisorReply) { r.Answer = "sqlite" }))
		if rec := h.currentRecommendation(flag); rec == nil || rec.ID != flag+".r3" || rec.Answer != "sqlite" {
			t.Fatalf("advice for a returned token was not attached: %+v", rec)
		}
	})
}

func TestAdvisorClosureWithoutADecisionRecordsNoMissingAdvice(t *testing.T) {
	for name, close := range map[string]func(h *harness){
		"dropped plan": func(h *harness) { h.ok(h.eng.DropPlan(ctx(), "pat", "", "I1")) },
		"superseded plan": func(h *harness) {
			h.ok(h.eng.ProposePlan(ctx(), "test", "", "I1", []flow.SliceSpec{{Title: "slice 1", Repo: "acme/app", Approvers: []string{"rev"}}, {Title: "slice 2", Repo: "acme/app"}}, ""))
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := advisorHarness(t)
			flag := h.planApprovalAsk()
			h.addAdvisor(nil)
			if len(h.advisorBatch().Asks) != 1 {
				t.Fatal("the plan approval ask is not one the advisor is offered")
			}
			close(h)
			if link := h.resolution(flag); link.RecommendationDecision != "" || link.RecommendationDisplay != "" || link.Recommendation != "" {
				t.Fatalf("a closure nobody decided recorded %+v", link)
			}
		})
	}
}

func advisorPart(t *testing.T, ask flow.AdvisorAsk, id string) flow.AdvisorPart {
	t.Helper()
	for _, part := range ask.Context {
		if part.ID == id {
			return part
		}
	}
	t.Fatalf("ask %s has no %s part: %+v", ask.FlagID, id, ask.Context)
	return flow.AdvisorPart{}
}

// An amend approval ask decides the amendment, so its proposal part carries the amendment rather than the approved
// plan's empty proposal.
func TestAdvisorAmendApprovalAskCarriesTheAmendment(t *testing.T) {
	h := amendHarness(t, false, true)
	registry, err := (instance.Config{Commands: []instance.RegisteredCommand{
		{Name: "advice", Kind: "advise", Command: []string{"true"}, Actor: "operator"},
	}}).LoopPolicy(nil)
	if err != nil {
		t.Fatal(err)
	}
	h.cfg.Loops = registry
	h.eng = h.reload()
	claim, result := claimAmend(h, "planner", "", "I1")
	h.ok(h.eng.ProposePlanForRun(amendToken(h, result), "planner", "", claim.RunID, "I1", amendPatch()))
	it := h.item("I1")
	if it.Amend == nil || it.Amend.Flag == "" || len(it.Proposal) != 0 {
		t.Fatalf("amend: %+v, proposal %+v", it.Amend, it.Proposal)
	}
	h.recommendMode(flow.RecommendationRecord)
	h.ok(h.eng.AddAdvisor(ctx(), "operator", "", "default", adviceSpec(nil)))
	var ask *flow.AdvisorAsk
	for _, candidate := range h.advisorBatch().Asks {
		if candidate.FlagID == it.Amend.Flag {
			ask = &candidate
		}
	}
	if ask == nil {
		t.Fatalf("the amend approval ask %s was not offered", it.Amend.Flag)
	}
	part := advisorPart(t, *ask, flow.AdvisorPartAmendment)
	for _, other := range ask.Context {
		if other.ID == flow.AdvisorPartProposal {
			t.Fatalf("an amend ask carries a %s part: %+v", other.ID, other)
		}
	}
	if part.Missing || part.Label != "Proposed amendment" || ask.ProposalSeq == 0 {
		t.Fatalf("amend proposal part: %+v (proposal_seq %d)", part, ask.ProposalSeq)
	}
	var amendment struct {
		Affected []int `json:"affected"`
		Changes  []struct {
			Decision int    `json:"decision"`
			Answer   string `json:"answer"`
		} `json:"changes"`
		Patch []struct {
			Title string `json:"title"`
			Repo  string `json:"repo"`
		} `json:"patch"`
	}
	if err := json.Unmarshal(part.Data, &amendment); err != nil {
		t.Fatal(err)
	}
	if len(amendment.Patch) != 2 || amendment.Patch[0].Title != "Export JSON" || amendment.Patch[1].Title != "Validate JSON" ||
		len(amendment.Changes) != len(it.Amend.Changes) || !slices.Equal(amendment.Affected, it.Amend.Affected) {
		t.Fatalf("amendment content: %s; want patch %+v, changes %+v, affected %v", part.Data, it.Amend.Patch, it.Amend.Changes, it.Amend.Affected)
	}
}

// A part over the size cap carries the start of its content, marked truncated, and an edit past the cut still
// changes the ask's token.
func TestAdvisorOversizedPartIsCutNotEmptied(t *testing.T) {
	h := advisorHarness(t)
	h.addAdvisor(nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskAnswer, "Which database?", "pat"))
	criteria := func(last string) []string {
		var out []string
		for i := range 40 {
			out = append(out, strings.Repeat("the export keeps every row ", 10)+strconv.Itoa(i))
		}
		return append(out, last)
	}
	revise := func(last string) {
		t.Helper()
		revision := h.item("I1").CriteriaRevision
		h.ok(h.eng.ReviseCriteria(ctx(), "pat", "", flow.ReviseCriteriaRequest{Target: flow.Subject{Kind: flow.SubjectItem, ID: "I1"},
			Criteria: criteria(last), Reason: "clarify", Revision: &revision}))
	}
	revise("the last criterion")
	first := h.advisorBatch().Asks[0]
	part := advisorPart(t, first, "criteria")
	if !part.Truncated || part.Missing || len(part.Data) != 0 || part.Text == "" || len(part.Text) > flow.MaxAdvisorPartBytes ||
		!strings.HasPrefix(part.Text, `["the export keeps every row`) {
		t.Fatalf("oversized part: truncated %v missing %v data %d text %d bytes %.60q", part.Truncated, part.Missing, len(part.Data), len(part.Text), part.Text)
	}
	if strings.Contains(part.Text, "the last criterion") {
		t.Fatal("the fixture did not put the last criterion past the cut")
	}
	revise("an edited last criterion")
	edited := h.advisorBatch().Asks[0]
	if advisorPart(t, edited, "criteria").Text != part.Text {
		t.Fatal("an edit past the cut changed the carried prefix")
	}
	if edited.Token == first.Token {
		t.Fatal("an edit past the cut of a truncated part left the token unchanged")
	}
	// The token the batch handed over is the one attach checks.
	h.ok(h.attachAdvice(edited, nil))
}

// The token covers everything that makes attached advice stale, so an ask whose advice went stale is offered again
// rather than closing with no recommendation in time.
func TestAdvisorTokenCoversTheRecommendationBasis(t *testing.T) {
	reoffered := func(h *harness, flag string, first flow.AdvisorAsk) {
		h.t.Helper()
		if h.currentRecommendation(flag) != nil {
			h.t.Fatal("the change left the attached advice current")
		}
		again := h.advisorBatch()
		if !slices.Equal(batchFlags(again), []string{flag}) || again.Asks[0].Token == first.Token || again.Asks[0].Recheck {
			h.t.Fatalf("stale advice was not offered again: %+v", again.Asks)
		}
		h.ok(h.attachAdvice(again.Asks[0], func(r *flow.AdvisorReply) { r.Answer = "sqlite" }))
		if rec := h.currentRecommendation(flag); rec == nil || rec.Answer != "sqlite" {
			h.t.Fatalf("the re-offered advice was not attached: %+v", rec)
		}
		h.advanceAdvisor(again)
		if unchanged := h.advisorBatch(); len(unchanged.Asks) != 0 {
			h.t.Fatalf("an unchanged ask was sent again: %+v", unchanged.Asks)
		}
	}
	t.Run("a slice ask and its item's criteria", func(t *testing.T) {
		h := advisorHarness(t)
		h.addAdvisor(nil)
		h.backlog(1)
		h.approvedItem("I1", 1)
		h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectSlice, ID: "I1.1"}, flow.AskAnswer, "Which target?", "pat"))
		flag := h.openAsk(flow.AskAnswer)
		first := h.advisorBatch()
		if !slices.Equal(batchFlags(first), []string{flag}) || first.Asks[0].SliceID != "I1.1" {
			t.Fatalf("slice ask batch: %+v", first.Asks)
		}
		h.ok(h.attachAdvice(first.Asks[0], nil))
		h.advanceAdvisor(first)
		slice := h.slice("I1.1").CriteriaRevision
		revision := h.item("I1").CriteriaRevision
		h.ok(h.eng.ReviseCriteria(ctx(), "pat", "", flow.ReviseCriteriaRequest{Target: flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, Criteria: []string{"data is stored"}, Reason: "clarify", Revision: &revision}))
		if h.slice("I1.1").CriteriaRevision != slice {
			t.Fatal("the item revision also revised the slice's criteria")
		}
		reoffered(h, flag, first.Asks[0])
	})
	t.Run("a plan change", func(t *testing.T) {
		h := advisorHarnessWith(t, func(cfg *flow.Config) { cfg.Limits.Plan = 1 })
		h.backlog(2)
		h.ok(h.eng.StartPlan(ctx(), "planner", "", "", "I1"))
		h.ok(h.eng.ProposePlanWithDecisions(ctx(), "planner", "", "I1", amendSpecs, exampleDecisions(), ""))
		approved := h.item("I1").ProposalRevision
		h.ok(h.eng.ApprovePlanDecisions(ctx(), "pat", "", "I1", nil, &approved, nil))
		h.addAdvisor(nil)
		h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskAnswer, "Which database?", "pat"))
		flag := h.openAsk(flow.AskAnswer)
		first := h.advisorBatch()
		if !slices.Equal(batchFlags(first), []string{flag}) {
			t.Fatalf("item ask batch: %+v", first.Asks)
		}
		h.ok(h.attachAdvice(first.Asks[0], nil))
		h.advanceAdvisor(first)
		criteria := h.item("I1").CriteriaRevision
		decideAmend(h, "change", 2, "JSON")
		if h.item("I1").CriteriaRevision != criteria {
			t.Fatal("the decided change also revised the item's criteria")
		}
		reoffered(h, flag, first.Asks[0])
	})
}

// The plan-or-amendment kind is a field of the ask itself, so a plan ask and an amend ask still differ in it when
// the part that carries what they decide is cut to the part limit.
func TestAdvisorProposalKindSurvivesATruncatedProposal(t *testing.T) {
	h := goldenAdvisorHarness(t)
	var criteria []string
	for i := range 40 {
		criteria = append(criteria, strings.Repeat("the export keeps every row ", 10)+strconv.Itoa(i))
	}
	h.ok(h.eng.StartPlan(ctx(), "pat", "", "", "I4"))
	h.ok(h.eng.ProposePlan(ctx(), "planner", "", "I4", []flow.SliceSpec{{Title: "slice 1", Repo: "acme/app", Criteria: criteria, Approvers: []string{"rev"}}}, ""))
	h.ok(h.eng.StartPlan(ctx(), "planner", "", "", "I5"))
	h.ok(h.eng.ProposePlanWithDecisions(ctx(), "planner", "", "I5", amendSpecs, exampleDecisions(), ""))
	approved := h.item("I5").ProposalRevision
	h.ok(h.eng.ApprovePlanDecisions(ctx(), "pat", "", "I5", nil, &approved, amendAnswer(2, "JSON")))
	result := h.ok(h.eng.ClaimPlan(flow.WithAuth(ctx(), "https://example.com", "planner"), "planner", "", "laptop", "", "I5"))
	claim, ok := flow.PlanClaimFrom(result)
	if !ok || claim.ItemID != "I5" {
		t.Fatal(claim, result)
	}
	patch := amendPatch()
	patch[0].Criteria = criteria
	h.ok(h.eng.ProposePlanForRun(amendToken(h, result), "planner", "", claim.RunID, "I5", patch))
	var plan, amend *flow.AdvisorAsk
	for _, ask := range h.advisorBatch().Asks {
		switch ask.ItemID {
		case "I4":
			plan = &ask
		case "I5":
			amend = &ask
		}
	}
	if plan == nil || amend == nil {
		t.Fatal("the plan and amend approval asks were not both offered")
	}
	planPart, amendPart := advisorPart(t, *plan, flow.AdvisorPartProposal), advisorPart(t, *amend, flow.AdvisorPartAmendment)
	if !planPart.Truncated || !amendPart.Truncated {
		t.Fatalf("the fixture did not cut both parts: plan %v, amendment %v", planPart.Truncated, amendPart.Truncated)
	}
	if plan.ProposalKind != flow.AdvisorProposalPlan || amend.ProposalKind != flow.AdvisorProposalAmendment {
		t.Fatalf("proposal kinds with cut parts: plan ask %q, amend ask %q", plan.ProposalKind, amend.ProposalKind)
	}
	// A free-text ask decides no proposal, so it has no kind.
	h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskAnswer, "Which database?", "pat"))
	for _, ask := range h.advisorBatch().Asks {
		if ask.Kind == flow.AskAnswer && ask.ProposalKind != "" {
			t.Fatalf("an answer ask carries proposal_kind %q", ask.ProposalKind)
		}
	}
}

// A recorded wait stops being active at exactly its revisit time. Its expiry changes the ask's token, so the ask is
// offered again and a reply prepared while the wait was active is refused as stale.
func TestAdvisorWaitExpiryAtTheRevisitTimeReoffersTheAsk(t *testing.T) {
	h := advisorHarness(t)
	h.addAdvisor(nil)
	flag := h.questionAsk()
	subject := flow.Subject{Kind: flow.SubjectItem, ID: "I1"}
	// Well inside the ask's own answer timeout, so the ask is still open at the revisit time.
	revisit := h.clock.Now().Add(time.Hour)
	h.ok(h.eng.SetIntentionalWait(ctx(), "pat", "", subject, "waiting on the vendor", revisit))
	held := h.advisorBatch()
	if !slices.Equal(batchFlags(held), []string{flag}) || advisorPart(t, held.Asks[0], flow.AdvisorPartWait).Missing {
		t.Fatalf("held batch: %+v", held.Asks)
	}
	h.advanceAdvisor(held)
	h.clock.advance(revisit.Sub(h.clock.Now()) - time.Second)
	if early := h.advisorBatch(); len(early.Asks) != 0 {
		t.Fatalf("an ask whose wait is still active was offered again: %+v", early.Asks)
	}
	h.clock.advance(time.Second)
	if !h.clock.Now().Equal(revisit) {
		t.Fatal("the clock is not at the revisit time")
	}
	due := h.advisorBatch()
	if !slices.Equal(batchFlags(due), []string{flag}) || due.Asks[0].Token == held.Asks[0].Token || due.Asks[0].Recheck ||
		!advisorPart(t, due.Asks[0], flow.AdvisorPartWait).Missing {
		t.Fatalf("the ask was not offered again at exactly its revisit time: %+v", due.Asks)
	}
	before := h.eng.LastSeq()
	_, err := h.attachAdvice(held.Asks[0], nil)
	wantCode(t, err, flow.CodeConflict)
	if !strings.Contains(err.Error(), "stale") || h.eng.LastSeq() != before {
		t.Fatalf("a reply with the token from before the expiry: %v", err)
	}
	h.ok(h.attachAdvice(due.Asks[0], nil))
}

// An expired wait on a slice does not hide an active wait on its item: both are computed at batch and at attach
// time, so the slice wait's expiry changes the token and the reply prepared before it is refused.
func TestAdvisorExpiredSliceWaitDoesNotHideTheItemWait(t *testing.T) {
	h := advisorHarness(t)
	h.addAdvisor(nil)
	h.backlog(1)
	h.approvedItem("I1", 1)
	h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectSlice, ID: "I1.1"}, flow.AskAnswer, "Which target?", "pat"))
	flag := h.openAsk(flow.AskAnswer)
	sliceRevisit := h.clock.Now().Add(time.Hour)
	h.ok(h.eng.SetIntentionalWait(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectSlice, ID: "I1.1"}, "waiting on the style guide", sliceRevisit))
	h.ok(h.eng.SetIntentionalWait(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, "waiting on the vendor", h.clock.Now().Add(4*time.Hour)))
	held := h.advisorBatch()
	if !slices.Equal(batchFlags(held), []string{flag}) || advisorPart(t, held.Asks[0], flow.AdvisorPartWait).Missing ||
		advisorPart(t, held.Asks[0], flow.AdvisorPartSliceWait).Missing {
		t.Fatalf("held batch: %+v", held.Asks)
	}
	h.advanceAdvisor(held)
	h.clock.advance(sliceRevisit.Sub(h.clock.Now()))
	due := h.advisorBatch()
	if !slices.Equal(batchFlags(due), []string{flag}) || due.Asks[0].Token == held.Asks[0].Token {
		t.Fatalf("the slice wait's expiry did not offer the ask again: %+v", due.Asks)
	}
	itemWait := advisorPart(t, due.Asks[0], flow.AdvisorPartWait)
	if itemWait.Missing || !strings.Contains(string(itemWait.Data), "waiting on the vendor") || !advisorPart(t, due.Asks[0], flow.AdvisorPartSliceWait).Missing {
		t.Fatalf("after the slice wait expired: item wait %+v, slice wait %+v", itemWait, advisorPart(t, due.Asks[0], flow.AdvisorPartSliceWait))
	}
	_, err := h.attachAdvice(held.Asks[0], nil)
	wantCode(t, err, flow.CodeConflict)
	if !strings.Contains(err.Error(), "stale") {
		t.Fatalf("a reply from before the slice wait expired: %v", err)
	}
	h.ok(h.attachAdvice(due.Asks[0], nil))
}
