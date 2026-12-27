package flow

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	EvAdvisorSet      = "workstream_advisor_set"
	EvAdvisorRemoved  = "workstream_advisor_removed"
	EvAdvisorPaused   = "workstream_advisor_paused"
	EvAdvisorResumed  = "workstream_advisor_resumed"
	EvAdvisorAdvanced = "advisor_advanced"
	// EvAdvisorDispatched records the asks the host handed a command run as it starts the run, and EvAdvisorFinished
	// the asks of a run that returned a reply the host accepted. Neither moves the retry cursor (EvAdvisorAdvanced);
	// they let a resolution tell an ask never sent from one still in flight and one the advisor finished without a
	// recommendation for.
	EvAdvisorDispatched = "advisor_dispatched"
	EvAdvisorFinished   = "advisor_finished"

	// RecommendationNoneInTime records on a resolution that the workstream had a stored advisor but the ask was
	// decided, or timed out, with no current recommendation. It is never counted as agreement or disagreement.
	RecommendationNoneInTime = "no_recommendation_in_time"

	// Why an ask closed with no current recommendation, recorded beside RecommendationNoneInTime.
	AdvisorMissingNeverSent = "never_sent"
	AdvisorMissingInFlight  = "in_flight"
	AdvisorMissingFinished  = "finished_without_recommendation"
	AdvisorMissingStale     = "stale"

	AdvisorSchemaVersion = 1

	DefaultAdvisorEvery       = "1m"
	DefaultAdvisorBatch       = 10
	DefaultAdvisorConcurrency = 1
	DefaultAdvisorTimeout     = "2m"
	DefaultAdvisorMaxFailures = 5

	MaxAdvisorBatch        = 50
	MaxAdvisorConcurrency  = 4
	MinAdvisorTimeout      = time.Second
	MaxAdvisorTimeout      = 30 * time.Minute
	MaxAdvisorMaxFailures  = 20
	MinAdvisorRecheck      = time.Minute
	MaxAdvisorRecheck      = 7 * 24 * time.Hour
	MaxAdvisorReplyBytes   = 1 << 20
	MaxAdvisorPartBytes    = 8192
	MaxAdvisorTokenBytes   = 64
	maxAdvisorAdvanceBatch = MaxAdvisorBatch * MaxAdvisorConcurrency
)

// AdvisorSpec is a stored advisor: a command the operator registered with kind advise, run off the ask path on
// open asks raised for a person, whose printed recommendations the host attaches.
type AdvisorSpec struct {
	SourceSpec
	Batch       int    `json:"batch"`
	Concurrency int    `json:"concurrency"`
	Timeout     string `json:"timeout"`
	MaxFailures int    `json:"max_failures"`
	Recheck     string `json:"recheck,omitempty"`
}

func DefaultAdvisorSpec() AdvisorSpec {
	return AdvisorSpec{SourceSpec: SourceSpec{Every: DefaultAdvisorEvery}, Batch: DefaultAdvisorBatch, Concurrency: DefaultAdvisorConcurrency,
		Timeout: DefaultAdvisorTimeout, MaxFailures: DefaultAdvisorMaxFailures}
}

// TimeoutDuration is the per-run deadline; a stored spec has already been validated.
func (s AdvisorSpec) TimeoutDuration() time.Duration {
	d, _ := time.ParseDuration(s.Timeout)
	return d
}

func (s AdvisorSpec) RecheckDuration() time.Duration {
	d, _ := time.ParseDuration(s.Recheck)
	return d
}

type AdvisorPatch struct {
	SourcePatch
	Batch       *int    `json:"batch,omitempty"`
	Concurrency *int    `json:"concurrency,omitempty"`
	Timeout     *string `json:"timeout,omitempty"`
	MaxFailures *int    `json:"max_failures,omitempty"`
	Recheck     *string `json:"recheck,omitempty"`
}

func (p AdvisorPatch) Apply(spec *AdvisorSpec) {
	p.SourcePatch.apply(&spec.SourceSpec)
	assign(&spec.Batch, p.Batch)
	assign(&spec.Concurrency, p.Concurrency)
	assign(&spec.Timeout, p.Timeout)
	assign(&spec.MaxFailures, p.MaxFailures)
	assign(&spec.Recheck, p.Recheck)
}

// Validate checks the advisor's bounds; the registered command and its params are checked against the instance file
// separately.
func (s AdvisorSpec) Validate() error {
	if s.Batch < 1 || s.Batch > MaxAdvisorBatch {
		return fail(CodeInvalid, "batch must be 1 to %d", MaxAdvisorBatch)
	}
	if s.Concurrency < 1 || s.Concurrency > MaxAdvisorConcurrency {
		return fail(CodeInvalid, "concurrency must be 1 to %d", MaxAdvisorConcurrency)
	}
	if timeout, err := time.ParseDuration(s.Timeout); err != nil || timeout < MinAdvisorTimeout || timeout > MaxAdvisorTimeout {
		return fail(CodeInvalid, "timeout must be a duration from %s to %s", MinAdvisorTimeout, MaxAdvisorTimeout)
	}
	if s.MaxFailures < 1 || s.MaxFailures > MaxAdvisorMaxFailures {
		return fail(CodeInvalid, "max_failures must be 1 to %d", MaxAdvisorMaxFailures)
	}
	if s.Recheck != "" {
		if recheck, err := time.ParseDuration(s.Recheck); err != nil || recheck < MinAdvisorRecheck || recheck > MaxAdvisorRecheck {
			return fail(CodeInvalid, "recheck must be empty or a duration from %s to %s", MinAdvisorRecheck, MaxAdvisorRecheck)
		}
	}
	if s.Watch != nil {
		return fail(CodeInvalid, "only a source can be a watcher")
	}
	return nil
}

