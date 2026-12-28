package flow

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	EvWorkstreamRoutingSet = "workstream_routing_set"
	EvAskRouted            = "ask_routed"
	EvAskRouteReturned     = "ask_route_returned"
	EvRouteAnswerRefused   = "route_answer_refused"

	RoutingOff = "off"
	RoutingOn  = "on"

	ResolvedLocal    = "local"
	ResolvedRouted   = "routed"
	ResolvedByPerson = "person"
	ResolvedByPolicy = "policy"

	RouteReturnTimeout  = "timeout"
	RouteReturnRefused  = "refused"
	RouteReturnUnusable = "unusable"
	// RouteReturnRemoved is recorded when the router is removed while it holds the ask. It is not a reason a router
	// can report, so it is not in routeReturnKind.
	RouteReturnRemoved = "removed"
	// RouteReturnPaused is recorded when the router is paused while it holds the ask. Like removed, a router cannot
	// report it.
	RouteReturnPaused = "paused"
	// RouteReturnInterrupted is recorded when the router answered cleanly but the host could not record the answer,
	// for example because the router's definition changed mid-round. The router made no failure, so the ask is not
	// retired at its revision and may be routed again.
	RouteReturnInterrupted = "interrupted"
	// RouteReturnUnresolved is recorded when the router's loop is disabled because its command no longer resolves.
	RouteReturnUnresolved = "unresolved"
	// RouteReturnStopped is recorded when the router's loop stops after max_failures failed rounds in a row.
	RouteReturnStopped = "stopped"

	RouteRefusedExcluded     = "excluded_kind"
	RouteRefusedNotRouted    = "not_routed"
	RouteRefusedStale        = "stale_revision"
	RouteRefusedUnauthorized = "unauthorized"

	RouteEvidenceCriteria = "criteria"
	RouteEvidenceDetails  = "details"
	RouteEvidenceRefs     = "refs"

	RouteSchemaVersion = 1
	MaxRouteTextRunes  = 2000
)

var (
	RoutingModes    = []string{RoutingOff, RoutingOn}
	RouteEvidences  = []string{RouteEvidenceCriteria, RouteEvidenceDetails, RouteEvidenceRefs}
	routableKinds   = []AskType{AskDecide, AskAnswer, AskVerify}
	routeReturnKind = []string{RouteReturnTimeout, RouteReturnRefused, RouteReturnUnusable}
	// hostReturnKind are the reasons the host returns one routed ask for without the router having failed it; they
	// leave the ask routable at its revision.
	hostReturnKind = []string{RouteReturnInterrupted}
	// routeReleaseKind are the reasons the host returns every ask a router holds when its loop can no longer run.
	routeReleaseKind = []string{RouteReturnUnresolved, RouteReturnStopped}
)

type RoutingSettings struct {
	Mode      string   `json:"mode"`
	Kinds     []string `json:"kinds"`
	Evidence  []string `json:"evidence"`
	Answerers []string `json:"answerers"`
}

type PartialRoutingSettings struct {
	Mode      *string   `json:"mode,omitempty"`
	Kinds     *[]string `json:"kinds,omitempty"`
	Evidence  *[]string `json:"evidence,omitempty"`
	Answerers *[]string `json:"answerers,omitempty"`
}

var defaultRoutingSettings = RoutingSettings{Mode: RoutingOff}

func DefaultRoutingSettings() RoutingSettings { return defaultRoutingSettings }

func (p PartialRoutingSettings) Check() (string, error) {
	if p.Mode != nil && !slices.Contains(RoutingModes, *p.Mode) {
		return "routing.mode", fail(CodeInvalid, "routing.mode must be one of %s", strings.Join(RoutingModes, ", "))
	}
	if p.Kinds != nil {
		for _, kind := range *p.Kinds {
			if !slices.Contains(routableKinds, AskType(kind)) {
				return "routing.kinds", fail(CodeInvalid, "routing.kinds takes decide, answer or verify; plan, merge and release approvals are never routed")
			}
		}
	}
	if p.Evidence != nil {
		for _, part := range *p.Evidence {
			if !slices.Contains(RouteEvidences, part) {
				return "routing.evidence", fail(CodeInvalid, "routing.evidence takes %s", strings.Join(RouteEvidences, ", "))
			}
		}
	}
	if p.Answerers != nil {
		for _, answerer := range *p.Answerers {
			if !ValidActor(answerer) {
				return "routing.answerers", fail(CodeInvalid, "routing.answerers takes valid actor names")
			}
		}
	}
	return "", nil
}

