package flow

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

const (
	EvWorkstreamRecommendationSet = "workstream_recommendation_set"
	EvRecommendationAttached      = "recommendation_attached"

	RecommendationOff    = "off"
	RecommendationRecord = "record"
	RecommendationShow   = "show"

	RecommendationApprove  = "approve"
	RecommendationSendBack = "send-back"

	RecommendationEqual       = "equal"
	RecommendationDiffers     = "differs"
	RecommendationAbstained   = "abstained"
	RecommendationNotCompared = "not_compared"
	RecommendationNoDecision  = "no_decision"

	MaxRecommendationReasonRunes      = 2000
	MaxRecommendationAnswerRunes      = 2000
	MaxRecommendationAdvisorRunes     = 200
	MaxRecommendationRunRefRunes      = 500
	MaxRecommendationMissingFacts     = 10
	MaxRecommendationMissingFactRunes = 200
	MaxRecommendationIntegrityBytes   = 16384
	MaxRecommendationQuestions        = 10
	MaxRecommendationQuestionRunes    = 1000
	MaxRecommendationQuestionKeyRunes = 200

	// RecommendationRetry marks an advisor reply from a run over the same inputs as an earlier run of the same
	// delivery; RecommendationRecheck marks one from a recheck, a later delivery of an unchanged ask.
	RecommendationRetry   = "retry"
	RecommendationRecheck = "recheck"
)

var RecommendationModes = []string{RecommendationOff, RecommendationRecord, RecommendationShow}

var approvalAskChoices = []string{RecommendationApprove, RecommendationSendBack}

type RecommendationSettings struct {
	Mode string `json:"mode"`
}

type PartialRecommendationSettings struct {
	Mode *string `json:"mode,omitempty"`
}

var defaultRecommendationSettings = RecommendationSettings{Mode: RecommendationOff}

func DefaultRecommendationSettings() RecommendationSettings {
	return defaultRecommendationSettings
}

func (p PartialRecommendationSettings) Check() (string, error) {
	if p.Mode != nil && !slices.Contains(RecommendationModes, *p.Mode) {
		return "recommendation.mode", fail(CodeInvalid, "recommendation.mode must be one of %s", strings.Join(RecommendationModes, ", "))
	}
	return "", nil
}

var recommendationFields = []settingField[PartialRecommendationSettings, RecommendationSettings]{
	scalarSetting("recommendation.mode", func(p *PartialRecommendationSettings) **string { return &p.Mode }, func(s *RecommendationSettings) *string { return &s.Mode }),
}

func (p PartialRecommendationSettings) empty() bool {
	return !slices.ContainsFunc(recommendationFields, func(field settingField[PartialRecommendationSettings, RecommendationSettings]) bool {
		return field.present(&p)
	})
}

func (ws Workstream) RecommendationSettings() RecommendationSettings {
	return resolveSettings(recommendationFields, defaultRecommendationSettings, ws.settingDefaults().Recommendation, ws.OwnRecommendation)
}

type workstreamRecommendationSet struct {
	Workstream     string                        `json:"workstream"`
	Recommendation PartialRecommendationSettings `json:"recommendation"`
}

func (e *Engine) SetWorkstreamRecommendation(ctx context.Context, actor, requestID, workstream string, settings PartialRecommendationSettings) (Result, error) {
	return e.manage(ctx, actor, requestID, workstream, func(d *decider, ws *Workstream) error {
		if settings.empty() {
			return fail(CodeInvalid, "give at least one recommendation setting")
		}
		if _, err := settings.Check(); err != nil {
			return err
		}
		submitted := resolveSettings(recommendationFields, RecommendationSettings{}, settings)
		own := resolveSettings(recommendationFields, RecommendationSettings{}, ws.OwnRecommendation)
		for _, field := range recommendationFields {
			if field.present(&settings) && (!field.present(&ws.OwnRecommendation) || !field.equal(&own, &submitted)) {
				d.emit(EvWorkstreamRecommendationSet, workstreamRecommendationSet{Workstream: workstream, Recommendation: settings})
				return nil
			}
		}
		return nil
	})
}