func sameAdvisor(a, b AdvisorSpec) bool {
	return sameSource(a.SourceSpec, b.SourceSpec) && a.Batch == b.Batch && a.Concurrency == b.Concurrency && a.Timeout == b.Timeout &&
		a.MaxFailures == b.MaxFailures && a.Recheck == b.Recheck
}

type StoredAdvisor struct {
	AdvisorSpec
	Revision int64 `json:"revision"`
	// CursorRevision is the sequence of the event that last reset the advisor's delivery cursor: a new or changed
	// definition. Resume bumps Revision to restart the host loop but leaves the cursor, and so this, alone. It is
	// what AdvisorRequestID keys on, so a delivery attached before a resume replays after it.
	CursorRevision int64 `json:"cursor_revision"`
	Paused         bool  `json:"paused"`
}

type advisorSet struct {
	Workstream string `json:"workstream"`
	AdvisorSpec
}

// AdvisorDelivered names one ask, at the revision token it was offered with, that an advisor run has been handed.
type AdvisorDelivered struct {
	FlagID string `json:"flag_id"`
	Token  string `json:"token"`
}

type advisorAdvanced struct {
	Workstream string             `json:"workstream"`
	Name       string             `json:"name"`
	Asks       []AdvisorDelivered `json:"asks"`
}

// advisorMark is the advisor cursor for one ask: the token last handed to the command, when, and how many times
// each token has been handed over, so a token the ask returns to keeps counting. A mark with no token is an ask
// dispatched but not yet advanced, or one the advisor was handed before its definition last changed: it is offered
// again, and still counts as handed over. finished, kept apart from the cursor, is whether the latest run the ask was
// dispatched to has finished: false while a run is still going (or failed and the ask waits to be offered again),
// true once a run returned an accepted reply or the ask was advanced.
type advisorMark struct {
	token      string
	at         time.Time
	deliveries map[string]int
	finished   bool
}

func (s *State) applyAdvisor(ev Event, ws *Workstream, ref loopRef) error {
	switch ev.Type {
	case EvAdvisorSet:
		var p advisorSet
		if err := json.Unmarshal(ev.Data, &p); err != nil {
			return err
		}
		if ws.Advisors == nil {
			ws.Advisors = map[string]*StoredAdvisor{}
		}
		prior := ws.Advisors[p.Name]
		// A new or changed definition offers every open ask again: each ask's cursor resets, so its token is offered
		// as a first delivery, but the ask stays recorded as handed over, so advisorMissing does not report an ask the
		// advisor was handed as never_sent.
		for id, mark := range ws.advisorSent[p.Name] {
			ws.advisorSent[p.Name][id] = advisorMark{finished: mark.finished}
		}
		ws.Advisors[p.Name] = &StoredAdvisor{AdvisorSpec: p.AdvisorSpec, Revision: ev.Seq, CursorRevision: ev.Seq, Paused: prior != nil && prior.Paused}
	case EvAdvisorRemoved:
		delete(ws.Advisors, ref.Name)
		delete(ws.advisorSent, ref.Name)
	case EvAdvisorPaused, EvAdvisorResumed:
		prior := ws.Advisors[ref.Name]
		if prior == nil {
			return errUnknown("advisor", ref.Name)
		}
		next := *prior
		next.Paused = ev.Type == EvAdvisorPaused
		if ev.Type == EvAdvisorResumed {
			// Resume always restarts the host loop, including one stopped after repeated failures.
			next.Revision = ev.Seq
		}
		ws.Advisors[ref.Name] = &next
	}
	return nil
}

func (s *State) applyAdvisorAdvanced(e Event) error {
	var p advisorAdvanced
	if err := json.Unmarshal(e.Data, &p); err != nil {
		return err
	}
	ws := s.Workstreams[p.Workstream]
	if ws == nil {
		return errUnknown("workstream", p.Workstream)
	}
	if ws.Advisors[p.Name] == nil {
		return errUnknown("advisor", p.Name)
	}
	if ws.advisorSent == nil {
		ws.advisorSent = map[string]map[string]advisorMark{}
	}
	marks := ws.advisorSent[p.Name]
	if marks == nil {
		marks = map[string]advisorMark{}
		ws.advisorSent[p.Name] = marks
	}
	for _, ask := range p.Asks {
		mark := marks[ask.FlagID]
		switch e.Type {
		case EvAdvisorDispatched:
			mark.finished = false
		case EvAdvisorFinished:
			mark.finished = true
		default:
			if mark.deliveries == nil {
				mark.deliveries = map[string]int{}
			}
			mark.deliveries[ask.Token]++
			mark.token, mark.at, mark.finished = ask.Token, e.At, true
		}
		marks[ask.FlagID] = mark
	}
	// Only open asks can be offered again, so the cursor forgets closed ones.
	for id := range marks {
		if f := s.Flags[id]; f == nil || f.Closed {
			delete(marks, id)
		}
	}
	return nil
}

func (e *Engine) AddAdvisor(ctx context.Context, actor, requestID, ws string, spec AdvisorSpec) (Result, error) {
	return e.manage(ctx, actor, requestID, ws, func(d *decider, state *Workstream) error {
		if storedLoopExists(state, spec.Name) {
			return fail(CodeConflict, "a stored loop with this name already exists")
		}
		if spec.Every == "" {
			spec.Every = DefaultAdvisorEvery
		}
		return d.saveAdvisor(ws, state, spec, nil)
	})
}