var routingFields = []settingField[PartialRoutingSettings, RoutingSettings]{
	scalarSetting("routing.mode", func(p *PartialRoutingSettings) **string { return &p.Mode }, func(s *RoutingSettings) *string { return &s.Mode }),
	setting("routing.kinds", func(p *PartialRoutingSettings) **[]string { return &p.Kinds }, func(s *RoutingSettings) *[]string { return &s.Kinds }, slices.Equal[[]string]),
	setting("routing.evidence", func(p *PartialRoutingSettings) **[]string { return &p.Evidence }, func(s *RoutingSettings) *[]string { return &s.Evidence }, slices.Equal[[]string]),
	setting("routing.answerers", func(p *PartialRoutingSettings) **[]string { return &p.Answerers }, func(s *RoutingSettings) *[]string { return &s.Answerers }, slices.Equal[[]string]),
}

func (p PartialRoutingSettings) empty() bool {
	return !slices.ContainsFunc(routingFields, func(field settingField[PartialRoutingSettings, RoutingSettings]) bool { return field.present(&p) })
}

func (ws Workstream) RoutingSettings() RoutingSettings {
	return resolveSettings(routingFields, defaultRoutingSettings, ws.settingDefaults().Routing, ws.OwnRouting)
}

type workstreamRoutingSet struct {
	Workstream string                 `json:"workstream"`
	Routing    PartialRoutingSettings `json:"routing"`
}

func (e *Engine) SetWorkstreamRouting(ctx context.Context, actor, requestID, workstream string, settings PartialRoutingSettings) (Result, error) {
	return e.manage(ctx, actor, requestID, workstream, func(d *decider, ws *Workstream) error {
		if settings.empty() {
			return fail(CodeInvalid, "give at least one routing setting")
		}
		if _, err := settings.Check(); err != nil {
			return err
		}
		submitted := resolveSettings(routingFields, RoutingSettings{}, settings)
		own := resolveSettings(routingFields, RoutingSettings{}, ws.OwnRouting)
		for _, field := range routingFields {
			if field.present(&settings) && (!field.present(&ws.OwnRouting) || !field.equal(&own, &submitted)) {
				d.emit(EvWorkstreamRoutingSet, workstreamRoutingSet{Workstream: workstream, Routing: settings})
				return nil
			}
		}
		return nil
	})
}

func (ws *Workstream) setRouting(settings PartialRoutingSettings) {
	submitted := resolveSettings(routingFields, RoutingSettings{}, settings)
	for _, field := range routingFields {
		if field.present(&settings) {
			field.save(&ws.OwnRouting, &submitted)
		}
	}
}

// RoutedAsk marks an open ask as handed to a router: which router, since when, and the handoff id bound to the
// ask's revision at that moment.
type RoutedAsk struct {
	HandoffID string    `json:"handoff_id"`
	Router    string    `json:"router"`
	Since     time.Time `json:"since"`
	token     string
}

// RouteLog is the record kept on an ask that was handed to a router: each return to its owner and each refused
// answer. It is never cleared, so nothing recorded about the ask is lost.
type RouteLog struct {
	Returns  []RouteReturn  `json:"returns,omitempty"`
	Refusals []RouteRefusal `json:"refusals,omitempty"`
	returned map[string]bool
}

func (f *Flag) routeLog() *RouteLog {
	if f.RouteLog == nil {
		f.RouteLog = &RouteLog{returned: map[string]bool{}}
	}
	if f.RouteLog.returned == nil {
		f.RouteLog.returned = map[string]bool{}
	}
	return f.RouteLog
}

func (f *Flag) returnedAt(token string) bool { return f.RouteLog != nil && f.RouteLog.returned[token] }

type RouteReturn struct {
	HandoffID string    `json:"handoff_id"`
	Router    string    `json:"router"`
	Reason    string    `json:"reason"`
	At        time.Time `json:"at"`
}

type RouteRefusal struct {
	HandoffID string    `json:"handoff_id,omitempty"`
	Reason    string    `json:"reason"`
	Answerer  string    `json:"answerer"`
	At        time.Time `json:"at"`
}

type askRouted struct {
	Workstream string `json:"workstream"`
	Router     string `json:"router"`
	FlagID     string `json:"flag_id"`
	HandoffID  string `json:"handoff_id"`
	Token      string `json:"token"`
}

type askRouteReturned struct {
	Workstream string `json:"workstream"`
	Router     string `json:"router"`
	FlagID     string `json:"flag_id"`
	HandoffID  string `json:"handoff_id"`
	Token      string `json:"token,omitempty"`
	Reason     string `json:"reason"`
}

type routeAnswerRefused struct {
	Workstream string `json:"workstream"`
	Router     string `json:"router"`
	FlagID     string `json:"flag_id"`
	HandoffID  string `json:"handoff_id,omitempty"`
	Reason     string `json:"reason"`
	Answerer   string `json:"answerer"`
}