func (ws *Workstream) setRecommendation(settings PartialRecommendationSettings) {
	submitted := resolveSettings(recommendationFields, RecommendationSettings{}, settings)
	for _, field := range recommendationFields {
		if field.present(&settings) {
			field.save(&ws.OwnRecommendation, &submitted)
		}
	}
}

// OwnerQuestion is a question a recommendation leaves for another owner. Owner is an opaque hint naming who should
// answer it, and Blocker optionally names what the question blocks.
type OwnerQuestion struct {
	Owner    string `json:"owner"`
	Question string `json:"question"`
	Blocker  string `json:"blocker,omitempty"`
}

func (q OwnerQuestion) check() error {
	for _, field := range []struct {
		name, text string
		limit      int
		required   bool
	}{{"question owner", q.Owner, MaxRecommendationQuestionKeyRunes, true}, {"question", q.Question, MaxRecommendationQuestionRunes, true},
		{"question blocker", q.Blocker, MaxRecommendationQuestionKeyRunes, false}} {
		if err := checkRecommendationText(field.name, field.text, field.limit, field.required); err != nil {
			return err
		}
	}
	if strings.ContainsAny(q.Owner, "\n\t") || strings.ContainsAny(q.Blocker, "\n\t") {
		return fail(CodeInvalid, "a question's owner and blocker must be single lines")
	}
	return nil
}

// KeepOwnerQuestions returns the well-formed questions, at most MaxRecommendationQuestions of them, and how many
// were dropped.
func KeepOwnerQuestions(questions []OwnerQuestion) (kept []OwnerQuestion, dropped int) {
	for _, q := range questions {
		if len(kept) == MaxRecommendationQuestions || q.check() != nil {
			dropped++
			continue
		}
		kept = append(kept, q)
	}
	return kept, dropped
}

// RecommendationRequest is an advisory recommendation for one open ask, bound to the subject revision and the
// owner it was prepared for. It carries exactly one of Choice, Answer or Abstain.
type RecommendationRequest struct {
	CriteriaRevision int64           `json:"criteria_revision"`
	ProposalRevision int64           `json:"proposal_revision,omitempty"`
	Owner            string          `json:"owner"`
	Choice           string          `json:"choice,omitempty"`
	Answer           string          `json:"answer,omitempty"`
	Abstain          bool            `json:"abstain,omitempty"`
	MissingFacts     []string        `json:"missing_facts,omitempty"`
	Questions        []OwnerQuestion `json:"questions,omitempty"`
	Reason           string          `json:"reason"`
	Confidence       *float64        `json:"confidence,omitempty"`
	ConfidenceLevel  string          `json:"confidence_level,omitempty"`
	Advisor          string          `json:"advisor"`
	RunRef           string          `json:"run_ref,omitempty"`
	Integrity        string          `json:"integrity,omitempty"`
}

type recommendationAttached struct {
	ID       string `json:"id"`
	FlagID   string `json:"flag_id"`
	Replaces string `json:"replaces,omitempty"`
	RecommendationRequest
	recommendationProvenance
}

// recommendationProvenance is what the host records about how a recommendation was built: the ask's revision token
// at attach, the advisor delivery it answers, whether that delivery was a retry or a recheck, and how many of its
// questions were dropped as malformed.
type recommendationProvenance struct {
	AskToken         string `json:"ask_token,omitempty"`
	Delivery         int    `json:"delivery,omitempty"`
	Resend           string `json:"resend,omitempty"`
	QuestionsDropped int    `json:"questions_dropped,omitempty"`
}

// Recommendation is the advisory recommendation recorded for an ask.
type Recommendation struct {
	ID       string    `json:"id"`
	FlagID   string    `json:"flag_id"`
	Replaces string    `json:"replaces,omitempty"`
	By       string    `json:"by"`
	At       time.Time `json:"at"`
	RecommendationRequest
	recommendationProvenance
	basis      askBasis
	rendered   bool
	renderedTo []string
}