func (e *Engine) SetAdvisor(ctx context.Context, actor, requestID, ws, name string, patch AdvisorPatch) (Result, error) {
	return e.manage(ctx, actor, requestID, ws, func(d *decider, state *Workstream) error {
		old := state.Advisors[name]
		if old == nil {
			return errUnknown("advisor", name)
		}
		spec := old.AdvisorSpec
		spec.Params = maps.Clone(spec.Params)
		patch.Apply(&spec)
		return d.saveAdvisor(ws, state, spec, old)
	})
}

func (d *decider) saveAdvisor(ws string, state *Workstream, spec AdvisorSpec, old *StoredAdvisor) error {
	if mode := state.RecommendationSettings().Mode; mode == RecommendationOff {
		return fail(CodeConflict, "workstream %s has recommendation.mode off, so it takes no advisor; an owner or operator can set recommendation.mode to record or show first", ws)
	}
	if err := spec.Validate(); err != nil {
		return err
	}
	if err := d.validateLoop(ws, "advise", &spec.SourceSpec); err != nil {
		return err
	}
	if old != nil && sameAdvisor(old.AdvisorSpec, spec) {
		return nil
	}
	d.emit(EvAdvisorSet, advisorSet{Workstream: ws, AdvisorSpec: spec})
	return nil
}

func (e *Engine) RemoveAdvisor(ctx context.Context, actor, requestID, ws, name string) (Result, error) {
	return e.manage(ctx, actor, requestID, ws, func(d *decider, state *Workstream) error {
		if state.Advisors[name] == nil {
			return errUnknown("advisor", name)
		}
		d.emit(EvAdvisorRemoved, loopRef{Workstream: ws, Name: name})
		return nil
	})
}

func (e *Engine) PauseAdvisor(ctx context.Context, actor, requestID, ws, name string) (Result, error) {
	return e.manage(ctx, actor, requestID, ws, func(d *decider, state *Workstream) error {
		stored := state.Advisors[name]
		if stored == nil {
			return errUnknown("advisor", name)
		}
		if !stored.Paused {
			d.emit(EvAdvisorPaused, loopRef{Workstream: ws, Name: name})
		}
		return nil
	})
}

// ResumeAdvisor resumes a paused advisor. On a running advisor it restarts the host loop, which is how a loop
// stopped after repeated failures is started again.
func (e *Engine) ResumeAdvisor(ctx context.Context, actor, requestID, ws, name string) (Result, error) {
	return e.manage(ctx, actor, requestID, ws, func(d *decider, state *Workstream) error {
		if state.Advisors[name] == nil {
			return errUnknown("advisor", name)
		}
		d.emit(EvAdvisorResumed, loopRef{Workstream: ws, Name: name})
		return nil
	})
}

func (s *State) currentAdvisor(ctx context.Context, workstream, name string) (*StoredAdvisor, error) {
	ws := s.Workstreams[workstream]
	if ws == nil {
		return nil, errUnknown("workstream", workstream)
	}
	stored := ws.Advisors[name]
	if stored == nil {
		return nil, errUnknown("advisor", name)
	}
	if stored.Paused {
		return nil, fail(CodeConflict, "advisor %s is paused", name)
	}
	if rev, ok := ctx.Value(loopRevisionKey{}).(loopRevision); ok && (rev.workstream != workstream || rev.name != name || rev.seq != stored.Revision) {
		return nil, fail(CodeConflict, "advisor definition is no longer current")
	}
	return stored, nil
}

// AdvisorChoice is one fixed choice an ask offers.
type AdvisorChoice struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// The ids of the context part that carries what an approval ask decides: the proposed plan's slices, or an
// amendment to an approved plan. An ask has at most one of them.
const (
	AdvisorPartProposal  = "proposal"
	AdvisorPartAmendment = "amendment"
)

// The proposal_kind of an approval ask: whether it decides a proposed plan or an amendment to an approved plan. It is
// a field of the ask itself, so it survives a cut of the proposal or amendment part.
const (
	AdvisorProposalPlan      = "plan"
	AdvisorProposalAmendment = "amendment"
)

// AdvisorPart is one labelled piece of an ask's context. Missing marks a part the ask has nothing for; Truncated
// marks one cut to the part limit, which carries the start of its content as Text (for a data part, the start of
// its JSON encoding).
type AdvisorPart struct {
	ID        string          `json:"id"`
	Label     string          `json:"label"`
	Text      string          `json:"text,omitempty"`
	Data      json.RawMessage `json:"data,omitempty"`
	Missing   bool            `json:"missing,omitempty"`
	Truncated bool            `json:"truncated,omitempty"`
	// full digests the whole content of a truncated part, so the ask's token changes on an edit past the cut too.
	full string
}

// AdvisorRelated is one item the ask's subject depends on. Ref is the reference the dependency was declared with.
// ItemID, Status and, for an item of the same workstream, Title are set when the reference resolves to a Metronome
// item; an unresolved dependency has no ItemID and carries its Ref and the Reason it is unresolved. Reason also says
// why a resolved dependency does not hold the subject back the usual way (dropped, left the source, in another
// workstream, claimed in the source or held by a feature flag run).
type AdvisorRelated struct {
	ItemID   string     `json:"item_id,omitempty"`
	Ref      string     `json:"ref,omitempty"`
	Title    string     `json:"title,omitempty"`
	Status   ItemStatus `json:"status,omitempty"`
	Reason   string     `json:"reason,omitempty"`
	Relation string     `json:"relation"`
}

type AdvisorRef struct {
	Kind     string `json:"kind"`
	Ref      string `json:"ref,omitempty"`
	Repo     string `json:"repo,omitempty"`
	Number   int    `json:"number,omitempty"`
	HeadSHA  string `json:"head_sha,omitempty"`
	MergeSHA string `json:"merge_sha,omitempty"`
	State    string `json:"state,omitempty"`
	Line     string `json:"line,omitempty"`
}

