package flow

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"sync"
	"time"
)

type Store interface {
	Load(ctx context.Context) ([]Event, error)
	Append(ctx context.Context, events []Event) ([]Event, error)
}

type ErrorCode string

const (
	CodeUnauthenticated ErrorCode = "unauthenticated"
	CodeForbidden       ErrorCode = "forbidden"
	CodeInvalid         ErrorCode = "invalid"
	CodeNotFound        ErrorCode = "not_found"
	CodeConflict        ErrorCode = "conflict"
	CodeNoCapacity      ErrorCode = "no_capacity"
	CodeNoWork          ErrorCode = "no_work"
)

// Error is a refused command. Reason, when set, is a stable ReasonXxx value a caller can act on where Code alone does
// not tell refusals apart.
type Error struct {
	Code    ErrorCode `json:"code"`
	Message string    `json:"message"`
	Reason  string    `json:"reason,omitempty"`
}

// ReasonAdvisorReconfigured marks an attach refused because the advisor's definition changed after the batch was
// read, so the ask is offered to the changed advisor rather than advanced.
const ReasonAdvisorReconfigured = "advisor_reconfigured"

func (e *Error) Error() string { return string(e.Code) + ": " + e.Message }

func fail(code ErrorCode, format string, args ...any) error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...)}
}

func failReason(code ErrorCode, reason, format string, args ...any) error {
	return &Error{Code: code, Message: fmt.Sprintf(format, args...), Reason: reason}
}

func errUnknown(kind, id string) error {
	return fail(CodeNotFound, "unknown %s %q", kind, id)
}

func ReasonOf(err error) string {
	var fe *Error
	if errors.As(err, &fe) {
		return fe.Reason
	}
	return ""
}

func CodeOf(err error) ErrorCode {
	var fe *Error
	if errors.As(err, &fe) {
		return fe.Code
	}
	return ""
}

type Result struct {
	HousekeepingError error             `json:"-"`
	Dispatcher        *DispatcherChange `json:"dispatcher,omitempty"`
	Skill             *SkillBinding     `json:"skill,omitempty"`
	DroppedItems      []string          `json:"dropped_items,omitempty"`
	CriteriaRevision  *int64            `json:"criteria_revision,omitempty"`
	ProposalID        string            `json:"proposal_id,omitempty"`
	Events            []Event           `json:"events"`
	Duplicate         bool              `json:"duplicate,omitempty"`
	Notes             []string          `json:"notes,omitempty"`
	RunToken          string            `json:"run_token,omitempty"`
	// FlowFindingsHeldBack counts the held flow-health findings a per-round cap left for a later round.
	FlowFindingsHeldBack int `json:"flow_findings_held_back,omitempty"`
	// FlowFindingsUnworked keys the held flow-health findings left for a later round, by the cap or a recording error.
	FlowFindingsUnworked []string `json:"-"`
}

var errWorkstreamReplay = fail(CodeForbidden, "request ID belongs to workstream management")

func checkConditionReplay[Payload any](res Result, err error, actor, requestID string, eventTypes []string, match func(Payload) bool) (Result, error) {
	if errors.Is(err, errWorkstreamReplay) {
		return Result{}, fail(CodeConflict, "request ID %s was used for a different command", requestID)
	}
	if err != nil || !res.Duplicate {
		return res, err
	}
	if matchesCommandEvent(res.Events, actor, eventTypes, match) {
		return res, nil
	}
	return Result{}, fail(CodeConflict, "request ID %s was used for a different command", requestID)
}

func matchesCommandEvent[Payload any](events []Event, actor string, eventTypes []string, match func(Payload) bool) bool {
	for _, event := range events {
		var payload Payload
		if event.Actor == actor && slices.Contains(eventTypes, event.Type) && json.Unmarshal(event.Data, &payload) == nil && match(payload) {
			return true
		}
	}
	return false
}