func (e *Engine) AttachRecommendation(ctx context.Context, actor, requestID, flagID string, req RecommendationRequest) (Result, error) {
	if _, scoped := ctx.Value(runGrantKey{}).(RunGrant); scoped {
		return Result{}, fail(CodeForbidden, "a run token cannot attach a recommendation; %s", recommenderRoles)
	}
	res, err := e.execute(ctx, actor, requestID, func(d *decider) error {
		return d.attachRecommendation(flagID, req, recommendationProvenance{})
	})
	return checkConditionReplay(res, err, actor, requestID, []string{EvRecommendationAttached}, func(payload recommendationAttached) bool {
		return payload.FlagID == flagID && payload.Owner == req.Owner && payload.CriteriaRevision == req.CriteriaRevision &&
			payload.ProposalRevision == req.ProposalRevision && payload.Choice == req.Choice && payload.Answer == req.Answer &&
			payload.Abstain == req.Abstain && payload.Reason == req.Reason && payload.Advisor == req.Advisor
	})
}

const recommenderRoles = "who may attach: an owner or active collaborator of the ask's workstream, or an instance operator"

func (d *decider) attachRecommendation(flagID string, req RecommendationRequest, prov recommendationProvenance) error {
	f := d.s.Flags[flagID]
	if f == nil {
		return errUnknown("flag", flagID)
	}
	workstream, _ := d.s.waitSubject(f.Subject)
	ws := d.s.Workstreams[workstream]
	if d.actor == "" || !canContribute(d.s, d.cfg, ws, d.actor) {
		return fail(CodeForbidden, "%s may not attach a recommendation to ask %s; %s", d.actor, f.ID, recommenderRoles)
	}
	if ws == nil {
		return fail(CodeConflict, "ask %s has no workstream, so it takes no recommendation", f.ID)
	}
	if mode := ws.RecommendationSettings().Mode; mode == RecommendationOff {
		return fail(CodeConflict, "workstream %s has recommendation.mode off, so ask %s takes no recommendation; an owner or operator can set recommendation.mode to record or show", ws.Name, f.ID)
	}
	if f.Closed {
		return fail(CodeConflict, "ask %s is already closed (%s); a recommendation needs an open ask", f.ID, f.Outcome)
	}
	if f.answerTimedOut(d.now) {
		return fail(CodeConflict, "ask %s has timed out; a recommendation needs an open ask", f.ID)
	}
	if req.Owner != f.Owner {
		return fail(CodeConflict, "ask %s is owned by %s, not %s; prepare the recommendation for its current owner", f.ID, f.Owner, req.Owner)
	}
	criteria, proposal, err := d.s.recommendationRevisions(f)
	if err != nil {
		return err
	}
	if req.CriteriaRevision != criteria {
		return fail(CodeConflict, "the criteria of %s are at revision %d, not %d; assess the current revision", f.Subject.ID, criteria, req.CriteriaRevision)
	}
	if req.ProposalRevision != proposal {
		if proposal == 0 {
			return fail(CodeInvalid, "ask %s is not a plan or amend approval, so it takes no proposal_revision", f.ID)
		}
		return fail(CodeConflict, "the plan for %s is at revision %d, not %d; assess the current revision", f.Subject.ID, proposal, req.ProposalRevision)
	}
	if err := checkRecommendation(req, d.s.askChoices(f)); err != nil {
		return err
	}
	var dropped int
	req.Questions, dropped = KeepOwnerQuestions(req.Questions)
	prov.QuestionsDropped += dropped
	if prov.AskToken == "" {
		prov.AskToken = d.s.askToken(workstream, f, d.now)
	}
	d.emit(EvRecommendationAttached, recommendationAttached{
		ID: fmt.Sprintf("%s.r%d", f.ID, f.recommendations+1), FlagID: f.ID, Replaces: d.s.currentRecommendationID(f, d.now), RecommendationRequest: req,
		recommendationProvenance: prov,
	})
	return nil
}

func (s *State) recommendationRevisions(f *Flag) (criteria, proposal int64, err error) {
	_, _, meta, err := s.criteriaTarget(f.Subject)
	if err != nil {
		return 0, 0, fail(CodeConflict, "ask %s is not on an item or slice, so it takes no recommendation", f.ID)
	}
	if it := s.approvalAskItem(f); it != nil {
		proposal = it.ActionPlanRevision()
	}
	return meta.CriteriaRevision, proposal, nil
}