// AdvisorAsk is one open ask in an advisor batch. Choices is always present: an empty list is a free-text ask.
type AdvisorAsk struct {
	FlagID            string           `json:"flag_id"`
	Token             string           `json:"token"`
	Delivery          int              `json:"delivery"`
	Recheck           bool             `json:"recheck,omitempty"`
	Kind              AskType          `json:"kind"`
	Subject           Subject          `json:"subject"`
	ItemID            string           `json:"item_id"`
	SliceID           string           `json:"slice_id,omitempty"`
	Question          string           `json:"question"`
	Choices           []AdvisorChoice  `json:"choices"`
	Owner             string           `json:"owner"`
	OwnerSeq          int64            `json:"owner_seq,omitempty"`
	RaisedSeq         int64            `json:"raised_seq"`
	RaisedAt          time.Time        `json:"raised_at"`
	CriteriaRevision  int64            `json:"criteria_revision"`
	CriteriaRevisedAt time.Time        `json:"criteria_revised_at,omitzero"`
	ProposalSeq       int64            `json:"proposal_seq,omitempty"`
	ProposalAt        time.Time        `json:"proposal_at,omitzero"`
	ProposalKind      string           `json:"proposal_kind,omitempty"`
	Context           []AdvisorPart    `json:"context"`
	Related           []AdvisorRelated `json:"related"`
	Refs              []AdvisorRef     `json:"refs"`
}

// AdvisorReplyLimits are the bounds the host enforces on the reply, so a command can fit them instead of being
// dropped.
type AdvisorReplyLimits struct {
	MaxReplyBytes       int `json:"max_reply_bytes"`
	MaxReasonRunes      int `json:"max_reason_runes"`
	MaxAnswerRunes      int `json:"max_answer_runes"`
	MaxMissingFacts     int `json:"max_missing_facts"`
	MaxMissingFactRunes int `json:"max_missing_fact_runes"`
	MaxIntegrityBytes   int `json:"max_integrity_bytes"`
	DeadlineSeconds     int `json:"deadline_seconds"`
}

// AdvisorBatch is what the host writes to an advisor command's stdin.
type AdvisorBatch struct {
	SchemaVersion int                `json:"schema_version"`
	Workstream    string             `json:"workstream"`
	Advisor       string             `json:"advisor"`
	AsOf          time.Time          `json:"as_of"`
	AsOfSeq       int64              `json:"as_of_seq"`
	Limits        AdvisorReplyLimits `json:"limits"`
	Asks          []AdvisorAsk       `json:"asks"`
}

// AdvisorConfidences are the confidence categories a reply may carry.
var AdvisorConfidences = []string{"high", "medium", "low"}

// AdvisorOwnerID is the opaque, stable id an advisor batch gives an ask's owner in place of their identity. It is a
// SHA-256 over a fixed prefix, the workstream and the owner, so it is stable across runs and the host can tell an
// owner change from the id alone. It is pseudonymous, not anonymous and not secret: the digest is unkeyed, so anyone
// who can guess the owner can recompute it and confirm the guess.
func AdvisorOwnerID(workstream, owner string) string {
	sum := sha256.Sum256([]byte("metronome advisor owner\x00" + workstream + "\x00" + owner))
	return "o_" + hex.EncodeToString(sum[:12])
}

// advisorEligible reports whether an ask is one a stored advisor in workstream is offered: open, raised for a
// person, on an item or slice of that workstream.
func (s *State) advisorEligible(workstream string, f *Flag, now time.Time) bool {
	if f == nil || f.Closed || f.Owner == "" || f.answerTimedOut(now) {
		return false
	}
	if stream, _ := s.waitSubject(f.Subject); stream != workstream {
		return false
	}
	_, _, err := s.recommendationRevisions(f)
	return err == nil
}

var advisorChoiceLabels = map[string]string{
	RecommendationApprove:  "Approve the plan",
	RecommendationSendBack: "Send the plan back",
}

func advisorChoiceLabel(id string) string {
	if label := advisorChoiceLabels[id]; label != "" {
		return label
	}
	label := strings.NewReplacer("-", " ", "_", " ").Replace(id)
	if label == "" {
		return id
	}
	return strings.ToUpper(label[:1]) + label[1:]
}

func advisorTextPart(id, label, text string) AdvisorPart {
	part := AdvisorPart{ID: id, Label: label}
	if strings.TrimSpace(text) == "" {
		part.Missing = true
		return part
	}
	part.truncate(text)
	return part
}

// truncate sets the part's text, cut to the part limit on a rune boundary when it is longer.
func (part *AdvisorPart) truncate(text string) {
	if len(text) > MaxAdvisorPartBytes {
		sum := sha256.Sum256([]byte(text))
		part.full = hex.EncodeToString(sum[:])
		cut := MaxAdvisorPartBytes
		for cut > 0 && !utf8.RuneStart(text[cut]) {
			cut--
		}
		text, part.Truncated = text[:cut], true
	}
	part.Text = text
}

func advisorDataPart(id, label string, value any, present bool) AdvisorPart {
	part := AdvisorPart{ID: id, Label: label}
	if !present {
		part.Missing = true
		return part
	}
	data, err := json.Marshal(value)
	if err != nil {
		part.Missing = true
		return part
	}
	if len(data) > MaxAdvisorPartBytes {
		// A cut JSON value is not valid JSON, so an oversized data part carries the start of its encoding as text.
		part.truncate(string(data))
		return part
	}
	part.Data = data
	return part
}

