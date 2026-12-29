package flow

import (
	"cmp"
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
	// EvAdvisorFailed records the asks of a run that failed outright, as its command failed or printed a reply the
	// host refused whole. A run that timed out is not recorded: its asks stay in flight. It does not move the retry
	// cursor, so the asks are offered again; it lets a resolution tell an ask whose run failed and waits to be
	// offered again from one still in flight.
	EvAdvisorFailed = "advisor_failed"

	// RecommendationNoneInTime records on a resolution that the workstream had a stored advisor but the ask was
	// decided, or timed out, with no current recommendation. It is never counted as agreement or disagreement.
	RecommendationNoneInTime = "no_recommendation_in_time"

	// Why an ask closed with no current recommendation, recorded beside RecommendationNoneInTime.
	AdvisorMissingNeverSent = "never_sent"
	AdvisorMissingInFlight  = "in_flight"
	// AdvisorMissingRunFailed is an ask whose latest run failed outright and which waits to be offered again.
	AdvisorMissingRunFailed = "run_failed"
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

const (
	// MaxAdvisorAnsweredAsks is the most earlier answered asks an ask's answered_asks part carries. The newest
	// answers are kept; when older ones are left out the part is marked truncated.
	MaxAdvisorAnsweredAsks = 20
	// MaxAdvisorRelated is the most depended_on_by entries, and separately the most sibling entries (sibling
	// slices first, then sibling items), an ask's related list carries. The cap is per relation, so a long list of
	// dependents never crowds out the siblings. Entries are kept in their stable order and the ask is marked
	// related_truncated when any were left out. The subject's own dependencies are never capped.
	MaxAdvisorRelated = 20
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
// dispatched to has finished: false while a run is still going or after it failed or timed out, true once a run
// returned an accepted reply or the ask was advanced. failed tells a run that failed outright from one still going.
type advisorMark struct {
	token      string
	at         time.Time
	deliveries map[string]int
	finished   bool
	// failed is whether the latest run the ask was dispatched to failed outright (not a timeout) and the ask waits to
	// be offered again. It is false again once the ask is dispatched again, finished or advanced.
	failed bool
	// dispatched is the token the ask was last dispatched at and not advanced since: offered again at that token,
	// the ask is a retry of the same delivery.
	dispatched string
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
			ws.advisorSent[p.Name][id] = advisorMark{finished: mark.finished, failed: mark.failed}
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
			mark.finished, mark.failed, mark.dispatched = false, false, ask.Token
		case EvAdvisorFinished:
			mark.finished, mark.failed = true, false
		case EvAdvisorFailed:
			mark.finished, mark.failed = false, true
		default:
			if mark.deliveries == nil {
				mark.deliveries = map[string]int{}
			}
			mark.deliveries[ask.Token]++
			mark.token, mark.at, mark.finished, mark.failed, mark.dispatched = ask.Token, e.At, true, false, ""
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
		// The loop host reads this reason to leave the round's asks unadvanced, so the advisor's current definition is
		// offered them.
		return nil, failReason(CodeConflict, ReasonAdvisorReconfigured, "advisor definition is no longer current")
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

// The ids of the context parts that carry the item's approved plan, the workstream's tier policy, the item's recorded
// refinement decision, earlier answered asks on the item and the shared rules that apply to the ask.
const (
	AdvisorPartPlan       = "plan"
	AdvisorPartTierPolicy = "tier_policy"
	AdvisorPartRefinement = "refinement"
	AdvisorPartAnswered   = "answered_asks"
	AdvisorPartRules      = "rules"
)

// The relation of a related item to the ask's subject.
const (
	AdvisorRelationDependsOn    = "depends_on"
	AdvisorRelationDependedOnBy = "depended_on_by"
	AdvisorRelationSibling      = "sibling"
)

// The state and checks of a pull request ref, as Metronome last recorded them.
const (
	AdvisorPRMerged  = "merged"
	AdvisorPRDropped = "dropped"
	AdvisorPROpen    = "open"

	AdvisorChecksSuccess = "success"
	AdvisorChecksFailure = "failure"
	AdvisorChecksPending = "pending"
)

// The proposal_kind of an approval ask: whether it decides a proposed plan or an amendment to an approved plan. It is
// a field of the ask itself, so it survives a cut of the proposal or amendment part.
const (
	AdvisorProposalPlan      = "plan"
	AdvisorProposalAmendment = "amendment"
)

// AdvisorPart is one labelled piece of an ask's context. Missing marks a part the ask has nothing for; Truncated
// marks one that does not carry all of its content: either it was cut to the part limit, and carries the start of
// its content as Text (for a data part, the start of its JSON encoding), or it is a list capped to its entry limit,
// and carries the entries kept as Data.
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

// AdvisorRelated is one item or slice related to the ask's subject, and Relation says how: an item the subject
// depends on, an item of the workstream that depends on the subject's item, a sibling item that shares a dependency
// with the subject, or for a slice ask another active slice of the same item. For a dependency, Ref is the reference
// it was declared with; ItemID, Status and, for an item of the same workstream, Title are set when the reference
// resolves to a Metronome item; an unresolved dependency has no ItemID and carries its Ref and the Reason it is
// unresolved. Reason also says why a resolved dependency does not hold the subject back the usual way (dropped, left
// the source, in another workstream, claimed in the source or held by a feature flag run). A sibling slice carries
// SliceID and SliceStatus, with ItemID the item both slices belong to.
type AdvisorRelated struct {
	ItemID      string      `json:"item_id,omitempty"`
	SliceID     string      `json:"slice_id,omitempty"`
	Ref         string      `json:"ref,omitempty"`
	Title       string      `json:"title,omitempty"`
	Status      ItemStatus  `json:"status,omitempty"`
	SliceStatus SliceStatus `json:"slice_status,omitempty"`
	Reason      string      `json:"reason,omitempty"`
	Relation    string      `json:"relation"`
}

type AdvisorRef struct {
	Kind     string `json:"kind"`
	Ref      string `json:"ref,omitempty"`
	Repo     string `json:"repo,omitempty"`
	Number   int    `json:"number,omitempty"`
	HeadSHA  string `json:"head_sha,omitempty"`
	MergeSHA string `json:"merge_sha,omitempty"`
	State    string `json:"state,omitempty"`
	Checks   string `json:"checks,omitempty"`
	Line     string `json:"line,omitempty"`
}

// AdvisorAsk is one open ask in an advisor batch. Choices is always present: an empty list is a free-text ask.
type AdvisorAsk struct {
	FlagID            string           `json:"flag_id"`
	Token             string           `json:"token"`
	Delivery          int              `json:"delivery"`
	Recheck           bool             `json:"recheck,omitempty"`
	Retry             bool             `json:"retry,omitempty"`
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
	// RelatedTruncated marks a related list from which depended_on_by or sibling entries were left out to fit
	// MaxAdvisorRelated.
	RelatedTruncated bool         `json:"related_truncated,omitempty"`
	Refs             []AdvisorRef `json:"refs"`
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
	MaxQuestions        int `json:"max_questions"`
	MaxQuestionRunes    int `json:"max_question_runes"`
	MaxQuestionKeyRunes int `json:"max_question_key_runes"`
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
	ID         string            `json:"id"`
	Position   int               `json:"position,omitempty"`
	Title      string            `json:"title"`
	Repo       string            `json:"repo"`
	Status     string            `json:"status"`
	Criteria   []string          `json:"criteria,omitempty"`
	Approvers  int               `json:"approvers"`
	Notes      string            `json:"notes,omitempty"`
	AfterItems []string          `json:"after_items,omitempty"`
	Decisions  []advisorDecision `json:"decisions,omitempty"`
}

// advisorDecision is one plan decision: what the planner assumed and, once the plan was approved, the recorded
// answer and when it was given. Affects lists the plan positions it applies to; an empty list applies to every slice.
type advisorDecision struct {
	Question   string    `json:"question"`
	Options    []string  `json:"options,omitempty"`
	Assumed    string    `json:"assumed"`
	Answer     string    `json:"answer,omitempty"`
	AnsweredAt time.Time `json:"answered_at,omitzero"`
	Affects    []int     `json:"affects,omitempty"`
}

func decisionApplies(affects []int, position int) bool {
	return len(affects) == 0 || slices.Contains(affects, position)
}

func advisorAnswers(answers []DecisionAnswer, position int) []advisorDecision {
	var out []advisorDecision
	for _, answer := range answers {
		if position == 0 || decisionApplies(answer.Affects, position) {
			out = append(out, advisorDecision{Question: answer.Question, Assumed: answer.Assumed, Answer: answer.Answer, AnsweredAt: answer.AnsweredAt,
				Affects: answer.Affects})
		}
	}
	return out
}

func advisorAssumed(decisions []PlanDecision, position int) []advisorDecision {
	var out []advisorDecision
	for _, decision := range decisions {
		if decisionApplies(decision.Affects, position) {
			out = append(out, advisorDecision{Question: decision.Question, Options: decision.Options, Assumed: decision.Assumed, Affects: decision.Affects})
		}
	}
	return out
}

// advisorPlan is the item's approved plan as it stands: its active slices with their status, the confirmed tier and
// the recorded decision answers.
type advisorPlan struct {
	ConfirmedTier int                `json:"confirmed_tier"`
	Slices        []advisorPlanSlice `json:"slices"`
	Decisions     []advisorDecision  `json:"decisions,omitempty"`
}

type advisorPlanSlice struct {
	ID         string   `json:"id"`
	Position   int      `json:"position"`
	Title      string   `json:"title"`
	Repo       string   `json:"repo"`
	Status     string   `json:"status"`
	AfterItems []string `json:"after_items,omitempty"`
	Release    bool     `json:"release,omitempty"`
}

// advisorTierPolicy is the workstream's tier policy: when a plan needs a person to approve it, which tiers may
// auto-merge, which tiers a release claim takes, and above which tier a refinement or a ranking needs confirming.
type advisorTierPolicy struct {
	PlanApproval       string `json:"plan_approval"`
	PlanHumanFromTier  int    `json:"plan_human_from_tier,omitempty"`
	AutoMergeTiers     []int  `json:"auto_merge_tiers"`
	ReleaseClaimTiers  string `json:"release_claim_tiers"`
	RefineConfirmAbove int    `json:"refine_confirm_above"`
	RankConfirmAbove   int    `json:"rank_confirm_above"`
}

// advisorRefinement is the item's recorded refinement decision. People are not named; Accepted says whether it was
// accepted.
type advisorRefinement struct {
	Outcome    string    `json:"outcome"`
	Reason     string    `json:"reason,omitempty"`
	Criteria   []string  `json:"criteria,omitempty"`
	Tier       *int      `json:"tier,omitempty"`
	Evidence   []string  `json:"evidence,omitempty"`
	DecidedAt  time.Time `json:"decided_at"`
	Accepted   bool      `json:"accepted"`
	AcceptedAt time.Time `json:"accepted_at,omitzero"`
}

// advisorAnswered is an earlier ask on the same item or one of its slices that was answered: its question, the
// choice or answer given and when.
type advisorAnswered struct {
	FlagID     string    `json:"flag_id"`
	Kind       AskType   `json:"kind"`
	Subject    Subject   `json:"subject"`
	Question   string    `json:"question"`
	Answer     string    `json:"answer"`
	AnsweredAt time.Time `json:"answered_at"`
}

// advisorRule is one shared rule of the workstream that applies to the ask. Text describes the rule from its
// trigger, Scope is workstream for a rule on every subject or approver for one limited to subjects its owner
// approves, and GrantedAt is when it was added.
type advisorRule struct {
	ID        string    `json:"id"`
	Text      string    `json:"text"`
	Scope     string    `json:"scope"`
	Trigger   string    `json:"trigger"`
	GrantedAt time.Time `json:"granted_at"`
}

const (
	AdvisorRuleScopeWorkstream = "workstream"
	AdvisorRuleScopeApprover   = "approver"
)

var advisorRuleTexts = map[string]string{
	EvItemDone:           "Notifies its owner when an item or its release is done",
	EvPRReadyForReview:   "Notifies its owner when a pull request is ready for review or its rework is fixed",
	EvPRChangesRequested: "Notifies its owner when a pull request has changes requested",
	EvFlagRaised:         "Notifies its owner when an ask is raised",
}

type advisorSendBack struct {
	Revision int64     `json:"revision,omitempty"`
	Kind     string    `json:"kind"`
	Reason   string    `json:"reason"`
	At       time.Time `json:"at"`
}

type advisorProposalSlice struct {
	Title            string            `json:"title"`
	Repo             string            `json:"repo"`
	Criteria         []string          `json:"criteria"`
	Approvers        int               `json:"approvers"`
	Notes            string            `json:"notes,omitempty"`
	After            []int             `json:"after,omitempty"`
	AfterItems       []string          `json:"after_items,omitempty"`
	AssumedDecisions []advisorDecision `json:"assumed_decisions,omitempty"`
	Release          bool              `json:"release,omitempty"`
}

// advisorAmendment is the amendment part of an amend approval ask: the slice positions the amendment replaces, the
// decision answers that changed, the replacement slices and the reason an earlier round of it was sent back, if any.
type advisorAmendment struct {
	Affected []int                  `json:"affected,omitempty"`
	Changes  []DecisionChange       `json:"changes,omitempty"`
	Patch    []advisorProposalSlice `json:"patch,omitempty"`
	Reason   string                 `json:"reason,omitempty"`
}

// advisorProposalSlices lists proposed slices with their cross-item dependencies and, by plan position, the assumed
// decisions that apply to each.
func advisorProposalSlices(specs []SliceSpec, decisions []PlanDecision) []advisorProposalSlice {
	var planned []advisorProposalSlice
	for i, spec := range specs {
		// Criteria is always an array, never null, so an adapter need not tell a missing list from an empty one.
		planned = append(planned, advisorProposalSlice{Title: spec.Title, Repo: spec.Repo, Criteria: append([]string{}, spec.Criteria...), Approvers: len(spec.Approvers), Notes: spec.Notes, After: spec.After,
			AfterItems: spec.AfterItems, AssumedDecisions: advisorAssumed(decisions, i+1), Release: spec.Release})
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
	related := AdvisorRelated{ItemID: dep.ItemID, Ref: dep.Ref, Status: dep.Status, Reason: dep.Reason, Relation: AdvisorRelationDependsOn}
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

// itemDependsOn lists the ids of the Metronome items other depends on, through its own after list or the after_items
// of any of its active slices.
func (s *State) itemDependsOn(other *Item) []string {
	refs := slices.Clone(other.After)
	for _, id := range other.Slices {
		if sl := s.Slices[id]; sl != nil && sl.Status != SliceDropped {
			refs = append(refs, sl.AfterItems...)
		}
	}
	var ids []string
	for _, dep := range s.resolveItems(other, refs) {
		if dep.ItemID != "" && dep.ItemID != other.ID && !slices.Contains(ids, dep.ItemID) {
			ids = append(ids, dep.ItemID)
		}
	}
	return ids
}

func compareItemIDs(a, b string) int {
	if len(a) != len(b) {
		return len(a) - len(b)
	}
	return strings.Compare(a, b)
}

// advisorIndex holds what building an ask derives from the whole workstream: which items each item depends on,
// which items depend on each item, and the answered asks on each item and its slices. It is built once per batch,
// and once for the attach check, so building one ask does not walk the workstream or every flag; both build it from
// the same state, so the batch and the attach check derive the same token for an ask.
type advisorIndex struct {
	// dependsOn maps an item of the workstream to the ids of the Metronome items it depends on.
	dependsOn map[string][]string
	// dependents maps an item id to the items of the workstream that depend on it, in compareItemIDs order.
	dependents map[string][]string
	// answered maps an item of the workstream to the asks on it or its slices that were closed with an answer,
	// newest answer first.
	answered map[string][]advisorAnswered
}

func (s *State) advisorIndex(workstream string) *advisorIndex {
	advisorIndexBuilds.Add(1)
	idx := &advisorIndex{dependsOn: map[string][]string{}, dependents: map[string][]string{}, answered: map[string][]advisorAnswered{}}
	var ids []string
	for _, it := range s.Items {
		if it.Workstream == workstream {
			ids = append(ids, it.ID)
		}
	}
	slices.SortFunc(ids, compareItemIDs)
	for _, id := range ids {
		on := s.itemDependsOn(s.Items[id])
		idx.dependsOn[id] = on
		for _, dep := range on {
			idx.dependents[dep] = append(idx.dependents[dep], id)
		}
	}
	for _, f := range s.Flags {
		if !f.Closed || f.resolution != flagAnswered || f.AnsweredAt.IsZero() {
			continue
		}
		var itemID string
		switch f.Subject.Kind {
		case SubjectItem:
			itemID = f.Subject.ID
		case SubjectSlice:
			if sl := s.Slices[f.Subject.ID]; sl != nil {
				itemID = sl.ItemID
			}
		}
		if it := s.Items[itemID]; it == nil || it.Workstream != workstream {
			continue
		}
		idx.answered[itemID] = append(idx.answered[itemID], advisorAnswered{FlagID: f.ID, Kind: f.Ask, Subject: f.Subject, Question: f.Question,
			Answer: f.Answer, AnsweredAt: f.AnsweredAt})
	}
	for _, answered := range idx.answered {
		slices.SortFunc(answered, func(a, b advisorAnswered) int {
			if c := b.AnsweredAt.Compare(a.AnsweredAt); c != 0 {
				return c
			}
			return compareItemIDs(b.FlagID, a.FlagID)
		})
	}
	return idx
}

// itemDependsOn is what the index holds for an item of the workstream; for any other item it is derived.
func (idx *advisorIndex) itemDependsOn(s *State, it *Item) []string {
	if on, ok := idx.dependsOn[it.ID]; ok {
		return on
	}
	return s.itemDependsOn(it)
}

// advisorRelations lists what relates to the ask's subject beyond its own dependencies: the items of the workstream
// that depend on its item, for a slice ask the item's other active slices, and the items of the workstream that share
// a dependency with the subject and are not already related to it. An item the subject's item depends on, through its
// after list or the after_items of any of its active slices, is never a sibling. Only items of the ask's own
// workstream are listed, as the batch carries no other workstream's items beyond the subject's own dependencies.
// Each relation keeps at most MaxAdvisorRelated entries in its stable order (items by compareItemIDs, sibling slices
// in plan order ahead of sibling items); truncated reports whether any entry was left out.
func (s *State) advisorRelations(idx *advisorIndex, it *Item, sl *Slice, deps []ItemDependency) (related []AdvisorRelated, truncated bool) {
	shared := map[string]bool{}
	for _, dep := range deps {
		if dep.ItemID != "" {
			shared[dep.ItemID] = true
		}
	}
	// An item the subject already depends on, through the item's own after list or the after_items of any of its
	// active slices, is never also listed as a sibling.
	dependsOn := map[string]bool{}
	for id := range shared {
		dependsOn[id] = true
	}
	for _, id := range idx.itemDependsOn(s, it) {
		dependsOn[id] = true
	}
	entry := func(id, relation string) AdvisorRelated {
		other := s.Items[id]
		return AdvisorRelated{ItemID: other.ID, Ref: other.Ref, Title: other.Title, Status: other.Status, Relation: relation}
	}
	dependent := map[string]bool{}
	for _, id := range idx.dependents[it.ID] {
		if id == it.ID {
			continue
		}
		// Every dependent is excluded from the siblings, including one left out of the list by the cap.
		dependent[id] = true
		if len(related) == MaxAdvisorRelated {
			truncated = true
			continue
		}
		related = append(related, entry(id, AdvisorRelationDependedOnBy))
	}
	var siblings []AdvisorRelated
	if sl != nil {
		for _, id := range it.Slices {
			if other := s.Slices[id]; other != nil && other.ID != sl.ID && other.Status != SliceDropped {
				siblings = append(siblings, AdvisorRelated{ItemID: it.ID, SliceID: other.ID, Title: other.Title, SliceStatus: other.Status, Relation: AdvisorRelationSibling})
			}
		}
	}
	sharing := map[string]bool{}
	for id := range shared {
		for _, other := range idx.dependents[id] {
			if other != it.ID && !dependent[other] && !dependsOn[other] {
				sharing[other] = true
			}
		}
	}
	ids := slices.SortedFunc(maps.Keys(sharing), compareItemIDs)
	for _, id := range ids {
		siblings = append(siblings, entry(id, AdvisorRelationSibling))
	}
	if len(siblings) > MaxAdvisorRelated {
		siblings, truncated = siblings[:MaxAdvisorRelated], true
	}
	return append(related, siblings...), truncated
}

// advisorPRRef is the ref of a slice's pull request with its state and checks as Metronome last recorded them: merged
// once a merge was recorded (including a merge observed after the slice was dropped), dropped when the slice was
// dropped without one, otherwise open; checks success or
// failure once recorded for the head, otherwise pending.
func advisorPRRef(sl *Slice) AdvisorRef {
	ref := AdvisorRef{Kind: "pull_request", Repo: sl.PR.Repo, Number: sl.PR.Number, HeadSHA: sl.PR.HeadSHA, MergeSHA: sl.PR.MergeCommit, State: AdvisorPROpen,
		Checks: AdvisorChecksPending}
	switch {
	case sl.PR.MergeCommit != "" || !sl.PR.MergedAt.IsZero() || sl.Status == SliceMerged || advisorDroppedPRMerged(sl):
		ref.State = AdvisorPRMerged
	case sl.Status == SliceDropped:
		ref.State = AdvisorPRDropped
	}
	if sl.PR.ChecksRecorded {
		ref.Checks = AdvisorChecksFailure
		if sl.PR.ChecksGreen {
			ref.Checks = AdvisorChecksSuccess
		}
	}
	return ref
}

// advisorDroppedPRMerged reports whether a merge of the dropped slice's own pull request was recorded after the drop.
func advisorDroppedPRMerged(sl *Slice) bool {
	obs := sl.DroppedPRMerged
	return obs != nil && obs.SliceID == sl.ID && obs.Repo == sl.PR.Repo && obs.Number == sl.PR.Number
}

// advisorPlanPart is the item's approved plan as it stands; it is missing while the item has no active slice.
func (s *State) advisorPlanPart(it *Item) AdvisorPart {
	plan := advisorPlan{ConfirmedTier: it.ConfirmedTier, Slices: []advisorPlanSlice{}, Decisions: advisorAnswers(it.Decisions, 0)}
	for i, id := range it.Slices {
		if sl := s.Slices[id]; sl != nil && sl.Status != SliceDropped {
			plan.Slices = append(plan.Slices, advisorPlanSlice{ID: sl.ID, Position: i + 1, Title: sl.Title, Repo: sl.Repo, Status: string(sl.Status),
				AfterItems: sl.AfterItems, Release: sl.Release})
		}
	}
	return advisorDataPart(AdvisorPartPlan, "Approved plan", plan, len(plan.Slices) > 0)
}

// advisorPlanAsk reports whether an ask decides something about the item's approved plan: an amendment to it, or
// the release or sign-off of the work it delivered.
func advisorPlanAsk(f *Flag, it *Item) bool {
	if f.Subject.Kind != SubjectItem || f.Subject.ID != it.ID {
		return false
	}
	return (it.Amend != nil && it.Amend.Flag == f.ID) || it.ReleaseSignoff == f.ID || f.Ask == AskReleaseEvidence
}

func (s *State) advisorTierPolicyPart(workstream string) AdvisorPart {
	ws := s.Workstreams[workstream]
	if ws == nil {
		return advisorDataPart(AdvisorPartTierPolicy, "Tier policy of the workstream", nil, false)
	}
	gate := ws.PlanGateSetting()
	policy := advisorTierPolicy{PlanApproval: gate.Approval, PlanHumanFromTier: gate.HumanFromTier, AutoMergeTiers: append([]int{}, ws.MergeSettings().AutoTiers...),
		ReleaseClaimTiers: ws.ReleaseSettings().ClaimTiers, RefineConfirmAbove: ws.RefineConfirmAboveTier(), RankConfirmAbove: ws.RankConfirmAboveTier()}
	return advisorDataPart(AdvisorPartTierPolicy, "Tier policy of the workstream", policy, true)
}

func advisorRefinementPart(it *Item) AdvisorPart {
	r := it.Refinement
	if r == nil {
		return advisorDataPart(AdvisorPartRefinement, "Recorded refinement decision", nil, false)
	}
	return advisorDataPart(AdvisorPartRefinement, "Recorded refinement decision", advisorRefinement{Outcome: r.Outcome, Reason: r.Reason, Criteria: r.Criteria, Tier: r.Tier,
		Evidence: r.Evidence, DecidedAt: r.DecidedAt, Accepted: r.AcceptedBy != "", AcceptedAt: r.AcceptedAt}, true)
}

// advisorAnsweredPart lists the asks on the item or its slices, other than f, that were closed with an answer, newest
// answer first. It keeps the newest MaxAdvisorAnsweredAsks; when older ones are left out the part is marked truncated
// and the token digests the whole list, as it does for a part cut to the byte limit.
func (s *State) advisorAnsweredPart(idx *advisorIndex, f *Flag, it *Item) AdvisorPart {
	var answered []advisorAnswered
	for _, other := range idx.answered[it.ID] {
		if other.FlagID != f.ID {
			answered = append(answered, other)
		}
	}
	kept := answered
	if len(kept) > MaxAdvisorAnsweredAsks {
		kept = kept[:MaxAdvisorAnsweredAsks]
	}
	part := advisorDataPart(AdvisorPartAnswered, "Earlier answered asks on the item", kept, len(kept) > 0)
	if len(kept) < len(answered) {
		data, _ := json.Marshal(answered)
		sum := sha256.Sum256(data)
		part.full, part.Truncated = hex.EncodeToString(sum[:]), true
	}
	return part
}

// advisorRulesPart lists the workstream's shared rules that apply to the ask and were added at or before the ask was
// raised: every rule that is not approver-only, and an approver-only rule whose owner approves the ask's subject.
func (s *State) advisorRulesPart(workstream string, f *Flag, it *Item, sl *Slice) AdvisorPart {
	var approvers []string
	if sl != nil {
		approvers = sl.Approvers
	}
	var rules []*Rule
	for _, rule := range s.rules {
		if rule.Workstream != workstream || !rule.Shared || rule.RemovedSeq != 0 || rule.AddedSeq > f.raisedBasis.seq {
			continue
		}
		if rule.ApproverOnly && (it == nil || !isRuleApprover(rule.Owner, it, approvers)) {
			continue
		}
		rules = append(rules, rule)
	}
	slices.SortFunc(rules, func(a, b *Rule) int { return cmp.Compare(a.AddedSeq, b.AddedSeq) })
	var entries []advisorRule
	for _, rule := range rules {
		entry := advisorRule{ID: rule.ID, Text: advisorRuleTexts[rule.Trigger], Scope: AdvisorRuleScopeWorkstream, Trigger: rule.Trigger, GrantedAt: rule.AddedAt}
		if rule.ApproverOnly {
			entry.Text += ", for subjects its owner approves"
			entry.Scope = AdvisorRuleScopeApprover
		}
		entries = append(entries, entry)
	}
	return advisorDataPart(AdvisorPartRules, "Shared rules that apply to the ask", entries, len(entries) > 0)
}

// advisorAsk builds the batch entry for an eligible ask, with its revision token. The token is a digest of every
// field the entry carries apart from the delivery bookkeeping, and of the whole content of any truncated part, so it changes when the owner (even away and back),
// the subject's criteria, the proposal revision, the allowed choices or any context part change. It also covers the
// item's criteria revision and plan change, which recommendationStale treats as moving the basis of an attached
// recommendation even for a slice ask, so an ask whose advice went stale is always offered again. The recorded waits
// it carries are those active at now: a wait stops being active at exactly its revisit time, so its expiry, like its
// start, changes the token. The batch and the attach check both build the ask at their own now.
func (s *State) advisorAsk(idx *advisorIndex, workstream string, f *Flag, now time.Time) AdvisorAsk {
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
		part := advisorSlicePart{ID: sl.ID, Title: sl.Title, Repo: sl.Repo, Status: string(sl.Status), Criteria: sl.Criteria, Approvers: len(sl.Approvers), Notes: sl.Notes,
			AfterItems: sl.AfterItems}
		if it != nil {
			if position := slices.Index(it.Slices, sl.ID) + 1; position > 0 {
				part.Position, part.Decisions = position, advisorAnswers(it.Decisions, position)
			}
		}
		ask.Context = append(ask.Context, advisorDataPart("slice", "Slice", part, true))
	}
	if it != nil && s.approvalAskItem(f) != nil {
		if it.Amend != nil && it.Amend.Flag == f.ID {
			// An amend approval ask decides the amendment, not the plan: it.Proposal is empty once a plan is approved.
			// The amendment has its own part id, so a reader tells the two apart by the id and not by the label.
			ask.ProposalKind = AdvisorProposalAmendment
			amend := advisorAmendment{Affected: it.Amend.Affected, Changes: it.Amend.Changes, Patch: advisorProposalSlices(it.Amend.Patch, nil), Reason: it.Amend.Reason}
			ask.Context = append(ask.Context, advisorDataPart(AdvisorPartAmendment, "Proposed amendment", amend,
				len(amend.Affected) > 0 || len(amend.Changes) > 0 || len(amend.Patch) > 0 || amend.Reason != ""))
		} else {
			ask.ProposalKind = AdvisorProposalPlan
			planned := advisorProposalSlices(it.Proposal, it.ProposalDecisions)
			ask.Context = append(ask.Context, advisorDataPart(AdvisorPartProposal, "Proposed plan", planned, len(planned) > 0))
		}
	}
	if it != nil && advisorPlanAsk(f, it) {
		ask.Context = append(ask.Context, s.advisorPlanPart(it))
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
		ask.Context = append(ask.Context, advisorRefinementPart(it), s.advisorAnsweredPart(idx, f, it))
		for _, dep := range deps {
			ask.Related = append(ask.Related, s.advisorRelated(workstream, dep))
		}
		related, truncated := s.advisorRelations(idx, it, sl, deps)
		ask.Related, ask.RelatedTruncated = append(ask.Related, related...), truncated
		if it.Ref != "" {
			ask.Refs = append(ask.Refs, AdvisorRef{Kind: "item", Ref: it.Ref})
		}
		for _, id := range it.Slices {
			if other := s.Slices[id]; other != nil && other.PR != nil {
				ask.Refs = append(ask.Refs, advisorPRRef(other))
			}
		}
		if deploy := s.DeployStatusOf(it); deploy != nil {
			ask.Refs = append(ask.Refs, AdvisorRef{Kind: "deploy", State: deploy.State, Line: deploy.Line})
		}
	}
	ask.Context = append(ask.Context, s.advisorTierPolicyPart(workstream), s.advisorRulesPart(workstream, f, it, sl))
	ask.Token = advisorToken(ask, it)
	return ask
}

// advisorToken digests the ask and, when it has one, the item's criteria revision and plan-change marker: the parts
// of the basis basisMovedSince checks that the entry does not carry for a slice ask (its criteria revision is the
// slice's) or for any ask (the plan-change marker).
func advisorToken(ask AdvisorAsk, it *Item) string {
	ask.Token, ask.Delivery, ask.Recheck, ask.Retry, ask.ProposalAt = "", 0, false, false, time.Time{}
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
//
// The engine lock is held to find the eligible asks, and then for one ask at a time while it is rebuilt and its token
// hashed, so a scan over many asks the advisor was already handed does not hold up every other reader and writer. An
// offered ask is therefore judged at the state when its turn came, all at the one time the scan began; the token each
// carries is what the attach checks, so an ask that moved on meanwhile is refused there rather than attached stale.
// An ask skipped as already sent is judged on the index an earlier ask was built with (see advisorScanAsk). A scan
// that finds the advisor reconfigured or removed meanwhile stops and returns the asks it has: the host's advance and
// attach for them are refused as reconfigured.
func (e *Engine) AdvisorBatch(ctx context.Context, actor, workstream, name string, limit int) (AdvisorBatch, error) {
	if limit < 1 || limit > maxAdvisorAdvanceBatch {
		return AdvisorBatch{}, fail(CodeInvalid, "batch limit must be 1 to %d", maxAdvisorAdvanceBatch)
	}
	batch, ids, now, cursor, recheck, err := e.advisorScanStart(ctx, actor, workstream, name)
	if err != nil || len(ids) == 0 {
		return batch, err
	}
	scan := advisorScan{workstream: workstream, name: name, now: now, cursor: cursor, recheck: recheck}
	for _, id := range ids {
		if len(batch.Asks) >= limit {
			break
		}
		ask, offered, current := e.advisorScanAsk(&scan, id)
		if !current {
			break
		}
		if offered {
			batch.Asks = append(batch.Asks, ask)
		}
		if e.advisorScanStep != nil {
			e.advisorScanStep()
		}
	}
	return batch, nil
}

// advisorScan is the state a batch scan carries between the asks it rebuilds one at a time.
type advisorScan struct {
	workstream, name string
	now              time.Time
	// cursor is the advisor's cursor revision when the scan began.
	cursor  int64
	recheck time.Duration
	// idx is the workstream index the last ask was built with, and idxSeq the last event it was built after.
	idx    *advisorIndex
	idxSeq int64
}

// advisorScanStart checks the caller and returns the batch without asks, the ids of the asks eligible to be offered
// oldest raise first, and what the scan of them needs.
func (e *Engine) advisorScanStart(ctx context.Context, actor, workstream, name string) (batch AdvisorBatch, ids []string, now time.Time, cursor int64, recheck time.Duration, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	stored, err := e.state.currentAdvisor(ctx, workstream, name)
	if err != nil {
		return AdvisorBatch{}, nil, now, 0, 0, err
	}
	if actor == "" || !canContribute(e.state, e.cfg, e.state.Workstreams[workstream], actor) {
		return AdvisorBatch{}, nil, now, 0, 0, fail(CodeForbidden, "%s may not be handed the asks of advisor %s; %s", actor, name, recommenderRoles)
	}
	now = e.clock()
	batch = AdvisorBatch{SchemaVersion: AdvisorSchemaVersion, Workstream: workstream, Advisor: name, AsOf: now.UTC(), Asks: []AdvisorAsk{},
		Limits: AdvisorReplyLimits{MaxReplyBytes: MaxAdvisorReplyBytes, MaxReasonRunes: MaxRecommendationReasonRunes, MaxAnswerRunes: MaxRecommendationAnswerRunes,
			MaxMissingFacts: MaxRecommendationMissingFacts, MaxMissingFactRunes: MaxRecommendationMissingFactRunes, MaxIntegrityBytes: MaxRecommendationIntegrityBytes,
			MaxQuestions: MaxRecommendationQuestions, MaxQuestionRunes: MaxRecommendationQuestionRunes, MaxQuestionKeyRunes: MaxRecommendationQuestionKeyRunes,
			DeadlineSeconds: int(stored.TimeoutDuration() / time.Second)}}
	if len(e.events) > 0 {
		batch.AsOfSeq = e.events[len(e.events)-1].Seq
	}
	ws := e.state.Workstreams[workstream]
	if ws.RecommendationSettings().Mode == RecommendationOff {
		return batch, nil, now, 0, 0, nil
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
	for _, f := range flags {
		ids = append(ids, f.ID)
	}
	return batch, ids, now, stored.CursorRevision, stored.RecheckDuration(), nil
}

// advisorScanAsk rebuilds the ask of one flag under the engine lock and says whether the advisor is to be offered it.
// current is false when the advisor was reconfigured or removed since the scan began. An ask no longer eligible is not
// offered. The already-sent and recheck-not-due skips are decided first, on the workstream index the previous ask was
// built with, so an ask the advisor was already handed costs no walk of the workstream or of every flag however much
// the engine was written meanwhile. Only an ask that is to be offered gets the index rebuilt, when an event has been
// recorded since it was built, and is then built again and checked again on the current state, so every offer carries
// the token the attach check derives. An ask skipped on the cached index whose token has moved meanwhile is offered on
// a later round, when the scan that reaches it builds its index after the change.
func (e *Engine) advisorScanAsk(scan *advisorScan, id string) (ask AdvisorAsk, offered, current bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	ws := e.state.Workstreams[scan.workstream]
	if ws == nil || ws.Advisors[scan.name] == nil || ws.Advisors[scan.name].CursorRevision != scan.cursor {
		return AdvisorAsk{}, false, false
	}
	f := e.state.Flags[id]
	if f == nil || !e.state.advisorEligible(scan.workstream, f, scan.now) {
		return AdvisorAsk{}, false, true
	}
	tip := e.lastSeqLocked()
	if scan.idx == nil {
		scan.idx, scan.idxSeq = e.state.advisorIndex(scan.workstream), tip
	}
	ask, offered = e.advisorScanOffer(scan, ws, f)
	if !offered {
		return AdvisorAsk{}, false, true
	}
	if scan.idxSeq != tip {
		scan.idx, scan.idxSeq = e.state.advisorIndex(scan.workstream), tip
		if ask, offered = e.advisorScanOffer(scan, ws, f); !offered {
			return AdvisorAsk{}, false, true
		}
	}
	if ask.ProposalSeq > 0 {
		ask.ProposalAt = e.eventTime(ask.ProposalSeq)
	}
	return ask, true, true
}

// advisorScanOffer builds the ask of f on the scan's index and says whether it is to be offered: it is not when the
// advisor was already handed it at that token and its recheck interval has not passed. The caller holds e.mu.
func (e *Engine) advisorScanOffer(scan *advisorScan, ws *Workstream, f *Flag) (AdvisorAsk, bool) {
	ask := e.state.advisorAsk(scan.idx, scan.workstream, f, scan.now)
	mark, marked := ws.advisorSent[scan.name][f.ID]
	ask.Delivery = mark.deliveries[ask.Token] + 1
	if marked && mark.token == ask.Token {
		if scan.recheck == 0 || scan.now.Sub(mark.at) < scan.recheck {
			return AdvisorAsk{}, false
		}
		ask.Recheck = true
	}
	ask.Retry = marked && !ask.Recheck && mark.dispatched == ask.Token
	return ask, true
}

// lastSeqLocked is the last recorded event's seq, or 0. The caller holds e.mu.
func (e *Engine) lastSeqLocked() int64 {
	if len(e.events) == 0 {
		return 0
	}
	return e.events[len(e.events)-1].Seq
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
// offered again until its recheck interval passes. advisorRevision, when not zero, is the advisor's
// StoredAdvisor.CursorRevision when the batch was read: if the advisor has been reconfigured since, nothing is recorded
// and the refusal carries ReasonAdvisorReconfigured, so the asks stay offered to the advisor's current definition
// instead of being marked handed over to one that never saw them.
func (e *Engine) AdvanceAdvisor(ctx context.Context, actor, workstream, name string, advisorRevision int64, asks []AdvisorDelivered) (Result, error) {
	return e.recordAdvisorAsksAt(ctx, actor, workstream, name, advisorRevision, asks, EvAdvisorAdvanced)
}

// DispatchAdvisor records that the host is handing these asks to a command run that has not finished yet. It does not
// move the cursor, so the asks are still offered again if the run fails.
func (e *Engine) DispatchAdvisor(ctx context.Context, actor, workstream, name string, asks []AdvisorDelivered) (Result, error) {
	return e.recordAdvisorAsks(ctx, actor, workstream, name, asks, EvAdvisorDispatched)
}

// FailAdvisor records that a command run over these asks failed outright, not by timing out, so the asks wait to be
// offered again. It does not move the cursor.
func (e *Engine) FailAdvisor(ctx context.Context, actor, workstream, name string, asks []AdvisorDelivered) (Result, error) {
	return e.recordAdvisorAsks(ctx, actor, workstream, name, asks, EvAdvisorFailed)
}

// FinishAdvisor records that a command run over these asks returned a reply the host accepted, before its
// recommendations are attached. It does not move the cursor.
func (e *Engine) FinishAdvisor(ctx context.Context, actor, workstream, name string, asks []AdvisorDelivered) (Result, error) {
	return e.recordAdvisorAsks(ctx, actor, workstream, name, asks, EvAdvisorFinished)
}

func (e *Engine) recordAdvisorAsks(ctx context.Context, actor, workstream, name string, asks []AdvisorDelivered, eventType string) (Result, error) {
	return e.recordAdvisorAsksAt(ctx, actor, workstream, name, 0, asks, eventType)
}

func (e *Engine) recordAdvisorAsksAt(ctx context.Context, actor, workstream, name string, advisorRevision int64, asks []AdvisorDelivered, eventType string) (Result, error) {
	if _, scoped := ctx.Value(runGrantKey{}).(RunGrant); scoped {
		return Result{}, fail(CodeForbidden, "a run token cannot advance an advisor")
	}
	if advisorRevision < 0 {
		return Result{}, fail(CodeInvalid, "advisor_revision must not be negative")
	}
	return e.execute(ctx, actor, "", func(d *decider) error {
		stored, err := d.s.currentAdvisor(ctx, workstream, name)
		if err != nil {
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
		if advisorRevision != 0 && advisorRevision != stored.CursorRevision {
			return failReason(CodeConflict, ReasonAdvisorReconfigured, "advisor %s was reconfigured after its batch was read; its asks stay offered to the current definition", name)
		}
		d.emit(eventType, advisorAdvanced{Workstream: workstream, Name: name, Asks: asks})
		return nil
	})
}

// AdvisorReply is the recommendation an advisor command printed for one ask, after the host has checked that the
// ask was in the batch it handed that run.
type AdvisorReply struct {
	FlagID       string          `json:"flag_id"`
	Token        string          `json:"token"`
	Choice       string          `json:"choice,omitempty"`
	Answer       string          `json:"answer,omitempty"`
	Abstain      bool            `json:"abstain,omitempty"`
	MissingFacts []string        `json:"missing_facts,omitempty"`
	Questions    []OwnerQuestion `json:"questions,omitempty"`
	Confidence   string          `json:"confidence,omitempty"`
	Reason       string          `json:"reason"`
	Integrity    string          `json:"integrity,omitempty"`
}

// Check validates a reply's own shape, the checks that need no state, so a bad entry can be dropped without
// dropping its siblings. A malformed question is not checked here: it is dropped on its own, keeping the reply.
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
	return RecommendationRequest{Choice: r.Choice, Answer: r.Answer, Abstain: r.Abstain, MissingFacts: slices.Clone(r.MissingFacts),
		Questions: slices.Clone(r.Questions), Reason: r.Reason,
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

// AdvisorAttach is what the host posts to attach one reply: the reply the advisor printed, and the host's own record
// of the run it came from. AdvisorRevision is the advisor's StoredAdvisor.CursorRevision when the batch was read,
// Delivery the ask's delivery number in that batch, and Resend is RecommendationRetry for a run over the same inputs
// as an earlier run of that delivery, RecommendationRecheck for a recheck, or empty for a first run. QuestionsDropped
// counts the reply's questions the host dropped before attaching.
type AdvisorAttach struct {
	AdvisorReply
	AdvisorRevision  int64  `json:"advisor_revision"`
	Delivery         int    `json:"delivery,omitempty"`
	Resend           string `json:"resend,omitempty"`
	QuestionsDropped int    `json:"questions_dropped,omitempty"`
}

// AttachAdvisorRecommendation attaches a stored advisor's reply as the advisor's registered actor. The echoed token
// must still be the ask's current token, and the advisor's definition the one the batch was read under, so a reply
// prepared before the owner, criteria, proposal, choices, context, rules, recorded waits or the advisor's
// configuration changed is refused as stale, and a reply for an ask decided meanwhile is refused.
func (e *Engine) AttachAdvisorRecommendation(ctx context.Context, actor, requestID, workstream, name string, attach AdvisorAttach) (Result, error) {
	if _, scoped := ctx.Value(runGrantKey{}).(RunGrant); scoped {
		return Result{}, fail(CodeForbidden, "a run token cannot attach a recommendation; %s", recommenderRoles)
	}
	reply := attach.AdvisorReply
	if err := reply.Check(); err != nil {
		return Result{}, err
	}
	if attach.Delivery < 0 || attach.QuestionsDropped < 0 || (attach.Resend != "" && attach.Resend != RecommendationRetry && attach.Resend != RecommendationRecheck) {
		return Result{}, fail(CodeInvalid, "delivery and questions_dropped must not be negative and resend must be empty, %s or %s", RecommendationRetry, RecommendationRecheck)
	}
	var req RecommendationRequest
	res, err := e.execute(ctx, actor, requestID, func(d *decider) error {
		stored, err := d.s.currentAdvisor(ctx, workstream, name)
		if err != nil {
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
		token := d.s.askToken(workstream, f, d.now)
		if token != reply.Token {
			return fail(CodeConflict, "ask %s changed after the advisor was handed it; the reply is stale", f.ID)
		}
		if attach.AdvisorRevision != stored.CursorRevision {
			return failReason(CodeConflict, ReasonAdvisorReconfigured, "advisor %s was reconfigured after it was handed ask %s; the reply is stale", name, f.ID)
		}
		req = reply.request(name)
		req.Owner = f.Owner
		req.CriteriaRevision, req.ProposalRevision, _ = d.s.recommendationRevisions(f)
		return d.attachRecommendation(f.ID, req, recommendationProvenance{AskToken: token, Delivery: attach.Delivery, Resend: attach.Resend,
			QuestionsDropped: attach.QuestionsDropped})
	})
	return checkConditionReplay(res, err, actor, requestID, []string{EvRecommendationAttached}, func(payload recommendationAttached) bool {
		return payload.FlagID == reply.FlagID && payload.Advisor == name && payload.Choice == reply.Choice && payload.Answer == reply.Answer &&
			payload.Abstain == reply.Abstain && payload.Reason == reply.Reason
	})
}

// advisorMissing explains why an ask in a workstream with a stored advisor closed with no current recommendation:
// its advice went stale, a run it was dispatched to has not finished, the latest run it was dispatched to failed
// and it waits to be offered again, every run it was dispatched to finished without a recommendation for it, or it was
// never dispatched. An advisor still in flight wins over one whose run failed, and a failed run over one that
// finished, as advice could still have come, or could come when the ask is offered again.
func (s *State) advisorMissing(f *Flag, ws *Workstream) string {
	if f.recommendation != nil {
		return AdvisorMissingStale
	}
	missing := AdvisorMissingNeverSent
	for _, marks := range ws.advisorSent {
		mark, sent := marks[f.ID]
		switch {
		case !sent:
		case mark.failed:
			missing = AdvisorMissingRunFailed
		case !mark.finished:
			return AdvisorMissingInFlight
		case missing != AdvisorMissingRunFailed:
			missing = AdvisorMissingFinished
		}
	}
	return missing
}