func (s *State) applyRouting(e Event) error {
	switch e.Type {
	case EvWorkstreamRoutingSet:
		var p workstreamRoutingSet
		if err := json.Unmarshal(e.Data, &p); err != nil {
			return err
		}
		ws := s.Workstreams[p.Workstream]
		if ws == nil {
			return errUnknown("workstream", p.Workstream)
		}
		ws.setRouting(p.Routing)
		return nil
	case EvAskRouted:
		var p askRouted
		if err := json.Unmarshal(e.Data, &p); err != nil {
			return err
		}
		f := s.Flags[p.FlagID]
		if f == nil {
			return errUnknown("flag", p.FlagID)
		}
		f.Routed = &RoutedAsk{HandoffID: p.HandoffID, Router: p.Router, Since: e.At, token: p.Token}
	case EvAskRouteReturned:
		var p askRouteReturned
		if err := json.Unmarshal(e.Data, &p); err != nil {
			return err
		}
		f := s.Flags[p.FlagID]
		if f == nil {
			return errUnknown("flag", p.FlagID)
		}
		f.Routed = nil
		log := f.routeLog()
		// Only a router-reported failure retires the ask at this token; a paused, removed, disabled or stopped
		// router, or an answer the host could not record, hands it back so it can be routed again once the router
		// is resumed, re-added, fixed or replaced.
		if slices.Contains(routeReturnKind, p.Reason) {
			log.returned[p.Token] = true
		}
		log.Returns = append(log.Returns, RouteReturn{HandoffID: p.HandoffID, Router: p.Router, Reason: p.Reason, At: e.At})
	case EvRouteAnswerRefused:
		var p routeAnswerRefused
		if err := json.Unmarshal(e.Data, &p); err != nil {
			return err
		}
		f := s.Flags[p.FlagID]
		if f == nil {
			return errUnknown("flag", p.FlagID)
		}
		log := f.routeLog()
		log.Refusals = append(log.Refusals, RouteRefusal{HandoffID: p.HandoffID, Reason: p.Reason, Answerer: p.Answerer, At: e.At})
	}
	return nil
}

// ItemResume is how long one item waited on a decision, from the ask being raised until it was settled.
type ItemResume struct {
	ItemID       string        `json:"item_id"`
	TimeToResume time.Duration `json:"time_to_resume"`
}

// DecisionRecord is derived on replay from an answered ask's resolution event.
type DecisionRecord struct {
	FlagID     string       `json:"flag_id"`
	Workstream string       `json:"workstream"`
	Via        string       `json:"via"`
	By         string       `json:"by"`
	HumanWork  bool         `json:"human_work"`
	At         time.Time    `json:"at"`
	Resumes    []ItemResume `json:"resumes"`
}

// DecisionSummary counts the decisions of a workstream recorded with resolution markers. A decision that unblocks
// several items is one decision; each blocked item has its own time to resume.
type DecisionSummary struct {
	Decisions int          `json:"decisions"`
	Local     int          `json:"local"`
	Routed    int          `json:"routed"`
	Person    int          `json:"person"`
	Policy    int          `json:"policy"`
	HumanWork int          `json:"human_work"`
	Resumes   []ItemResume `json:"resumes"`
}

func (s *State) applyRoutingResolution(f *Flag, p flagResolved, e Event) {
	f.Routed = nil
	if p.Resolution != flagAnswered || p.ResolvedVia == "" {
		return
	}
	f.ResolvedVia, f.ResolvedBy, f.RoutedAnswerer, f.RouteVerification = p.ResolvedVia, p.ResolvedBy, p.RoutedAnswerer, p.RouteVerification
	workstream, subjectItem := s.waitSubject(f.Subject)
	rec := &DecisionRecord{FlagID: f.ID, Workstream: workstream, Via: p.ResolvedVia, By: p.ResolvedBy, HumanWork: p.ResolvedBy == ResolvedByPerson, At: e.At}
	if subjectItem != nil {
		for _, id := range s.blockedBy(subjectItem) {
			rec.Resumes = append(rec.Resumes, ItemResume{ItemID: id, TimeToResume: e.At.Sub(f.RaisedAt)})
		}
	}
	if s.decisions == nil {
		s.decisions = map[string]*DecisionRecord{}
	}
	s.decisions[f.ID] = rec
}

// blockedBy is the subject and every item that waits on it, directly or through another waiting item. It walks only
// the items that name a blocked item in their after list, read from the after-ref index, so its cost follows the
// subject's dependents and not the number of items.
func (s *State) blockedBy(subject *Item) []string {
	blocked := map[string]bool{subject.ID: true}
	for queue := []string{subject.ID}; len(queue) > 0; queue = queue[1:] {
		target := s.Items[queue[0]]
		if target == nil {
			continue
		}
		for _, id := range slices.Sorted(mapsKeys(s.itemsAfter(target.Ref))) {
			if blocked[id] {
				continue
			}
			for _, dep := range s.ItemDependenciesOf(id) {
				if dep.Waiting && dep.ItemID == target.ID {
					blocked[id] = true
					queue = append(queue, id)
					break
				}
			}
		}
	}
	return slices.Sorted(mapsKeys(blocked))
}