func proposalPrecondition(it *Item, revision *int64) (int64, error) {
	if revision == nil {
		return 0, nil
	}
	if *revision <= 0 || it.ProposalRevision != *revision {
		return 0, fail(CodeConflict, "the plan for %s changed: revision %d, you confirmed %d", it.ID, it.ProposalRevision, *revision)
	}
	return *revision, nil
}

type Engine struct {
	mu          sync.Mutex
	cfg         Config
	store       Store
	clock       func() time.Time
	state       *State
	events      []Event
	transitions []Transition
	byID        map[string]int
	changed     chan struct{}
	// advisorWake holds, per stored advisor that asked, the channel AdvisorChanged returned.
	advisorWake map[advisorWakeKey]chan struct{}
	// advisorIndexes says, per workstream, the last recorded event that may have changed its advisor index, so a
	// batch scan keeps the index it built while only other workstreams change.
	advisorIndexes advisorIndexWatermarks
	// advisorScanStep, when set, runs after each ask a batch scan rebuilds, with the engine lock released.
	advisorScanStep func()

	uncertainSlackReceipt   *Event
	uncertainSlackApprovals map[string]bool
	// featureFlagsCalling holds the feature_flag actions whose provider call has started and not yet reported.
	featureFlagsCalling map[string]bool
}

func NewEngine(ctx context.Context, cfg Config, store Store, clock func() time.Time) (*Engine, error) {
	if cfg.WorkstreamCreation != "" && cfg.WorkstreamCreation != "anyone" && cfg.WorkstreamCreation != "operators" {
		return nil, fail(CodeInvalid, "workstream_creation must be anyone or operators")
	}
	defaults, err := cfg.WorkstreamDefaults.checked()
	if err != nil {
		return nil, err
	}
	if clock == nil {
		clock = time.Now
	}
	cfg.WorkstreamDefaults = defaults
	e := &Engine{cfg: cfg, store: store, clock: clock, state: NewState(), byID: map[string]int{}, changed: make(chan struct{})}
	*e.state.defaults = settingDefaults{WorkstreamDefaults: defaults, builtInLimits: cfg.Limits.Stages()}
	events, err := store.Load(ctx)
	if err != nil {
		return nil, fmt.Errorf("load events: %w", err)
	}
	for _, ev := range events {
		transitions, err := e.state.ApplyTransitions(ev)
		if err != nil {
			return nil, err
		}
		e.transitions = append(e.transitions, transitions...)
		e.record(ev)
	}
	if len(e.events) > 0 {
		e.advisorIndexes.trackedAfter = e.events[len(e.events)-1].Seq
	}
	return e, nil
}

func (e *Engine) Config() Config { return e.cfg }

func (e *Engine) Now() time.Time { return e.clock() }

func (e *Engine) LastSeq() int64 {
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.events) == 0 {
		return 0
	}
	return e.events[len(e.events)-1].Seq
}

func (e *Engine) record(ev Event) {
	e.byID[ev.ID] = len(e.events)
	e.events = append(e.events, ev)
}

// readTime is the time a read judges asks at: the engine's clock when the read begins, or, for an engine built
// without one, the time of the last recorded event.
func (e *Engine) readTime() time.Time {
	if e.clock == nil {
		return e.state.lastEvent.At
	}
	return e.clock()
}

func (e *Engine) View(fn func(s *State)) {
	e.mu.Lock()
	defer e.mu.Unlock()
	defer e.state.holdRead(e.readTime())()
	fn(e.state)
}

func (e *Engine) ViewSeq(fn func(seq int64, lastEventID string, s *State)) {
	e.mu.Lock()
	defer e.mu.Unlock()
	defer e.state.holdRead(e.readTime())()
	if len(e.events) == 0 {
		fn(0, "", e.state)
		return
	}
	tip := e.events[len(e.events)-1]
	fn(tip.Seq, tip.ID, e.state)
}

func (e *Engine) Changed() <-chan struct{} {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.changed
}