func (s *State) approvalAskItem(f *Flag) *Item {
	if f.Ask != AskApprove || f.Subject.Kind != SubjectItem {
		return nil
	}
	it := s.Items[f.Subject.ID]
	if it == nil || (it.ProposalFlag != f.ID && (it.Amend == nil || it.Amend.Flag != f.ID)) {
		return nil
	}
	return it
}

// askChoices lists the fixed choices an open ask offers; nil means it takes a free-text answer.
func (s *State) askChoices(f *Flag) []string {
	switch {
	case s.approvalAskItem(f) != nil:
		// A plan proposal that is the item's backlog-authored slices cannot be sent back, so it offers only approve.
		if it := s.approvalAskItem(f); it.ProposalFlag == f.ID && backlogPlanDeclineRefusal(it) != nil {
			return []string{RecommendationApprove}
		}
		return slices.Clone(approvalAskChoices)
	case s.isDeployFailureAsk(f.ID):
		return s.deployFailureChoices(f.ID)
	case s.isReleaseFailureAsk(f.ID):
		return slices.Clone(ReleaseChoices)
	case f.Subject.Kind == SubjectSlice && s.Slices[f.Subject.ID] != nil && s.Slices[f.Subject.ID].ReleaseFailure == f.ID:
		return slices.Clone(SliceReleaseChoices)
	}
	return nil
}

func checkRecommendationText(field, text string, limit int, required bool) error {
	if required && strings.TrimSpace(text) == "" {
		return fail(CodeInvalid, "a recommendation needs a %s", field)
	}
	if utf8.RuneCountInString(text) > limit {
		return fail(CodeInvalid, "the recommendation %s is longer than %d characters", field, limit)
	}
	if !validNoteText(text) {
		return fail(CodeInvalid, "the recommendation %s must be valid UTF-8 without control characters", field)
	}
	if HoldsRunToken(text) {
		return fail(CodeInvalid, "the recommendation %s holds a run credential; remove it", field)
	}
	return nil
}

func checkRecommendation(req RecommendationRequest, choices []string) error {
	return checkRecommendationWith(req, choices, false)
}

// checkRecommendationWith checks a recommendation; anyChoice skips the checks against the ask's choices, for a
// reply whose ask has not been looked up yet.
func checkRecommendationWith(req RecommendationRequest, choices []string, anyChoice bool) error {
	given := 0
	for _, set := range []bool{req.Choice != "", req.Answer != "", req.Abstain} {
		if set {
			given++
		}
	}
	if given != 1 {
		return fail(CodeInvalid, "a recommendation carries exactly one of a choice, an answer or an abstention")
	}
	switch {
	case anyChoice:
	case req.Choice != "" && len(choices) == 0:
		return fail(CodeInvalid, "the ask offers no fixed choices; recommend a free-text answer or abstain")
	case req.Choice != "" && !slices.Contains(choices, req.Choice):
		return fail(CodeInvalid, "the ask does not offer the choice %q; it offers %s", req.Choice, strings.Join(choices, ", "))
	case req.Answer != "" && len(choices) > 0:
		return fail(CodeInvalid, "the ask offers fixed choices (%s); recommend one of them or abstain", strings.Join(choices, ", "))
	}
	if err := checkRecommendationText("answer", req.Answer, MaxRecommendationAnswerRunes, false); err != nil {
		return err
	}
	if err := checkRecommendationText("reason", req.Reason, MaxRecommendationReasonRunes, true); err != nil {
		return err
	}
	if err := checkRecommendationText("advisor", req.Advisor, MaxRecommendationAdvisorRunes, true); err != nil {
		return err
	}
	if strings.ContainsAny(req.Advisor, "\n\t") || strings.ContainsAny(req.RunRef, "\n\t") {
		return fail(CodeInvalid, "the recommendation advisor and run_ref must be single lines")
	}
	if err := checkRecommendationText("run_ref", req.RunRef, MaxRecommendationRunRefRunes, false); err != nil {
		return err
	}
	if len(req.MissingFacts) > MaxRecommendationMissingFacts {
		return fail(CodeInvalid, "a recommendation lists at most %d missing facts", MaxRecommendationMissingFacts)
	}
	for _, fact := range req.MissingFacts {
		if err := checkRecommendationText("missing fact", fact, MaxRecommendationMissingFactRunes, true); err != nil {
			return err
		}
	}
	if req.Confidence != nil && (math.IsNaN(*req.Confidence) || *req.Confidence < 0 || *req.Confidence > 1) {
		return fail(CodeInvalid, "the recommendation confidence must be between 0 and 1")
	}
	if req.ConfidenceLevel != "" && !slices.Contains(AdvisorConfidences, req.ConfidenceLevel) {
		return fail(CodeInvalid, "the recommendation confidence_level must be one of %s", strings.Join(AdvisorConfidences, ", "))
	}
	if len(req.Integrity) > MaxRecommendationIntegrityBytes {
		return fail(CodeInvalid, "the recommendation integrity document is larger than %d bytes", MaxRecommendationIntegrityBytes)
	}
	if !utf8.ValidString(req.Integrity) || strings.IndexFunc(req.Integrity, func(r rune) bool { return r < 0x20 && r != '\n' && r != '\t' && r != '\r' || r == 0x7f }) >= 0 {
		return fail(CodeInvalid, "the recommendation integrity document must be valid UTF-8 without control characters")
	}
	if HoldsRunToken(req.Integrity) {
		return fail(CodeInvalid, "the recommendation integrity document holds a run credential; remove it")
	}
	return nil
}