// itemsAfter is the ids of the items whose after list names ref. The index is built on first use and kept current as
// items are created and updated; a repository rename rewrites after lists, so it drops the index to be rebuilt.
func (s *State) itemsAfter(ref string) map[string]bool {
	if s.afterRefs == nil {
		s.afterRefs = map[string]map[string]bool{}
		for id, it := range s.Items {
			s.indexAfter(id, nil, it.After)
		}
	}
	return s.afterRefs[s.canonicalRef(ref)]
}

// indexAfter moves item id in the after-ref index from the refs in old to those in next. It does nothing until the
// index is first built.
func (s *State) indexAfter(id string, old, next []string) {
	if s.afterRefs == nil {
		return
	}
	for _, ref := range old {
		if ids := s.afterRefs[s.canonicalRef(ref)]; ids != nil {
			delete(ids, id)
		}
	}
	for _, ref := range next {
		key := s.canonicalRef(ref)
		if s.afterRefs[key] == nil {
			s.afterRefs[key] = map[string]bool{}
		}
		s.afterRefs[key][id] = true
	}
}

func mapsKeys(m map[string]bool) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

func (s *State) DecisionSummaryOf(workstream string) DecisionSummary {
	var sum DecisionSummary
	for _, id := range slices.Sorted(func(yield func(string) bool) {
		for id := range s.decisions {
			if !yield(id) {
				return
			}
		}
	}) {
		rec := s.decisions[id]
		if rec.Workstream != workstream {
			continue
		}
		sum.Decisions++
		if rec.Via == ResolvedRouted {
			sum.Routed++
		} else {
			sum.Local++
		}
		if rec.By == ResolvedByPolicy {
			sum.Policy++
		} else {
			sum.Person++
		}
		if rec.HumanWork {
			sum.HumanWork++
		}
		sum.Resumes = append(sum.Resumes, rec.Resumes...)
	}
	return sum
}

func (e *Engine) DecisionSummary(workstream string) DecisionSummary {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.state.DecisionSummaryOf(workstream)
}

// linkRouting records on an answered resolution whether it was settled locally or through a router, and separately
// whether a person or a policy decided. A workstream with routing off records nothing, as before.
func (d *decider) linkRouting(p flagResolved) flagResolved {
	f := d.s.Flags[p.FlagID]
	if f == nil || p.Resolution != flagAnswered {
		return p
	}
	if d.routed != nil && d.routed.FlagID == f.ID {
		p.ResolvedVia, p.ResolvedBy = ResolvedRouted, d.routed.Kind
		p.RoutedAnswerer, p.RouteVerification, p.RouteHandoff = d.routed.AnsweredBy, d.routed.Verification, d.routed.HandoffID
		return p
	}
	workstream, _ := d.s.waitSubject(f.Subject)
	if ws := d.s.Workstreams[workstream]; ws == nil || ws.RoutingSettings().Mode != RoutingOn {
		return p
	}
	p.ResolvedVia, p.ResolvedBy = ResolvedLocal, ResolvedByPerson
	if d.actor == SystemActor {
		p.ResolvedBy = ResolvedByPolicy
	}
	return p
}

// routeToken is the revision of the ask alone: the brief a router is handed (its question, options and the evidence
// policy permits) and the ask's own state. Nothing outside the ask moves it, so settling a sibling ask or a change
// to a related item never makes a handoff stale.
func routeToken(s *State, idx *advisorIndex, workstream string, f *Flag, policy RoutingSettings, now time.Time) string {
	brief, full := s.routeBriefParts(idx, workstream, f, policy, "", now)
	own := struct {
		Brief     RouteBrief `json:"brief"`
		Full      []string   `json:"full,omitempty"`
		Owner     string     `json:"owner"`
		OwnerSeq  int64      `json:"owner_seq"`
		Answerer  Answerer   `json:"answerer"`
		Effective Answerer   `json:"effective_answerer"`
		RaisedSeq int64      `json:"raised_seq"`
		TimeoutAt time.Time  `json:"timeout_at"`
		ParkedAt  time.Time  `json:"parked_at"`
		PlanHold  bool       `json:"plan_hold"`
	}{brief, full, f.Owner, s.flagOwnerSeq[f.ID], f.Answerer, s.effectiveAnswerer(f), f.raisedBasis.seq, f.TimeoutAt, f.ParkedAt, f.PlanHold}
	data, _ := json.Marshal(own)
	sum := sha256.Sum256(data)
	return "r1." + hex.EncodeToString(sum[:16])
}

// RouteHandoffID is the id a handoff carries, bound to the ask's revision token.
func RouteHandoffID(workstream, router, flagID, token string) string {
	sum := sha256.Sum256([]byte("metronome route\x00" + workstream + "\x00" + router + "\x00" + flagID + "\x00" + token))
	return "rh-" + hex.EncodeToString(sum[:12])
}