func (e *Engine) EventsAfter(seq int64, limit int) []Event {
	e.mu.Lock()
	defer e.mu.Unlock()
	start := sort.Search(len(e.events), func(i int) bool { return e.events[i].Seq > seq })
	end := len(e.events)
	if limit > 0 && limit < end-start {
		end = start + limit
	}
	if start == end {
		return nil
	}
	return slices.Clone(e.events[start:end])
}

type EventTail struct {
	Events    []Event
	Context   []Event
	Truncated bool
}

type eventRefs struct {
	RunID  string `json:"run_id"`
	FlagID string `json:"flag_id"`
}

// claimEvent reports whether a type opens a run, so a tail can place the events that name it.
func claimEvent(t string) bool {
	switch t {
	case EvSliceClaimed, EvPlanClaimed, EvReleaseClaimed, EvDeployClaimed, EvRefineClaimed:
		return true
	}
	return false
}

// EventsTail returns the last limit events, plus the earlier claim and flag_raised
// events for the runs and flags they name, so a reader can place the tail without the
// history before it.
func (e *Engine) EventsTail(limit int) EventTail {
	e.mu.Lock()
	defer e.mu.Unlock()
	start := max(len(e.events)-limit, 0)
	tail := EventTail{Events: slices.Clone(e.events[start:]), Truncated: start > 0}
	runs, flags := map[string]bool{}, map[string]bool{}
	if start > 0 {
		for _, ev := range tail.Events {
			var refs eventRefs
			if json.Unmarshal(ev.Data, &refs) != nil {
				continue
			}
			switch {
			case claimEvent(ev.Type):
				runs[refs.RunID] = false
			case ev.Type == EvFlagRaised:
				flags[refs.FlagID] = false
			}
			if _, seen := runs[refs.RunID]; refs.RunID != "" && !seen {
				runs[refs.RunID] = true
			}
			if _, seen := flags[refs.FlagID]; refs.FlagID != "" && !seen {
				flags[refs.FlagID] = true
			}
		}
		maps.DeleteFunc(runs, func(_ string, missing bool) bool { return !missing })
		maps.DeleteFunc(flags, func(_ string, missing bool) bool { return !missing })
	}
	for i := start - 1; i >= 0 && len(runs)+len(flags) > 0; i-- {
		ev := e.events[i]
		var refs eventRefs
		switch {
		case claimEvent(ev.Type):
			if json.Unmarshal(ev.Data, &refs) == nil && runs[refs.RunID] {
				delete(runs, refs.RunID)
				tail.Context = append(tail.Context, ev)
			}
		case ev.Type == EvFlagRaised:
			if json.Unmarshal(ev.Data, &refs) == nil && flags[refs.FlagID] {
				delete(flags, refs.FlagID)
				tail.Context = append(tail.Context, ev)
			}
		}
	}
	slices.Reverse(tail.Context)
	return tail
}

func (e *Engine) Tick(ctx context.Context) (Result, error) {
	return e.TickRequest(ctx, "")
}

func (e *Engine) TickRequest(ctx context.Context, requestID string) (Result, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := e.reconcileSlackReceipt(ctx); err != nil {
		return Result{}, err
	}
	if i, ok := e.requestStart(requestID); ok {
		for j := i; j < len(e.events) && e.events[j].ID == eventID(requestID, j-i); j++ {
			if e.events[j].Type == EvRepoRenamed {
				return Result{}, fail(CodeConflict, "request ID belongs to repository rename")
			}
			if e.events[j].Type == EvPersonSettingSet {
				return Result{}, fail(CodeConflict, "request ID belongs to a personal settings operation")
			}
			if ruleCommandEvent(e.events[j]) {
				return Result{}, errRuleReplay
			}
			if managementWorkstream(e.events[j]) != "" {
				return Result{}, fail(CodeForbidden, "request ID belongs to workstream management")
			}
		}
		requestID = ""
	}
	now := e.clock()
	result, err := e.tickLocked(ctx, now, requestID)
	if err == nil {
		if gcErr := e.collectSkillsLocked(ctx, now); gcErr != nil {
			result.HousekeepingError = gcErr
			result.Notes = append(result.Notes, "skill blob collection failed; will retry on the next explicit tick")
		}
	}
	return result, err
}