type advisorItemPart struct {
	ID     string     `json:"id"`
	Ref    string     `json:"ref,omitempty"`
	Title  string     `json:"title"`
	Intent string     `json:"intent,omitempty"`
	Status ItemStatus `json:"status"`
	Tier   int        `json:"tier"`
	Labels []string   `json:"labels,omitempty"`
}

type advisorSlicePart struct {
	ID        string   `json:"id"`
	Title     string   `json:"title"`
	Repo      string   `json:"repo"`
	Status    string   `json:"status"`
	Criteria  []string `json:"criteria,omitempty"`
	Approvers int      `json:"approvers"`
	Notes     string   `json:"notes,omitempty"`
}

type advisorSendBack struct {
	Revision int64     `json:"revision,omitempty"`
	Kind     string    `json:"kind"`
	Reason   string    `json:"reason"`
	At       time.Time `json:"at"`
}

type advisorProposalSlice struct {
	Title     string   `json:"title"`
	Repo      string   `json:"repo"`
	Criteria  []string `json:"criteria"`
	Approvers int      `json:"approvers"`
	Notes     string   `json:"notes,omitempty"`
	After     []int    `json:"after,omitempty"`
	Release   bool     `json:"release,omitempty"`
}

// advisorAmendment is the amendment part of an amend approval ask: the slice positions the amendment replaces, the
// decision answers that changed, the replacement slices and the reason an earlier round of it was sent back, if any.
type advisorAmendment struct {
	Affected []int                  `json:"affected,omitempty"`
	Changes  []DecisionChange       `json:"changes,omitempty"`
	Patch    []advisorProposalSlice `json:"patch,omitempty"`
	Reason   string                 `json:"reason,omitempty"`
}

func advisorProposalSlices(specs []SliceSpec) []advisorProposalSlice {
	var planned []advisorProposalSlice
	for _, spec := range specs {
		// Criteria is always an array, never null, so an adapter need not tell a missing list from an empty one.
		planned = append(planned, advisorProposalSlice{Title: spec.Title, Repo: spec.Repo, Criteria: append([]string{}, spec.Criteria...), Approvers: len(spec.Approvers), Notes: spec.Notes, After: spec.After, Release: spec.Release})
	}
	return planned
}

type advisorWait struct {
	Reason    string    `json:"reason"`
	Since     time.Time `json:"since"`
	RevisitAt time.Time `json:"revisit_at,omitzero"`
}

// The ids of the parts that carry an ask's active recorded waits: the wait on the item, and for a slice ask the wait
// on the slice itself.
const (
	AdvisorPartWait      = "wait"
	AdvisorPartSliceWait = "slice_wait"
)

// advisorWaitPart is a recorded wait while it is active at now, and missing from exactly its revisit time on.
func advisorWaitPart(id, label string, wait *IntentionalWait, now time.Time) AdvisorPart {
	if !wait.ActiveAt(now) {
		return advisorDataPart(id, label, nil, false)
	}
	return advisorDataPart(id, label, advisorWait{Reason: wait.Reason, Since: wait.At, RevisitAt: wait.RevisitAt}, true)
}

// advisorRelated is the batch entry for one dependency. A reason that names a person or another workstream is
// replaced by a neutral one, as the batch carries no identities and no other workstream's names.
func (s *State) advisorRelated(workstream string, dep ItemDependency) AdvisorRelated {
	related := AdvisorRelated{ItemID: dep.ItemID, Ref: dep.Ref, Status: dep.Status, Reason: dep.Reason, Relation: "depends_on"}
	other := s.Items[dep.ItemID]
	switch {
	case other == nil:
	case other.Workstream != workstream:
		related.Reason = "in another workstream"
	default:
		related.Title = other.Title
		if other.Status == ItemShelved && other.ShelvedReason != "missing" {
			related.Reason = "claimed in the source"
		}
	}
	return related
}