// CurrentRecommendation returns the recommendation that is current for an open ask, or nil when it has none or
// the one it had is stale. It judges the ask at the read's time (readNow): the engine's clock when the read or command
// began, the same time a command's resolution and recommendation_response checks judge it at.
func (s *State) CurrentRecommendation(flagID string) *Recommendation {
	f := s.Flags[flagID]
	if f == nil || f.Closed {
		return nil
	}
	return s.currentRecommendation(f, s.readNow())
}

func (s *State) currentRecommendation(f *Flag, now time.Time) *Recommendation {
	rec := f.recommendation
	if rec == nil || s.recommendationStale(f, rec, now) {
		return nil
	}
	return rec
}

func (s *State) currentRecommendationID(f *Flag, now time.Time) string {
	if rec := s.currentRecommendation(f, now); rec != nil {
		return rec.ID
	}
	return ""
}

// askToken is the ask's revision token, as an advisor batch built at now would carry it.
func (s *State) askToken(workstream string, f *Flag, now time.Time) string {
	return s.advisorAsk(s.sharedAdvisorIndex(workstream), workstream, f, now).Token
}

// heldReads maps a *State, while a read or command holds it, to that call's heldRead. It lives outside State so
// that holding a read leaves the state itself unchanged.
var heldReads sync.Map

// heldRead is what one read or command shares across every ask it judges: the time it judges them at, and each
// workstream's advisor index, built at most once.
type heldRead struct {
	now     time.Time
	indexes map[string]*advisorIndex
}

// advisorIndexBuilds counts advisor index builds, so a test can check that a render builds each index once.
var advisorIndexBuilds atomic.Int64

// sharedAdvisorIndex is workstream's advisor index, built once while the state holds a read and rebuilt on every
// call otherwise.
func (s *State) sharedAdvisorIndex(workstream string) *advisorIndex {
	held, ok := heldReads.Load(s)
	if !ok {
		return s.advisorIndex(workstream)
	}
	read := held.(*heldRead)
	idx := read.indexes[workstream]
	if idx == nil {
		idx = s.advisorIndex(workstream)
		read.indexes[workstream] = idx
	}
	return idx
}

// holdRead makes now the time every ask is judged at, and keeps each workstream's advisor index for reuse, until the
// returned release is called. A read holds the engine's clock when it began and a command its decider's now, so a
// display read and a command at the same moment judge recorded waits alike. It is held only under the engine's
// lock, while the state changes only through Apply, which drops every held index but keeps the time. A hold taken
// while one is held keeps the outer one.
func (s *State) holdRead(now time.Time) (release func()) {
	if _, held := heldReads.Load(s); held {
		return func() {}
	}
	heldReads.Store(s, &heldRead{now: now, indexes: map[string]*advisorIndex{}})
	return func() { heldReads.Delete(s) }
}