func (e *Engine) tickLocked(ctx context.Context, now time.Time, requestID string) (Result, error) {
	d := e.newDecider(now, "metronome", requestID)
	if requestID != "" {
		d.emit(EvTickRequestBound, struct{}{})
		d.requestID = ""
	}
	d.holdRelease = ctx.Value(instanceConfigKey{}) == true
	d.tick()
	result, err := e.commit(ctx, d)
	if err != nil {
		return result, err
	}
	if requestID != "" {
		result.Events = result.Events[1:]
	}
	satisfied, err := e.reconcileCriterionRefsLocked(ctx, now)
	if err != nil {
		result.Notes = append(result.Notes, fmt.Sprintf("criteria references will reconcile on the next tick: %v", err))
	}
	result.Events = append(result.Events, satisfied.Events...)
	reconciled, err := e.reconcileReleaseEvidenceLocked(ctx, now)
	if err != nil {
		result.Notes = append(result.Notes, fmt.Sprintf("release evidence asks will reconcile on the next tick: %v", err))
	}
	result.Events = append(result.Events, reconciled.Events...)
	reminders := e.newDecider(now, "metronome", "")
	if reminders.remindWaits(); len(reminders.events) > 0 {
		reminded, err := e.commit(ctx, reminders)
		if err != nil {
			result.Notes = append(result.Notes, fmt.Sprintf("wait reminders will retry on the next tick: %v", err))
		}
		result.Events = append(result.Events, reminded.Events...)
	}
	started, err := e.autoStartPlansLocked(ctx, now)
	result.Events = append(result.Events, started.Events...)
	result.Notes = append(result.Notes, started.Notes...)
	if err != nil {
		result.Notes = append(result.Notes, fmt.Sprintf("automatic plan start will retry on the next tick: %v", err))
	}
	return result, nil
}

func (e *Engine) execute(ctx context.Context, actor, requestID string, fn func(d *decider) error) (Result, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.executeLocked(ctx, actor, requestID, fn)
}

func (e *Engine) executeLocked(ctx context.Context, actor, requestID string, fn func(d *decider) error) (Result, error) {
	return e.executeScoped(ctx, actor, requestID, "", false, proposalOp{}, nil, fn)
}

type commandCheck struct {
	precheck   func(*State, string) error
	matchRetry func([]Event, string) bool
}

func (e *Engine) executeChecked(ctx context.Context, actor, requestID string, check commandCheck, fn func(d *decider) error) (Result, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.executeScoped(ctx, actor, requestID, "", false, proposalOp{}, &check, fn)
}