// routeRefusal says why an ask is never routed, or "" when its kind may be.
func (s *State) routeRefusal(f *Flag) string {
	switch {
	case f.Ask == AskApprove || answerRouteRefuses(f):
		return "plan, merge and release approvals, and asks that close themselves, are never routed"
	case f.UnconfirmedRemote != nil || f.DroppedPR != nil:
		return "remote termination and dropped PR asks are never routed"
	case s.rolloutExposureAskRelease(f.ID) != nil:
		return "rollout exposure asks are never routed"
	case len(s.askChoices(f)) > 0:
		// A routed answer is free text, so it may never pick a deploy or release action from a fixed choice set.
		return "asks with a fixed choice set, such as failed deploy and release failure asks, take a choice through their own command and are never routed"
	}
	if it := s.Items[f.Subject.ID]; f.Subject.Kind == SubjectItem && it != nil && it.ReleaseSignoff == f.ID {
		return "release sign-offs are never routed"
	}
	if sl := s.Slices[f.Subject.ID]; f.Subject.Kind == SubjectSlice && sl != nil && sl.TriageAsk != nil && sl.TriageAsk.FlagID == f.ID && sl.TriageAsk.HasThreads {
		return "review triage asks with open threads take a reply through the review command and are never routed"
	}
	// A refine decision is accepted against the acting actor, not the router's recorded answerer, so it is never routed.
	if it := s.Items[f.Subject.ID]; f.Subject.Kind == SubjectItem && it != nil && it.Refinement != nil && it.Refinement.Ask == f.ID {
		return "refine decisions are accepted by a person and never routed"
	}
	return ""
}

// routeEligible reports whether policy lets an ask in workstream be handed to a router. Only policy decides: a
// recommendation never makes an ask eligible. The ask's owner must be outside the workstream.
func (s *State) routeEligible(cfg Config, workstream string, f *Flag, now time.Time) bool {
	ws := s.Workstreams[workstream]
	if ws == nil || f == nil || f.Closed || f.withdrawn || f.Owner == "" || f.answerTimedOut(now) {
		return false
	}
	policy := ws.RoutingSettings()
	if policy.Mode != RoutingOn || !slices.Contains(policy.Kinds, string(f.Ask)) || s.routeRefusal(f) != "" {
		return false
	}
	if stream, _ := s.waitSubject(f.Subject); stream != workstream || s.effectiveAnswerer(f) != AnswererWorkstreamRole {
		return false
	}
	if canContribute(s, cfg, ws, f.Owner) {
		return false
	}
	_, _, err := s.recommendationRevisions(f)
	return err == nil
}

// RouteOption is one fixed choice the ask offers.
type RouteOption struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// RouteEvidencePart is one permitted piece of evidence, or references to it.
type RouteEvidencePart struct {
	ID   string          `json:"id"`
	Text string          `json:"text,omitempty"`
	Data json.RawMessage `json:"data,omitempty"`
	Refs []AdvisorRef    `json:"refs,omitempty"`
}

// RouteBrief is what a router command is handed for one ask: the question, the allowed options and the evidence the
// workstream's policy lets leave it. It carries no owner, no identity, no advice and no personal context.
type RouteBrief struct {
	FlagID    string              `json:"flag_id"`
	HandoffID string              `json:"handoff_id"`
	Kind      AskType             `json:"kind"`
	Question  string              `json:"question"`
	Options   []RouteOption       `json:"options"`
	Evidence  []RouteEvidencePart `json:"evidence"`
}

type RouteHandoffRef struct {
	FlagID    string `json:"flag_id"`
	HandoffID string `json:"handoff_id"`
	Token     string `json:"token,omitempty"`
}

// RouteBatch is what the host writes to a router command's stdin.
type RouteBatch struct {
	SchemaVersion  int               `json:"schema_version"`
	Workstream     string            `json:"workstream"`
	Router         string            `json:"router"`
	AsOf           time.Time         `json:"as_of"`
	TimeoutSeconds int               `json:"deadline_seconds"`
	Asks           []RouteBrief      `json:"asks"`
	Tokens         []RouteHandoffRef `json:"-"`
	Expired        []RouteHandoffRef `json:"-"`
}

func (s *State) routeBrief(idx *advisorIndex, workstream string, f *Flag, policy RoutingSettings, handoff string, now time.Time) RouteBrief {
	brief, _ := s.routeBriefParts(idx, workstream, f, policy, handoff, now)
	return brief
}