// readNow is the time the held read or command judges asks at. A state read outside any hold, which only tests and
// replay do, falls back to the time of the last recorded event.
func (s *State) readNow() time.Time {
	if held, ok := heldReads.Load(s); ok {
		return held.(*heldRead).now
	}
	return s.lastEvent.At
}

func (s *State) dropAdvisorIndexes() {
	if held, ok := heldReads.Load(s); ok {
		clear(held.(*heldRead).indexes)
	}
}

func (s *State) recommendationStale(f *Flag, rec *Recommendation, now time.Time) bool {
	// Any owner change after the recommendation was attached makes it stale for good, even when a later change
	// hands the ask back to the owner it was attached for.
	if rec.Owner != f.Owner || s.flagOwnerSeq[f.ID] > rec.basis.seq || s.basisMovedSince(f.Subject, rec.basis) {
		return true
	}
	if it := s.approvalAskItem(f); it != nil && it.ActionPlanRevision() != rec.ProposalRevision {
		return true
	}
	// A choice the ask no longer offers, such as send-back on a plan proposal that has become its item's
	// backlog-authored slices, would advise a decision the ask refuses.
	if choices := s.askChoices(f); rec.Choice != "" && len(choices) > 0 && !slices.Contains(choices, rec.Choice) {
		return true
	}
	// The ask's token covers the owner, the allowed choices, the evidence, the rules and the recorded waits the
	// recommendation was built from, so a change to any of them after the attach leaves the recommendation stale.
	if rec.AskToken != "" {
		workstream, _ := s.waitSubject(f.Subject)
		if s.askToken(workstream, f, now) != rec.AskToken {
			return true
		}
	}
	return false
}

func (s *State) applyRecommendation(e Event) error {
	if e.Type == EvWorkstreamRecommendationSet {
		var p workstreamRecommendationSet
		if err := json.Unmarshal(e.Data, &p); err != nil {
			return err
		}
		ws := s.Workstreams[p.Workstream]
		if ws == nil {
			return errUnknown("workstream", p.Workstream)
		}
		ws.setRecommendation(p.Recommendation)
		return nil
	}
	var p recommendationAttached
	if err := json.Unmarshal(e.Data, &p); err != nil {
		return err
	}
	f := s.Flags[p.FlagID]
	if f == nil {
		return errUnknown("flag", p.FlagID)
	}
	if f.Closed {
		return fmt.Errorf("recommendation %s for closed ask %s", p.ID, f.ID)
	}
	rec := &Recommendation{ID: p.ID, FlagID: p.FlagID, Replaces: p.Replaces, By: e.Actor, At: e.At, RecommendationRequest: p.RecommendationRequest,
		recommendationProvenance: p.recommendationProvenance}
	rec.MissingFacts = slices.Clone(p.MissingFacts)
	rec.Questions = slices.Clone(p.Questions)
	rec.basis = s.subjectBasis(f.Subject, e.Seq)
	f.recommendation = rec
	f.recommendations++
	return nil
}

func (s *State) subjectBasis(subject Subject, seq int64) askBasis {
	basis := askBasis{seq: seq}
	switch subject.Kind {
	case SubjectSlice:
		if sl := s.Slices[subject.ID]; sl != nil && s.Items[sl.ItemID] != nil {
			basis.sliceCriteria, basis.itemCriteria = sl.CriteriaRevision, s.Items[sl.ItemID].CriteriaRevision
		}
	case SubjectItem:
		if it := s.Items[subject.ID]; it != nil {
			basis.itemCriteria = it.CriteriaRevision
		}
	}
	return basis
}

// linkRecommendation records on a resolution the recommendation that was current for the ask and how the
// decision compared with it.
func (d *decider) linkRecommendation(p flagResolved) flagResolved {
	return d.linkRecommendationResponse(d.linkCurrentRecommendation(p))
}