func (e *Engine) executeScoped(ctx context.Context, actor, requestID, managementWS string, creating bool, proposal proposalOp, check *commandCheck, fn func(d *decider) error) (Result, error) {
	if err := e.checkPermission(ctx, actor); err != nil {
		return Result{}, err
	}
	if check != nil && e.cfg.SignIn {
		if err := check.precheck(e.state, actor); CodeOf(err) == CodeForbidden {
			return Result{}, err
		}
	}
	if err := e.checkHandoffReplayPermission(ctx, actor, requestID); err != nil {
		return Result{}, err
	}
	if err := e.reconcileSlackReceipt(ctx); err != nil {
		return Result{}, err
	}
	now := e.clock()
	grant, scoped := ctx.Value(runGrantKey{}).(RunGrant)
	var lifetimeErr error
	if scoped {
		run := e.state.Runs[grant.RunID]
		if !matchesRunToken(run, grant.hash) {
			return Result{}, fail(CodeUnauthenticated, "invalid run token")
		}
		lifetimeErr = runTokenLifetimeError(run, now)
		actor = grant.Actor
	}
	if i, ok := e.requestStart(requestID); ok {
		renameOp := ctx.Value(repoRenameOpKey{}) == true
		priorRename := false
		for j := i; j < len(e.events) && e.events[j].ID == eventID(requestID, j-i); j++ {
			if e.events[j].Type == EvRepoRenamed {
				priorRename = true
			}
		}
		if renameOp != priorRename {
			if lifetimeErr != nil {
				return Result{}, lifetimeErr
			}
			return Result{}, fail(CodeConflict, "request ID belongs to a different operation")
		}
		for j := i; j < len(e.events) && e.events[j].ID == eventID(requestID, j-i); j++ {
			if e.events[j].Type == EvPersonSettingSet {
				if lifetimeErr != nil {
					return Result{}, lifetimeErr
				}
				return Result{}, fail(CodeConflict, "request ID belongs to a personal settings operation")
			}
			if ruleCommandEvent(e.events[j]) {
				if lifetimeErr != nil {
					return Result{}, lifetimeErr
				}
				return Result{}, errRuleReplay
			}
			if e.events[j].Type == EvTickRequestBound {
				if lifetimeErr != nil {
					return Result{}, lifetimeErr
				}
				return Result{}, fail(CodeForbidden, "request ID belongs to tick")
			}
		}
		if auth := AuthFrom(ctx); auth != nil && auth.Request != "" && !e.sessionReplay(i, requestID, actor, *auth) {
			return Result{}, fail(CodeConflict, "request ID %s was used for a different command or sign-in", requestID)
		}
		if scoped && !grant.ownsEvent(e.events[i]) {
			if lifetimeErr != nil {
				return Result{}, lifetimeErr
			}
			return Result{}, fail(CodeConflict, "request ID was already used outside this run credential")
		}
		proposalID, err := e.proposalReplay(ctx, actor, requestID, i, proposal)
		if err != nil {
			return Result{}, err
		}
		op, _ := ctx.Value(handoffOpKey{}).(string)
		priorOp := handoffOp(e.events[i])
		if op != priorOp || (op != "" && e.events[i].Actor != actor) {
			return Result{}, fail(CodeConflict, "request ID was already used by a different operation or handoff actor")
		}
		var prior []Event
		for j := i; j < len(e.events) && e.events[j].ID == eventID(requestID, j-i); j++ {
			ev := e.events[j]
			if (ev.Type == EvWorkstreamArchived || ev.Type == EvWorkstreamUnarchived) && ctx.Value(archiveOperationKey{}) != ev.Type {
				return Result{}, errWorkstreamReplay
			}
			if ws := managementWorkstream(ev); ws != "" &&
				(ws != managementWS || creating != (e.events[i].Type == EvWorkstreamCreated)) {
				return Result{}, errWorkstreamReplay
			}
			prior = append(prior, ev)
		}
		if !matchCollaboratorReplay(ctx, actor, e.events[i]) {
			return Result{}, fail(CodeConflict, "request ID was already used by a different operation or actor")
		}
		if !matchMemberReplay(ctx, actor, e.events[i]) {
			if ctx.Value(memberReplayKey{}) == nil {
				return Result{}, errWorkstreamReplay
			}
			return Result{}, fail(CodeConflict, "request ID was already used by a different operation or actor")
		}
		if check, ok := ctx.Value(handoffReplayKey{}).(handoffReplayCheck); ok && !check(prior) {
			return Result{}, fail(CodeConflict, "request ID was already used with different handoff arguments or candidates")
		}
		if check != nil && !check.matchRetry(prior, actor) {
			if err := check.precheck(e.state, actor); CodeOf(err) == CodeForbidden {
				return Result{}, err
			}
			return Result{}, fail(CodeConflict, "request ID %s was used for a different command", requestID)
		}
		return Result{Events: prior, Duplicate: true, ProposalID: proposalID, Dispatcher: dispatcherChangeFrom(prior)}, nil
	}
	if lifetimeErr != nil {
		return Result{}, lifetimeErr
	}
	if check != nil {
		if err := check.precheck(e.state, actor); err != nil {
			return Result{}, err
		}
	}
	if managementWS != "" {
		d := e.newDecider(now, actor, requestID)
		d.holdRelease = ctx.Value(instanceConfigKey{}) == true
		if err := d.decide(fn); err != nil {
			return Result{}, err
		}
		return e.commitThenAutoStart(ctx, d)
	}
	tickCtx := ctx
	if AuthFrom(ctx) != nil {
		tickCtx = context.WithValue(ctx, authContextKey{}, (*EventAuth)(nil))
	}
	if _, err := e.tickLocked(tickCtx, now, ""); err != nil {
		return Result{}, err
	}
	d := e.newDecider(now, actor, requestID)
	d.runGrant = grant
	d.holdRelease = ctx.Value(instanceConfigKey{}) == true
	d.response = recommendationResponseFrom(ctx)
	if err := d.decide(fn); err != nil {
		if d.invalidPlan != nil {
			return e.commitInvalidPlan(ctx, d, err)
		}
		return Result{}, err
	}
	if err := d.recommendationResponseOutcome(); err != nil {
		return Result{}, err
	}
	return e.commitThenAutoStart(ctx, d)
}