// routeBriefParts builds the brief and, for each permitted part that was cut short, a digest of its whole content.
func (s *State) routeBriefParts(idx *advisorIndex, workstream string, f *Flag, policy RoutingSettings, handoff string, now time.Time) (RouteBrief, []string) {
	var full []string
	ask := s.advisorAsk(idx, workstream, f, now)
	brief := RouteBrief{FlagID: f.ID, HandoffID: handoff, Kind: f.Ask, Question: f.Question, Options: []RouteOption{}, Evidence: []RouteEvidencePart{}}
	for _, choice := range ask.Choices {
		brief.Options = append(brief.Options, RouteOption{ID: choice.ID, Label: choice.Label})
	}
	for _, part := range ask.Context {
		switch {
		case part.ID == "criteria" && slices.Contains(policy.Evidence, RouteEvidenceCriteria) && !part.Missing:
			brief.Evidence = append(brief.Evidence, RouteEvidencePart{ID: part.ID, Text: part.Text, Data: part.Data})
		case part.ID == "details" && slices.Contains(policy.Evidence, RouteEvidenceDetails) && !part.Missing:
			brief.Evidence = append(brief.Evidence, RouteEvidencePart{ID: part.ID, Text: part.Text})
		default:
			continue
		}
		if part.full != "" {
			full = append(full, part.ID+"\x00"+part.full)
		}
	}
	if slices.Contains(policy.Evidence, RouteEvidenceRefs) && len(ask.Refs) > 0 {
		brief.Evidence = append(brief.Evidence, RouteEvidencePart{ID: RouteEvidenceRefs, Refs: ask.Refs})
	}
	return brief, full
}

func (s *State) currentRoute(ctx context.Context, workstream, name string) (*StoredRoute, error) {
	ws := s.Workstreams[workstream]
	if ws == nil {
		return nil, errUnknown("workstream", workstream)
	}
	stored := ws.Routes[name]
	if stored == nil {
		return nil, errUnknown("router", name)
	}
	if stored.Paused {
		return nil, fail(CodeConflict, "router %s is paused", name)
	}
	if rev, ok := ctx.Value(loopRevisionKey{}).(loopRevision); ok && (rev.workstream != workstream || rev.name != name || rev.seq != stored.Revision) {
		return nil, fail(CodeConflict, "router definition is no longer current")
	}
	return stored, nil
}

func (spec RouteSpec) TimeoutDuration() time.Duration {
	d, _ := time.ParseDuration(spec.Timeout)
	return d
}