// advisorAsk builds the batch entry for an eligible ask, with its revision token. The token is a digest of every
// field the entry carries apart from the delivery bookkeeping, and of the whole content of any truncated part, so it changes when the owner (even away and back),
// the subject's criteria, the proposal revision, the allowed choices or any context part change. It also covers the
// item's criteria revision and plan change, which recommendationStale treats as moving the basis of an attached
// recommendation even for a slice ask, so an ask whose advice went stale is always offered again. The recorded waits
// it carries are those active at now: a wait stops being active at exactly its revisit time, so its expiry, like its
// start, changes the token. The batch and the attach check both build the ask at their own now.
func (s *State) advisorAsk(workstream string, f *Flag, now time.Time) AdvisorAsk {
	ask := AdvisorAsk{FlagID: f.ID, Kind: f.Ask, Subject: f.Subject, Question: f.Question, Owner: AdvisorOwnerID(workstream, f.Owner),
		OwnerSeq: s.flagOwnerSeq[f.ID], RaisedSeq: f.raisedBasis.seq, RaisedAt: f.RaisedAt, Choices: []AdvisorChoice{},
		Related: []AdvisorRelated{}, Refs: []AdvisorRef{}}
	for _, choice := range s.askChoices(f) {
		ask.Choices = append(ask.Choices, AdvisorChoice{ID: choice, Label: advisorChoiceLabel(choice)})
	}
	_, criteria, meta, _ := s.criteriaTarget(f.Subject)
	_, ask.ProposalSeq, _ = s.recommendationRevisions(f)
	ask.CriteriaRevision, ask.CriteriaRevisedAt = meta.CriteriaRevision, meta.CriteriaRevisedAt
	_, it := s.waitSubject(f.Subject)
	var sl *Slice
	if f.Subject.Kind == SubjectSlice {
		sl = s.Slices[f.Subject.ID]
		ask.SliceID = sl.ID
	}
	if it != nil {
		ask.ItemID = it.ID
		tier := it.ConfirmedTier
		if tier == 0 {
			tier = it.PredictedTier
		}
		ask.Context = append(ask.Context,
			advisorDataPart("item", "Item", advisorItemPart{ID: it.ID, Ref: it.Ref, Title: it.Title, Intent: it.Intent, Status: it.Status, Tier: tier, Labels: it.Labels}, true),
			advisorTextPart("details", "Item details", it.Details))
	}
	ask.Context = append(ask.Context, advisorDataPart("criteria", "Acceptance criteria of the subject", *criteria, len(*criteria) > 0))
	if sl != nil {
		ask.Context = append(ask.Context, advisorDataPart("slice", "Slice", advisorSlicePart{ID: sl.ID, Title: sl.Title, Repo: sl.Repo, Status: string(sl.Status),
			Criteria: sl.Criteria, Approvers: len(sl.Approvers), Notes: sl.Notes}, true))
	}
	if it != nil && s.approvalAskItem(f) != nil {
		if it.Amend != nil && it.Amend.Flag == f.ID {
			// An amend approval ask decides the amendment, not the plan: it.Proposal is empty once a plan is approved.
			// The amendment has its own part id, so a reader tells the two apart by the id and not by the label.
			ask.ProposalKind = AdvisorProposalAmendment
			amend := advisorAmendment{Affected: it.Amend.Affected, Changes: it.Amend.Changes, Patch: advisorProposalSlices(it.Amend.Patch), Reason: it.Amend.Reason}
			ask.Context = append(ask.Context, advisorDataPart(AdvisorPartAmendment, "Proposed amendment", amend,
				len(amend.Affected) > 0 || len(amend.Changes) > 0 || len(amend.Patch) > 0 || amend.Reason != ""))
		} else {
			ask.ProposalKind = AdvisorProposalPlan
			planned := advisorProposalSlices(it.Proposal)
			ask.Context = append(ask.Context, advisorDataPart(AdvisorPartProposal, "Proposed plan", planned, len(planned) > 0))
		}
	}
	if it != nil {
		var backs []advisorSendBack
		for _, back := range it.SendBacks {
			backs = append(backs, advisorSendBack{Revision: back.Revision, Kind: back.Kind, Reason: back.Reason, At: back.At})
		}
		ask.Context = append(ask.Context, advisorDataPart("send_backs", "Earlier send-backs", backs, len(backs) > 0))
		// The item's and the slice's waits are separate parts, each present only while active, so an expired wait
		// on one never hides an active wait on the other.
		ask.Context = append(ask.Context, advisorWaitPart(AdvisorPartWait, "Recorded wait on the item", it.IntentionalWait, now))
		if sl != nil {
			ask.Context = append(ask.Context, advisorWaitPart(AdvisorPartSliceWait, "Recorded wait on the slice", sl.IntentionalWait, now))
		}
		// Dependencies and the deploy status are derived when an item is viewed, not stored on it. A slice ask
		// depends on its item's dependencies and on the slice's own after_items.
		deps := s.ItemDependenciesOf(it.ID)
		if sl != nil {
			deps = s.ItemDependencies(sl.ID)
		}
		for _, dep := range deps {
			ask.Related = append(ask.Related, s.advisorRelated(workstream, dep))
		}
		if it.Ref != "" {
			ask.Refs = append(ask.Refs, AdvisorRef{Kind: "item", Ref: it.Ref})
		}
		for _, id := range it.Slices {
			if other := s.Slices[id]; other != nil && other.PR != nil {
				ask.Refs = append(ask.Refs, AdvisorRef{Kind: "pull_request", Repo: other.PR.Repo, Number: other.PR.Number, HeadSHA: other.PR.HeadSHA, MergeSHA: other.PR.MergeCommit})
			}
		}
		if deploy := s.DeployStatusOf(it); deploy != nil {
			ask.Refs = append(ask.Refs, AdvisorRef{Kind: "deploy", State: deploy.State, Line: deploy.Line})
		}
	}
	ask.Token = advisorToken(ask, it)
	return ask
}

// advisorToken digests the ask and, when it has one, the item's criteria revision and plan-change marker: the parts
// of the basis basisMovedSince checks that the entry does not carry for a slice ask (its criteria revision is the
// slice's) or for any ask (the plan-change marker).
func advisorToken(ask AdvisorAsk, it *Item) string {
	ask.Token, ask.Delivery, ask.Recheck, ask.ProposalAt = "", 0, false, time.Time{}
	data, _ := json.Marshal(ask)
	h := sha256.New()
	h.Write(data)
	if it != nil {
		h.Write([]byte("\x00item\x00" + strconv.FormatInt(it.CriteriaRevision, 10) + "\x00" + strconv.FormatInt(it.planChangedSeq, 10)))
	}
	for _, part := range ask.Context {
		if part.full != "" {
			h.Write([]byte("\x00" + part.ID + "\x00" + part.full))
		}
	}
	return "v1." + hex.EncodeToString(h.Sum(nil)[:16])
}