func (e *Engine) Seen(requestID string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	_, seen := e.requestStart(requestID)
	return seen
}

func (e *Engine) requestStart(requestID string) (int, bool) {
	if requestID == "" {
		return 0, false
	}
	i, ok := e.byID[eventID(requestID, 0)]
	return i, ok
}

type authContextKey struct{}

func (e *Engine) sessionReplay(start int, requestID, actor string, auth EventAuth) bool {
	matched := false
	for i := start; i < len(e.events) && e.events[i].ID == eventID(requestID, i-start); i++ {
		event := e.events[i]
		if event.Auth != nil {
			if *event.Auth != auth || event.Actor != actor {
				return false
			}
			matched = true
		}
	}
	return matched
}

func WithAuth(ctx context.Context, issuer, subject string) context.Context {
	return context.WithValue(ctx, authContextKey{}, &EventAuth{Issuer: issuer, Subject: subject})
}

func WithSessionAuth(ctx context.Context, issuer, subject, request string) context.Context {
	return context.WithValue(ctx, authContextKey{}, &EventAuth{Issuer: issuer, Subject: subject, Request: request})
}

func AuthFrom(ctx context.Context) *EventAuth {
	auth, _ := ctx.Value(authContextKey{}).(*EventAuth)
	return auth
}

func VerifiedAuth(ctx context.Context) *EventAuth {
	auth := AuthFrom(ctx)
	if _, scoped := ctx.Value(runGrantKey{}).(RunGrant); scoped || auth == nil || auth.RunToken != "" || auth.Machine != "" || auth.Issuer == "" || auth.Subject == "" {
		return nil
	}
	return auth
}

func (e *Engine) commit(ctx context.Context, d *decider) (Result, error) {
	if e.uncertainSlackReceipt != nil {
		return Result{}, fail(CodeConflict, "unresolved Slack receipt before commit")
	}
	d.stopDroppedFeatureFlags(e.featureFlagsCalling)
	d.queueFeatureFlags()
	d.awaitRolloutExposure()
	d.holdInvalidPlans()
	d.protectPendingClosures()
	if len(d.events) == 0 {
		if !d.promotingDispatcher {
			if err := e.promoteDispatchers(ctx); err != nil {
				return Result{}, err
			}
		}
		return Result{Events: []Event{}, Notes: d.notes, CriteriaRevision: d.criteriaRevision, Dispatcher: d.dispatcherChange}, nil
	}
	if auth := AuthFrom(ctx); auth != nil {
		for i := range d.events {
			if !d.gateEvents[i] {
				d.events[i].Auth = auth
			}
		}
	}
	stored, err := e.store.Append(ctx, d.events)
	if err != nil {
		return Result{}, fmt.Errorf("append events: %w", err)
	}
	if err := e.projectAppend(stored); err != nil {
		return Result{}, err
	}
	if !d.promotingDispatcher {
		if err := e.promoteDispatchers(ctx); err != nil {
			d.note("pending dispatcher promotion will retry: %v", err)
		}
	}
	return Result{Events: stored, Notes: d.notes, CriteriaRevision: d.criteriaRevision, RunToken: d.runToken, ProposalID: d.proposalID, Dispatcher: d.dispatcherChange}, nil
}