// RouteBatch returns the asks policy lets a stored router be handed and has not been handed at their current
// revision, oldest raise first, with the handoffs that outlived the router's timeout. It writes nothing.
func (e *Engine) RouteBatch(ctx context.Context, actor, workstream, name string, limit int) (RouteBatch, error) {
	if limit < 1 || limit > MaxRouteBatch*MaxRouteConcurrency {
		return RouteBatch{}, fail(CodeInvalid, "batch limit must be 1 to %d", MaxRouteBatch*MaxRouteConcurrency)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	stored, err := e.state.currentRoute(ctx, workstream, name)
	if err != nil {
		return RouteBatch{}, err
	}
	ws := e.state.Workstreams[workstream]
	if actor == "" || !canContribute(e.state, e.cfg, ws, actor) {
		return RouteBatch{}, fail(CodeForbidden, "%s may not be handed the asks of router %s; %s", actor, name, recommenderRoles)
	}
	now := e.clock()
	batch := RouteBatch{SchemaVersion: RouteSchemaVersion, Workstream: workstream, Router: name, AsOf: now.UTC(), TimeoutSeconds: int(stored.TimeoutDuration() / time.Second), Asks: []RouteBrief{}}
	policy := ws.RoutingSettings()
	var flags []*Flag
	for _, f := range e.state.Flags {
		if stream, _ := e.state.waitSubject(f.Subject); f.Routed != nil && f.Routed.Router == name && stream == workstream && !f.Closed && now.Sub(f.Routed.Since) > stored.TimeoutDuration() {
			batch.Expired = append(batch.Expired, RouteHandoffRef{FlagID: f.ID, HandoffID: f.Routed.HandoffID, Token: f.Routed.token})
		}
		if e.state.routeEligible(e.cfg, workstream, f, now) {
			flags = append(flags, f)
		}
	}
	slices.SortFunc(batch.Expired, func(a, b RouteHandoffRef) int { return strings.Compare(a.FlagID, b.FlagID) })
	slices.SortFunc(flags, func(a, b *Flag) int {
		if a.raisedBasis.seq != b.raisedBasis.seq {
			return int(a.raisedBasis.seq - b.raisedBasis.seq)
		}
		return strings.Compare(a.ID, b.ID)
	})
	// The index is built once for the whole batch, as the advisor batch does, so no ask walks the workstream again.
	var idx *advisorIndex
	if len(flags) > 0 {
		idx = e.state.advisorIndex(workstream)
	}
	for _, f := range flags {
		if len(batch.Asks) >= limit {
			break
		}
		token := routeToken(e.state, idx, workstream, f, policy, now)
		if f.Routed != nil || f.returnedAt(token) {
			continue
		}
		handoff := RouteHandoffID(workstream, name, f.ID, token)
		batch.Asks = append(batch.Asks, e.state.routeBrief(idx, workstream, f, policy, handoff, now))
		batch.Tokens = append(batch.Tokens, RouteHandoffRef{FlagID: f.ID, HandoffID: handoff, Token: token})
	}
	return batch, nil
}

// RouteHandoffResult says which asks of a handoff request were marked routed and which were no longer eligible.
type RouteHandoffResult struct {
	Routed  []string `json:"routed"`
	Skipped []string `json:"skipped"`
}

// HandOffRoute marks asks as handed to a stored router. An ask that is no longer eligible, or whose revision moved
// since the batch, is skipped. The ask stays the one open ask: no second ask is opened.
func (e *Engine) HandOffRoute(ctx context.Context, actor, workstream, name string, refs []RouteHandoffRef) (RouteHandoffResult, error) {
	var out RouteHandoffResult
	if _, scoped := ctx.Value(runGrantKey{}).(RunGrant); scoped {
		return out, fail(CodeForbidden, "a run token cannot hand an ask to a router")
	}
	_, err := e.execute(ctx, actor, "", func(d *decider) error {
		out = RouteHandoffResult{}
		if _, err := d.s.currentRoute(ctx, workstream, name); err != nil {
			return err
		}
		if actor == "" || !canContribute(d.s, d.cfg, d.s.Workstreams[workstream], actor) {
			return fail(CodeForbidden, "%s may not hand asks to router %s; %s", actor, name, recommenderRoles)
		}
		if len(refs) == 0 || len(refs) > MaxRouteBatch*MaxRouteConcurrency {
			return fail(CodeInvalid, "hand off 1 to %d asks", MaxRouteBatch*MaxRouteConcurrency)
		}
		idx := d.s.advisorIndex(workstream)
		policy := d.s.Workstreams[workstream].RoutingSettings()
		for _, ref := range refs {
			f := d.s.Flags[ref.FlagID]
			if f == nil || !d.s.routeEligible(d.cfg, workstream, f, d.now) || routeToken(d.s, idx, workstream, f, policy, d.now) != ref.Token ||
				RouteHandoffID(workstream, name, f.ID, ref.Token) != ref.HandoffID {
				out.Skipped = append(out.Skipped, ref.FlagID)
				continue
			}
			if f.Routed != nil || f.returnedAt(ref.Token) {
				out.Skipped = append(out.Skipped, ref.FlagID)
				continue
			}
			d.emit(EvAskRouted, askRouted{Workstream: workstream, Router: name, FlagID: f.ID, HandoffID: ref.HandoffID, Token: ref.Token})
			out.Routed = append(out.Routed, f.ID)
		}
		return nil
	})
	return out, err
}

// ReturnRoute returns a routed ask to its original owner: the router timed out, refused or printed unusable
// output, which retires the ask at its revision, or the host could not record a clean answer (interrupted), which
// does not. The ask's raise time, timeout and everything recorded on it are untouched, so its wait keeps counting.
func (e *Engine) ReturnRoute(ctx context.Context, actor, workstream, name string, ref RouteHandoffRef, reason string) (Result, error) {
	if _, scoped := ctx.Value(runGrantKey{}).(RunGrant); scoped {
		return Result{}, fail(CodeForbidden, "a run token cannot return a routed ask")
	}
	if !slices.Contains(routeReturnKind, reason) && !slices.Contains(hostReturnKind, reason) {
		return Result{}, fail(CodeInvalid, "reason must be one of %s", strings.Join(slices.Concat(routeReturnKind, hostReturnKind), ", "))
	}
	return e.execute(ctx, actor, "", func(d *decider) error {
		ws := d.s.Workstreams[workstream]
		if ws == nil || ws.Routes[name] == nil {
			return errUnknown("router", name)
		}
		if actor == "" || !canContribute(d.s, d.cfg, ws, actor) {
			return fail(CodeForbidden, "%s may not return asks of router %s; %s", actor, name, recommenderRoles)
		}
		f := d.s.Flags[ref.FlagID]
		if f == nil || f.Closed || f.Routed == nil || f.Routed.HandoffID != ref.HandoffID || f.Routed.Router != name {
			return nil
		}
		if stream, _ := d.s.waitSubject(f.Subject); stream != workstream {
			return nil
		}
		d.emit(EvAskRouteReturned, askRouteReturned{Workstream: workstream, Router: name, FlagID: f.ID, HandoffID: ref.HandoffID, Token: f.Routed.token, Reason: reason})
		return nil
	})
}

// RouteAnswer is a router's answer to one handed-off ask: who answered, whether that was a person or a policy, and
// how the router reports they were verified.
type RouteAnswer struct {
	FlagID       string `json:"flag_id"`
	HandoffID    string `json:"handoff_id"`
	Answer       string `json:"answer"`
	AnsweredBy   string `json:"answered_by"`
	Kind         string `json:"kind"`
	Verification string `json:"verification"`
}

func (a RouteAnswer) Check() error {
	if a.FlagID == "" || a.HandoffID == "" {
		return fail(CodeInvalid, "a routed answer names its ask and echoes its handoff id")
	}
	if !ValidActor(a.AnsweredBy) {
		return fail(CodeInvalid, "a routed answer names who answered")
	}
	if a.Kind != ResolvedByPerson && a.Kind != ResolvedByPolicy {
		return fail(CodeInvalid, "kind must be %s or %s", ResolvedByPerson, ResolvedByPolicy)
	}
	for _, text := range []string{a.Answer, a.Verification} {
		if !validDecisionText(text) || utf8.RuneCountInString(text) > MaxRouteTextRunes {
			return fail(CodeInvalid, "a routed answer and its verification are 1 to %d runes of text", MaxRouteTextRunes)
		}
	}
	return nil
}

// RouteOutcome is what a routed answer did: it settled the ask, or was refused for Refusal and recorded.
type RouteOutcome struct {
	Settled bool   `json:"settled"`
	Refusal string `json:"refusal,omitempty"`
}

// AnswerRouted settles a handed-off ask with a router's answer, only while the ask is still at the handed-off
// revision and the answerer is one the workstream's policy authorizes. The settle then takes the ordinary answer
// path, which still refuses an ask that must take its own command. A refusal is recorded on the ask and the ask
// stays open.
func (e *Engine) AnswerRouted(ctx context.Context, actor, requestID, workstream, name string, ans RouteAnswer) (RouteOutcome, error) {
	var out RouteOutcome
	if _, scoped := ctx.Value(runGrantKey{}).(RunGrant); scoped {
		return out, fail(CodeForbidden, "a run token cannot settle a routed ask")
	}
	if err := ans.Check(); err != nil {
		return out, err
	}
	_, err := e.execute(ctx, actor, requestID, func(d *decider) error {
		out = RouteOutcome{}
		if _, err := d.s.currentRoute(ctx, workstream, name); err != nil {
			return err
		}
		ws := d.s.Workstreams[workstream]
		if actor == "" || !canContribute(d.s, d.cfg, ws, actor) {
			return fail(CodeForbidden, "%s may not answer for router %s; %s", actor, name, recommenderRoles)
		}
		f := d.s.Flags[ans.FlagID]
		if f == nil {
			return errUnknown("flag", ans.FlagID)
		}
		if stream, _ := d.s.waitSubject(f.Subject); stream != workstream {
			return fail(CodeForbidden, "ask %s is not in router %s's workstream", f.ID, name)
		}
		if f.Closed {
			return fail(CodeConflict, "ask %s was decided (%s) before the routed answer arrived", f.ID, f.Outcome)
		}
		refuse := func(reason string) error {
			out.Refusal = reason
			d.emit(EvRouteAnswerRefused, routeAnswerRefused{Workstream: workstream, Router: name, FlagID: f.ID, HandoffID: ans.HandoffID, Reason: reason, Answerer: ans.AnsweredBy})
			return nil
		}
		policy := ws.RoutingSettings()
		switch {
		case d.s.routeRefusal(f) != "":
			return refuse(RouteRefusedExcluded)
		case f.Routed == nil || f.Routed.HandoffID != ans.HandoffID || f.Routed.Router != name:
			return refuse(RouteRefusedNotRouted)
		case routeToken(d.s, d.s.advisorIndex(workstream), workstream, f, policy, d.now) != f.Routed.token:
			return refuse(RouteRefusedStale)
		case policy.Mode != RoutingOn || !slices.Contains(policy.Answerers, ans.AnsweredBy) || d.s.effectiveAnswerer(f) != AnswererWorkstreamRole:
			return refuse(RouteRefusedUnauthorized)
		case !slices.Contains(policy.Kinds, string(f.Ask)):
			// routing.kinds was narrowed after the handoff, so a router may no longer settle this kind of ask.
			return refuse(RouteRefusedExcluded)
		}
		d.routed = &routedAnswerContext{RouteAnswer: ans, FlagID: f.ID}
		emitted := len(d.events)
		if err := d.resolveFlagWithLink(f, ans.Answer, "", ""); err != nil {
			d.routed = nil
			// The ordinary answer path refused the ask before writing anything. Recording that as a refusal retires
			// the handoff, so the ask goes back to its owner instead of being handed to the router every round.
			if code := CodeOf(err); len(d.events) == emitted && (code == CodeConflict || code == CodeForbidden || code == CodeInvalid) {
				return refuse(RouteRefusedExcluded)
			}
			return err
		}
		out.Settled = true
		return nil
	})
	return out, err
}

type routedAnswerContext struct {
	RouteAnswer
	FlagID string
}