// AdvisorBatch returns the open asks a stored advisor has not yet been handed at their current revision token, or
// whose recheck interval has passed, oldest raise first. It writes nothing; AdvanceAdvisor records what was handed.
// actor is the advisor command's registered actor; one that may not attach to the workstream is handed nothing.
func (e *Engine) AdvisorBatch(ctx context.Context, actor, workstream, name string, limit int) (AdvisorBatch, error) {
	if limit < 1 || limit > maxAdvisorAdvanceBatch {
		return AdvisorBatch{}, fail(CodeInvalid, "batch limit must be 1 to %d", maxAdvisorAdvanceBatch)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	stored, err := e.state.currentAdvisor(ctx, workstream, name)
	if err != nil {
		return AdvisorBatch{}, err
	}
	if actor == "" || !canContribute(e.state, e.cfg, e.state.Workstreams[workstream], actor) {
		return AdvisorBatch{}, fail(CodeForbidden, "%s may not be handed the asks of advisor %s; %s", actor, name, recommenderRoles)
	}
	now := e.clock()
	batch := AdvisorBatch{SchemaVersion: AdvisorSchemaVersion, Workstream: workstream, Advisor: name, AsOf: now.UTC(), Asks: []AdvisorAsk{},
		Limits: AdvisorReplyLimits{MaxReplyBytes: MaxAdvisorReplyBytes, MaxReasonRunes: MaxRecommendationReasonRunes, MaxAnswerRunes: MaxRecommendationAnswerRunes,
			MaxMissingFacts: MaxRecommendationMissingFacts, MaxMissingFactRunes: MaxRecommendationMissingFactRunes, MaxIntegrityBytes: MaxRecommendationIntegrityBytes,
			DeadlineSeconds: int(stored.TimeoutDuration() / time.Second)}}
	if len(e.events) > 0 {
		batch.AsOfSeq = e.events[len(e.events)-1].Seq
	}
	ws := e.state.Workstreams[workstream]
	if ws.RecommendationSettings().Mode == RecommendationOff {
		return batch, nil
	}
	var flags []*Flag
	for _, f := range e.state.Flags {
		if e.state.advisorEligible(workstream, f, now) {
			flags = append(flags, f)
		}
	}
	slices.SortFunc(flags, func(a, b *Flag) int {
		if a.raisedBasis.seq != b.raisedBasis.seq {
			return int(a.raisedBasis.seq - b.raisedBasis.seq)
		}
		return strings.Compare(a.ID, b.ID)
	})
	recheck := stored.RecheckDuration()
	marks := ws.advisorSent[name]
	for _, f := range flags {
		if len(batch.Asks) >= limit {
			break
		}
		ask := e.state.advisorAsk(workstream, f, now)
		mark, marked := marks[f.ID]
		ask.Delivery = mark.deliveries[ask.Token] + 1
		if marked && mark.token == ask.Token {
			if recheck == 0 || now.Sub(mark.at) < recheck {
				continue
			}
			ask.Recheck = true
		}
		if ask.ProposalSeq > 0 {
			ask.ProposalAt = e.eventTime(ask.ProposalSeq)
		}
		batch.Asks = append(batch.Asks, ask)
	}
	return batch, nil
}

func (e *Engine) eventTime(seq int64) time.Time {
	i, found := slices.BinarySearchFunc(e.events, seq, func(ev Event, seq int64) int {
		switch {
		case ev.Seq < seq:
			return -1
		case ev.Seq > seq:
			return 1
		}
		return 0
	})
	if !found {
		return time.Time{}
	}
	return e.events[i].At.UTC()
}

// AdvanceAdvisor records that an advisor run was handed these asks at these tokens, so an unchanged ask is not
// offered again until its recheck interval passes.
func (e *Engine) AdvanceAdvisor(ctx context.Context, actor, workstream, name string, asks []AdvisorDelivered) (Result, error) {
	return e.recordAdvisorAsks(ctx, actor, workstream, name, asks, EvAdvisorAdvanced)
}

// DispatchAdvisor records that the host is handing these asks to a command run that has not finished yet. It does not
// move the cursor, so the asks are still offered again if the run fails.
func (e *Engine) DispatchAdvisor(ctx context.Context, actor, workstream, name string, asks []AdvisorDelivered) (Result, error) {
	return e.recordAdvisorAsks(ctx, actor, workstream, name, asks, EvAdvisorDispatched)
}

// FinishAdvisor records that a command run over these asks returned a reply the host accepted, before its
// recommendations are attached. It does not move the cursor.
func (e *Engine) FinishAdvisor(ctx context.Context, actor, workstream, name string, asks []AdvisorDelivered) (Result, error) {
	return e.recordAdvisorAsks(ctx, actor, workstream, name, asks, EvAdvisorFinished)
}

func (e *Engine) recordAdvisorAsks(ctx context.Context, actor, workstream, name string, asks []AdvisorDelivered, eventType string) (Result, error) {
	if _, scoped := ctx.Value(runGrantKey{}).(RunGrant); scoped {
		return Result{}, fail(CodeForbidden, "a run token cannot advance an advisor")
	}
	return e.execute(ctx, actor, "", func(d *decider) error {
		if _, err := d.s.currentAdvisor(ctx, workstream, name); err != nil {
			return err
		}
		if actor == "" || !canContribute(d.s, d.cfg, d.s.Workstreams[workstream], actor) {
			return fail(CodeForbidden, "%s may not advance advisor %s; %s", actor, name, recommenderRoles)
		}
		if len(asks) == 0 || len(asks) > maxAdvisorAdvanceBatch {
			return fail(CodeInvalid, "advance 1 to %d asks", maxAdvisorAdvanceBatch)
		}
		seen := map[string]bool{}
		for _, ask := range asks {
			f := d.s.Flags[ask.FlagID]
			if f == nil {
				return errUnknown("flag", ask.FlagID)
			}
			if stream, _ := d.s.waitSubject(f.Subject); stream != workstream {
				return fail(CodeInvalid, "ask %s is not in workstream %s", f.ID, workstream)
			}
			if seen[ask.FlagID] || ask.Token == "" || len(ask.Token) > MaxAdvisorTokenBytes || !validNoteText(ask.Token) {
				return fail(CodeInvalid, "invalid advisor advance entry for ask %s", f.ID)
			}
			seen[ask.FlagID] = true
		}
		d.emit(eventType, advisorAdvanced{Workstream: workstream, Name: name, Asks: asks})
		return nil
	})
}

// AdvisorReply is the recommendation an advisor command printed for one ask, after the host has checked that the
// ask was in the batch it handed that run.
type AdvisorReply struct {
	FlagID       string   `json:"flag_id"`
	Token        string   `json:"token"`
	Choice       string   `json:"choice,omitempty"`
	Answer       string   `json:"answer,omitempty"`
	Abstain      bool     `json:"abstain,omitempty"`
	MissingFacts []string `json:"missing_facts,omitempty"`
	Confidence   string   `json:"confidence,omitempty"`
	Reason       string   `json:"reason"`
	Integrity    string   `json:"integrity,omitempty"`
}

// Check validates a reply's own shape, the checks that need no state, so a bad entry can be dropped without
// dropping its siblings.
func (r AdvisorReply) Check() error {
	if r.FlagID == "" || r.Token == "" || len(r.Token) > MaxAdvisorTokenBytes {
		return fail(CodeInvalid, "an advisor reply names its ask and echoes its token")
	}
	if r.Confidence != "" && !slices.Contains(AdvisorConfidences, r.Confidence) {
		return fail(CodeInvalid, "confidence must be one of %s", strings.Join(AdvisorConfidences, ", "))
	}
	return checkRecommendationWith(r.request("advisor"), nil, true)
}

func (r AdvisorReply) request(advisor string) RecommendationRequest {
	return RecommendationRequest{Choice: r.Choice, Answer: r.Answer, Abstain: r.Abstain, MissingFacts: slices.Clone(r.MissingFacts), Reason: r.Reason,
		ConfidenceLevel: r.Confidence, Advisor: advisor, Integrity: r.Integrity}
}

// AdvisorRequestID is the request ID the host attaches one delivery's reply under, so a retried or duplicated
// delivery replays the first attach instead of recording a second recommendation. cursorRevision is the advisor's
// StoredAdvisor.CursorRevision: it changes exactly when the delivery cursor resets (the definition changes), so the
// re-offer that follows a change is a new delivery even though its count starts again, and it does not change on
// pause or resume, so an ask attached but not yet advanced replays after the loop is restarted.
func AdvisorRequestID(workstream, name string, cursorRevision int64, flagID, token string, delivery int) string {
	sum := sha256.Sum256([]byte(workstream + "\x00" + name + "\x00" + strconv.FormatInt(cursorRevision, 10) + "\x00" + flagID + "\x00" + token + "\x00" +
		strings.Repeat("+", max(delivery, 1))))
	return "advisor-" + hex.EncodeToString(sum[:16])
}

// AttachAdvisorRecommendation attaches a stored advisor's reply as the advisor's registered actor. The echoed token
// must still be the ask's current token, so a reply prepared before the owner, criteria, proposal, choices or
// context changed is refused as stale, and a reply for an ask decided meanwhile is refused.
func (e *Engine) AttachAdvisorRecommendation(ctx context.Context, actor, requestID, workstream, name string, reply AdvisorReply) (Result, error) {
	if _, scoped := ctx.Value(runGrantKey{}).(RunGrant); scoped {
		return Result{}, fail(CodeForbidden, "a run token cannot attach a recommendation; %s", recommenderRoles)
	}
	if err := reply.Check(); err != nil {
		return Result{}, err
	}
	var req RecommendationRequest
	res, err := e.execute(ctx, actor, requestID, func(d *decider) error {
		if _, err := d.s.currentAdvisor(ctx, workstream, name); err != nil {
			return err
		}
		f := d.s.Flags[reply.FlagID]
		if f == nil {
			return errUnknown("flag", reply.FlagID)
		}
		if stream, _ := d.s.waitSubject(f.Subject); stream != workstream {
			return fail(CodeForbidden, "ask %s is not in advisor %s's workstream", f.ID, name)
		}
		if f.Closed {
			return fail(CodeConflict, "ask %s was decided (%s) before the advice arrived", f.ID, f.Outcome)
		}
		if !d.s.advisorEligible(workstream, f, d.now) {
			return fail(CodeConflict, "ask %s is no longer open for advice", f.ID)
		}
		if token := d.s.advisorAsk(workstream, f, d.now).Token; token != reply.Token {
			return fail(CodeConflict, "ask %s changed after the advisor was handed it; the reply is stale", f.ID)
		}
		req = reply.request(name)
		req.Owner = f.Owner
		req.CriteriaRevision, req.ProposalRevision, _ = d.s.recommendationRevisions(f)
		return d.attachRecommendation(f.ID, req)
	})
	return checkConditionReplay(res, err, actor, requestID, []string{EvRecommendationAttached}, func(payload recommendationAttached) bool {
		return payload.FlagID == reply.FlagID && payload.Advisor == name && payload.Choice == reply.Choice && payload.Answer == reply.Answer &&
			payload.Abstain == reply.Abstain && payload.Reason == reply.Reason
	})
}

// advisorMissing explains why an ask in a workstream with a stored advisor closed with no current recommendation:
// its advice went stale, a run it was dispatched to has not finished, every run it was dispatched to finished
// without a recommendation for it, or it was never dispatched. An advisor still in flight wins over one that
// finished, as advice could still have come.
func (s *State) advisorMissing(f *Flag, ws *Workstream) string {
	if f.recommendation != nil {
		return AdvisorMissingStale
	}
	missing := AdvisorMissingNeverSent
	for _, marks := range ws.advisorSent {
		mark, sent := marks[f.ID]
		switch {
		case !sent:
		case !mark.finished:
			return AdvisorMissingInFlight
		default:
			missing = AdvisorMissingFinished
		}
	}
	return missing
}