func (e *Engine) projectAppend(stored []Event) error {
	for _, ev := range stored {
		scope := e.state.advisorIndexScopeOf(ev)
		transitions, err := e.state.ApplyTransitions(ev)
		if err != nil {
			return err
		}
		e.transitions = append(e.transitions, transitions...)
		e.record(ev)
		e.advisorIndexes.note(ev, scope.after(e.state, ev))
		e.wakeAdvisors(ev)
	}
	if len(stored) != 0 {
		close(e.changed)
		e.changed = make(chan struct{})
	}
	return nil
}

// decide runs fn, judging every ask at the decider's now and reusing each workstream's advisor index while it runs.
func (d *decider) decide(fn func(d *decider) error) error {
	defer d.s.holdRead(d.now)()
	return fn(d)
}

func (e *Engine) newDecider(now time.Time, actor, requestID string) *decider {
	return &decider{s: e.state, cfg: e.cfg, now: now, actor: actor, requestID: requestID}
}

func eventID(requestID string, i int) string {
	return fmt.Sprintf("%s/%d", requestID, i)
}

func randomID() string {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

type decider struct {
	askDecision         string
	response            *recommendationResponseFor
	responseLinked      bool
	responseErr         error
	dispatcherChange    *DispatcherChange
	boundSkill          *SkillPin
	promotingDispatcher bool
	criteriaRevision    *int64
	slackDecision       *SlackDecisionAudit
	holdRelease         bool
	heldReleaseSlots    map[string]bool
	s                   *State
	cfg                 Config
	now                 time.Time
	actor               string
	requestID           string
	events              []Event
	notes               []string
	newItems            int
	newRuns             int
	newFlags            int
	newReleases         int
	rolloutTaken        map[string]int
	rolloutSlotTaken    map[string]bool
	releaseSlotTaken    map[string]bool
	proposedReleases    map[string]*ReleaseChoice
	planFeatureFlags    map[string]*FeatureFlagDeclaration
	featureFlagRecords  map[string]FeatureFlagDeclaration
	releaseFinished     map[string]bool
	runToken            string
	runGrant            RunGrant
	proposalID          string
	invalidPlan         *planRefused

	closedFlags    map[string]bool
	gateEvents     map[int]bool
	endedAutoHolds map[string]bool
}

func (d *decider) note(format string, args ...any) {
	d.notes = append(d.notes, fmt.Sprintf(format, args...))
}

func (d *decider) emit(typ string, payload any) {
	if resolved, ok := payload.(flagResolved); ok && typ == EvFlagResolved {
		payload = d.linkRecommendation(resolved)
	}
	if ref, ok := payload.(flagRef); ok && typ == EvFlagTimedOut {
		payload = d.linkTimedOutRecommendation(ref)
	}
	data, err := json.Marshal(payload)
	if err != nil {
		panic(err)
	}
	id := randomID()
	if d.requestID != "" {
		id = eventID(d.requestID, len(d.events))
	}
	d.events = append(d.events, Event{ID: id, Type: typ, At: d.now, Actor: d.actor, Data: data})
}

func (d *decider) nextItemID() string {
	d.newItems++
	return fmt.Sprintf("I%d", len(d.s.Items)+d.newItems)
}

func (d *decider) nextRunID() string {
	d.newRuns++
	return fmt.Sprintf("R%d", len(d.s.Runs)+d.newRuns)
}

func (d *decider) nextFlagID() string {
	d.newFlags++
	return fmt.Sprintf("F%d", len(d.s.Flags)+d.newFlags)
}