func (d *decider) linkCurrentRecommendation(p flagResolved) flagResolved {
	f := d.s.Flags[p.FlagID]
	if f == nil || f.Closed {
		return p
	}
	rec := d.s.currentRecommendation(f, d.now)
	if rec == nil {
		if _, decided := d.personDecision(f, p); !decided {
			return p
		}
		return d.linkMissingRecommendation(f, p)
	}
	p.Recommendation = rec.ID
	if workstream, _ := d.s.waitSubject(f.Subject); d.s.Workstreams[workstream] != nil {
		p.RecommendationDisplay = d.s.Workstreams[workstream].RecommendationSettings().Mode
	}
	p.RecommendationDecision = d.recommendationDecision(f, rec, p)
	shown := rec.rendered
	p.RecommendationShown = &shown
	return p
}

// linkMissingRecommendation records that an ask in a workstream with a stored advisor was decided by a person, or
// timed out, before any current recommendation was attached. Workstreams without an advisor record nothing, as before.
func (d *decider) linkMissingRecommendation(f *Flag, p flagResolved) flagResolved {
	workstream, _ := d.s.waitSubject(f.Subject)
	ws := d.s.Workstreams[workstream]
	if ws == nil || len(ws.Advisors) == 0 || f.Owner == "" {
		return p
	}
	mode := ws.RecommendationSettings().Mode
	if mode == RecommendationOff {
		return p
	}
	if _, _, err := d.s.recommendationRevisions(f); err != nil {
		return p
	}
	p.RecommendationDisplay, p.RecommendationDecision, p.RecommendationMissing = mode, RecommendationNoneInTime, d.s.advisorMissing(f, ws)
	return p
}

// flagTimedOut is flag_timed_out with the no-recommendation-in-time record a workstream with a stored advisor adds.
type flagTimedOut struct {
	FlagID                 string `json:"flag_id"`
	RecommendationDisplay  string `json:"recommendation_display,omitempty"`
	RecommendationDecision string `json:"recommendation_decision,omitempty"`
	RecommendationMissing  string `json:"recommendation_missing,omitempty"`
}

// linkTimedOutRecommendation records on a timeout, as on a resolution, that an ask in a workstream with a stored
// advisor timed out with no current recommendation. Anything else times out with the plain flag reference, as before.
func (d *decider) linkTimedOutRecommendation(ref flagRef) any {
	f := d.s.Flags[ref.FlagID]
	if f == nil || f.Closed || d.s.currentRecommendation(f, d.now) != nil {
		return ref
	}
	link := d.linkMissingRecommendation(f, flagResolved{FlagID: ref.FlagID})
	if link.RecommendationDecision == "" {
		return ref
	}
	return flagTimedOut{FlagID: ref.FlagID, RecommendationDisplay: link.RecommendationDisplay, RecommendationDecision: link.RecommendationDecision,
		RecommendationMissing: link.RecommendationMissing}
}

// personDecision reports whether a resolution is a person's decision, and the fixed choice it took when it has
// one. A withdrawal, a closure by Metronome or an automatic approval is not.
func (d *decider) personDecision(f *Flag, p flagResolved) (decision string, decided bool) {
	switch {
	case d.actor == SystemActor:
	case d.s.approvalAskItem(f) != nil:
		decision, decided = d.askDecision, d.askDecision != ""
	case p.Resolution == flagAnswered:
		decided = true
		if choices := d.s.askChoices(f); len(choices) > 0 {
			decision = chosenFrom(choices, d.askDecision)
		}
	}
	return decision, decided
}

func (d *decider) recommendationDecision(f *Flag, rec *Recommendation, p flagResolved) string {
	decision, decided := d.personDecision(f, p)
	switch {
	case !decided:
		return RecommendationNoDecision
	case rec.Abstain:
		return RecommendationAbstained
	case rec.Choice == "" || decision == "":
		return RecommendationNotCompared
	case decision == rec.Choice:
		return RecommendationEqual
	}
	return RecommendationDiffers
}

// chosenFrom returns the fixed choice an answer took. taken is the choice the deciding command chose, never read
// from the answer text: a plain answer whose text merely starts like "drop: " is still a plain answer, and a plain
// answer to a failed-release or failed-deploy ask runs it again.
func chosenFrom(choices []string, taken string) string {
	if taken != "" && slices.Contains(choices, taken) {
		return taken
	}
	if slices.Contains(choices, ReleaseChoiceRunAgain) {
		return ReleaseChoiceRunAgain
	}
	return ""
}
