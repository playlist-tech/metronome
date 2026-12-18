package flow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	EvPlannedReleaseCreated   = "planned_release_created"
	EvPlannedReleaseJoined    = "planned_release_joined"
	EvReleaseProposed         = "release_proposed"
	EvPlannedReleaseStarted   = "planned_release_started"
	EvRolloutStepWoken        = "rollout_step_woken"
	EvRolloutSlotTaken        = "rollout_slot_taken"
	EvRolloutStepReported     = "rollout_step_reported"
	EvRolloutAdvanced         = "rollout_advanced"
	EvRolloutResumed          = "rollout_resumed"
	EvPlannedReleaseSignedOff = "planned_release_signed_off"
	EvPlannedReleaseAbandoned = "planned_release_abandoned"
	EvFlagCleanupFiled        = "flag_cleanup_filed"
)

const (
	PlannedReleasePlanned   = "planned"
	PlannedReleaseRolling   = "rolling_out"
	PlannedReleaseRolledOut = "rolled_out"
	PlannedReleaseDone      = "done"
	PlannedReleaseAbandoned = "abandoned"
)

const (
	RolloutObserving = "observing"
	RolloutQueued    = "queued"
	RolloutChecking  = "checking"
	RolloutPerson    = "person"
	RolloutPaused    = "paused"
)

const (
	ReleaseFinishDeploy  = "deploy"
	ReleaseFinishRelease = "release"
	defaultCleanupSoak   = 7 * 24 * time.Hour
	maxRolloutSteps      = 10
	maxObserveWindow     = 30 * 24 * time.Hour
)

type RolloutStep struct {
	Audience    string `json:"audience"`
	HealthCheck string `json:"health_check"`
	Observe     string `json:"observe"`
}

func (st RolloutStep) window() time.Duration {
	window, _ := time.ParseDuration(st.Observe)
	return window
}

type ReleaseRollout struct {
	Flag     string        `json:"flag"`
	OldPath  string        `json:"old_path"`
	Rollback string        `json:"rollback"`
	Steps    []RolloutStep `json:"steps"`
}

type ReleaseSpec struct {
	Name           string          `json:"name"`
	Owner          string          `json:"owner"`
	Hypothesis     string          `json:"hypothesis"`
	HypothesisFrom string          `json:"hypothesis_from,omitempty"`
	PlannedIn      string          `json:"planned_in,omitempty"`
	Rollout        *ReleaseRollout `json:"rollout,omitempty"`
}

type ReleaseChoice struct {
	Release string       `json:"release,omitempty"`
	New     *ReleaseSpec `json:"new,omitempty"`
	Slices  []int        `json:"slices,omitempty"`
}

type ReleaseMember struct {
	ItemID     string    `json:"item_id"`
	SliceIDs   []string  `json:"slice_ids,omitempty"`
	JoinedAt   time.Time `json:"joined_at"`
	AfterStart bool      `json:"after_start,omitempty"`
	ViaPlan    bool      `json:"via_plan,omitempty"`
}

type RolloutStepResult struct {
	Step     int       `json:"step"`
	Audience string    `json:"audience"`
	Outcome  string    `json:"outcome"`
	Summary  string    `json:"summary,omitempty"`
	Evidence string    `json:"evidence,omitempty"`
	Reason   string    `json:"reason,omitempty"`
	By       string    `json:"by"`
	At       time.Time `json:"at"`
}

type PlannedRelease struct {
	ID             string              `json:"id"`
	Workstream     string              `json:"workstream"`
	Name           string              `json:"name"`
	Owner          string              `json:"owner"`
	Hypothesis     string              `json:"hypothesis"`
	HypothesisFrom string              `json:"hypothesis_from"`
	PlannedIn      string              `json:"planned_in"`
	Rollout        *ReleaseRollout     `json:"rollout,omitempty"`
	FeatureFlag    *FeatureFlagRecord  `json:"feature_flag,omitempty"`
	Members        []ReleaseMember     `json:"members"`
	Status         string              `json:"status"`
	Step           int                 `json:"step"`
	Phase          string              `json:"phase,omitempty"`
	WakeAt         time.Time           `json:"wake_at,omitzero"`
	ExposureSince  time.Time           `json:"exposure_since,omitzero"`
	ExposureFlag   string              `json:"exposure_flag,omitempty"`
	HoldsRelease   bool                `json:"holds_release"`
	CheckingSince  time.Time           `json:"checking_since,omitzero"`
	Results        []RolloutStepResult `json:"results,omitempty"`
	CreatedAt      time.Time           `json:"created_at"`
	StartedAt      time.Time           `json:"started_at,omitzero"`
	RolledOutAt    time.Time           `json:"rolled_out_at,omitzero"`
	SignedOffAt    time.Time           `json:"signed_off_at,omitzero"`
	SignedOffBy    string              `json:"signed_off_by,omitempty"`
	SignoffNote    string              `json:"signoff_note,omitempty"`
	SignoffLink    string              `json:"signoff_link,omitempty"`
	AbandonedAt    time.Time           `json:"abandoned_at,omitzero"`
	CleanupItem    string              `json:"cleanup_item,omitempty"`
}

func (r *PlannedRelease) member(itemID string) *ReleaseMember {
	for i := range r.Members {
		if r.Members[i].ItemID == itemID {
			return &r.Members[i]
		}
	}
	return nil
}

func (r *PlannedRelease) step() RolloutStep {
	if r.Rollout == nil || r.Step >= len(r.Rollout.Steps) {
		return RolloutStep{}
	}
	return r.Rollout.Steps[r.Step]
}

func (r *PlannedRelease) started() bool { return r.Status != PlannedReleasePlanned }

func (r *PlannedRelease) closed() bool {
	return r.Status == PlannedReleaseDone || r.Status == PlannedReleaseAbandoned
}

type plannedReleaseCreated struct {
	ReleaseID  string `json:"release_id"`
	Workstream string `json:"workstream"`
	ReleaseSpec
	Members []ReleaseMember `json:"members"`
}

type plannedReleaseJoined struct {
	ReleaseID string   `json:"release_id"`
	ItemID    string   `json:"item_id"`
	SliceIDs  []string `json:"slice_ids,omitempty"`
	ViaPlan   bool     `json:"via_plan,omitempty"`
}

type releaseProposed struct {
	ItemID string        `json:"item_id"`
	RunID  string        `json:"run_id,omitempty"`
	Choice ReleaseChoice `json:"choice"`
}

type releaseRef struct {
	ReleaseID string `json:"release_id"`
	Step      int    `json:"step,omitempty"`
}

type rolloutStepWoken struct {
	ReleaseID string `json:"release_id"`
	Step      int    `json:"step"`
	TakesSlot bool   `json:"takes_slot"`
}

type rolloutStepReported struct {
	ReleaseID string `json:"release_id"`
	Next      string `json:"next"`
	RolloutStepResult
}

type plannedReleaseSignedOff struct {
	ReleaseID string   `json:"release_id"`
	Note      string   `json:"note,omitempty"`
	Link      string   `json:"link,omitempty"`
	Finished  []string `json:"finished,omitempty"`
}

type flagCleanupFiled struct {
	ReleaseID string `json:"release_id"`
	ItemID    string `json:"item_id"`
}

func releaseText(field, value string, limit int, required bool) error {
	if strings.TrimSpace(value) == "" {
		if required {
			return fail(CodeInvalid, "release %s is required", field)
		}
		return nil
	}
	if utf8.RuneCountInString(value) > limit || strings.ContainsFunc(value, unicode.IsControl) {
		return fail(CodeInvalid, "release %s must be single-line text of at most %d characters", field, limit)
	}
	if HoldsRunToken(value) {
		return fail(CodeInvalid, "release %s must not contain a run credential", field)
	}
	return nil
}

func (p ReleaseRollout) Validate() error {
	for _, field := range []struct{ name, value string }{{"rollout.flag", p.Flag}, {"rollout.old_path", p.OldPath}, {"rollout.rollback", p.Rollback}} {
		if err := releaseText(field.name, field.value, 200, true); err != nil {
			return err
		}
	}
	if len(p.Steps) == 0 || len(p.Steps) > maxRolloutSteps {
		return fail(CodeInvalid, "a rollout plan needs 1 to %d steps", maxRolloutSteps)
	}
	for i, st := range p.Steps {
		for _, field := range []struct{ name, value string }{{"audience", st.Audience}, {"health_check", st.HealthCheck}} {
			if err := releaseText(fmt.Sprintf("rollout step %d %s", i+1, field.name), field.value, 200, true); err != nil {
				return err
			}
		}
		window, err := time.ParseDuration(st.Observe)
		if err != nil || window < 0 || window > maxObserveWindow {
			return fail(CodeInvalid, "rollout step %d observe must be a duration from 0s to 720h", i+1)
		}
	}
	if !p.reachesEveryone() {
		return fail(CodeInvalid, "rollout step %d is the last step, so its audience must be everyone or 100%%, not %q", len(p.Steps), p.Steps[len(p.Steps)-1].Audience)
	}
	return nil
}

func (p ReleaseRollout) reachesEveryone() bool {
	if len(p.Steps) == 0 {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(p.Steps[len(p.Steps)-1].Audience)) {
	case "everyone", "100%":
		return true
	}
	return false
}

func (spec ReleaseSpec) Validate() error {
	for _, field := range []struct {
		name, value string
		limit       int
	}{{"name", spec.Name, 100}, {"owner", spec.Owner, 100}, {"hypothesis", spec.Hypothesis, 500}} {
		if err := releaseText(field.name, field.value, field.limit, true); err != nil {
			return err
		}
	}
	switch spec.PlannedIn {
	case "", "plan", "refine":
	default:
		return fail(CodeInvalid, "release planned_in must be refine or plan")
	}
	if spec.Rollout != nil {
		return spec.Rollout.Validate()
	}
	return nil
}

func validReleaseSettings(p PartialReleaseSettings) (string, error) {
	if p.Finish != nil && *p.Finish != ReleaseFinishDeploy && *p.Finish != ReleaseFinishRelease {
		return "release.finish", fail(CodeInvalid, "release finish must be deploy or release")
	}
	if p.RolloutPersonTiers != nil {
		switch *p.RolloutPersonTiers {
		case "none", "3", "2_and_3", "all":
		default:
			return "release.rollout_person_tiers", fail(CodeInvalid, "release rollout_person_tiers must be none, 3, 2_and_3 or all")
		}
	}
	if p.DeployRetryLimit != nil && (*p.DeployRetryLimit < 0 || *p.DeployRetryLimit > maxDeployRetryLimit) {
		return "release.deploy_retry_limit", fail(CodeInvalid, "release deploy_retry_limit must be 0 (off) or 1 to %d", maxDeployRetryLimit)
	}
	if p.CleanupSoak != nil {
		if soak, err := time.ParseDuration(*p.CleanupSoak); err != nil || soak < 0 {
			return "release.cleanup_soak", fail(CodeInvalid, "release cleanup_soak must be a nonnegative duration such as 168h")
		}
	}
	return "", nil
}

func (p ReleaseSettings) rolloutWaitsForPerson(tier int) bool {
	switch p.RolloutPersonTiers {
	case "all":
		return true
	case "2_and_3":
		return tier >= 2
	case "3":
		return tier >= 3
	default:
		return false
	}
}

func (p ReleaseSettings) cleanupSoak() time.Duration {
	if soak, err := time.ParseDuration(p.CleanupSoak); err == nil && p.CleanupSoak != "" {
		return soak
	}
	return defaultCleanupSoak
}

func (s *State) finishesWithRelease(it *Item) bool {
	if it.Status == ItemReleasing || it.HoldsRelease {
		return false
	}
	return s.plannedReleaseFinishes(it)
}

func (s *State) plannedReleaseFinishes(it *Item) bool {
	if it.PlannedRelease == "" {
		return false
	}
	release := s.PlannedReleases[it.PlannedRelease]
	ws := s.Workstreams[it.Workstream]
	return release != nil && !release.closed() && ws != nil && ws.ReleaseSettings().Finish == ReleaseFinishRelease
}

func (s *State) memberDeployed(it *Item, sliceIDs []string) bool {
	if it.Status == ItemDropped {
		return false
	}
	switch {
	case it.Status == ItemDone:
		return true
	case it.Status == ItemDeploying:
		return false
	case it.Deploy != nil:
		return it.Deploy.Verdict == VerdictDone
	case s.deployOn(it.Workstream) && it.Status != ItemAwaitingRelease && it.Status != ItemReleasing:
		return false
	}
	ids := s.liveSliceIDs(sliceIDs)
	if len(ids) == 0 {
		ids = it.Slices
	}
	merged := 0
	for _, id := range ids {
		sl := s.Slices[id]
		switch {
		case sl == nil:
			return false
		case sl.Status == SliceMerged:
			merged++
		case sl.Status != SliceDropped:
			return false
		}
	}
	return merged > 0
}

func (s *State) liveSliceIDs(ids []string) []string {
	var live []string
	for _, id := range ids {
		if sl := s.Slices[id]; sl != nil && sl.Status != SliceDropped {
			live = append(live, id)
		}
	}
	return live
}

func (s *State) releaseTier(r *PlannedRelease) int {
	tier := 0
	for _, m := range r.Members {
		if it := s.Items[m.ItemID]; it != nil && it.Status != ItemDropped {
			tier = max(tier, it.ConfirmedTier, it.PredictedTier)
		}
	}
	return tier
}

func (s *State) liveMembers(r *PlannedRelease) []ReleaseMember {
	var live []ReleaseMember
	for _, m := range r.Members {
		if it := s.Items[m.ItemID]; it != nil && it.Status != ItemDropped {
			live = append(live, m)
		}
	}
	return live
}

func (s *State) releaseReady(r *PlannedRelease) bool {
	live := s.liveMembers(r)
	if len(live) == 0 {
		return false
	}
	for _, m := range live {
		if !s.memberDeployed(s.Items[m.ItemID], m.SliceIDs) {
			return false
		}
	}
	return true
}

func (s *State) rolloutSlots(ws string) int {
	held := 0
	for _, r := range s.PlannedReleases {
		if r.HoldsRelease && (ws == "" || r.Workstream == ws) {
			held++
		}
	}
	return held
}

func (s *State) sortedPlannedReleases() []*PlannedRelease {
	out := make([]*PlannedRelease, 0, len(s.PlannedReleases))
	for _, r := range s.PlannedReleases {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return idLessFlow(out[i].ID, out[j].ID) })
	return out
}

func idLessFlow(a, b string) bool {
	if len(a) != len(b) {
		return len(a) < len(b)
	}
	return a < b
}

func (s *State) PlannedRelease(id string) (PlannedRelease, bool) {
	r := s.PlannedReleases[id]
	if r == nil {
		return PlannedRelease{}, false
	}
	return s.releaseView(r), true
}

func (s *State) PlannedReleasesIn(workstream string) []PlannedRelease {
	out := []PlannedRelease{}
	for _, r := range s.sortedPlannedReleases() {
		if workstream == "" || r.Workstream == workstream {
			out = append(out, s.releaseView(r))
		}
	}
	return out
}

// releaseView is a copy of r with the feature_flag its current members give it.
func (s *State) releaseView(r *PlannedRelease) PlannedRelease {
	c := r.clone()
	c.FeatureFlag = s.releaseFeatureFlag(r)
	return c
}

func (r *PlannedRelease) clone() PlannedRelease {
	c := *r
	c.Members = slices.Clone(r.Members)
	for i := range c.Members {
		c.Members[i].SliceIDs = slices.Clone(c.Members[i].SliceIDs)
	}
	c.Results = slices.Clone(r.Results)
	if r.Rollout != nil {
		rollout := *r.Rollout
		rollout.Steps = slices.Clone(r.Rollout.Steps)
		c.Rollout = &rollout
	}
	return c
}

func (d *decider) nextPlannedReleaseID() string {
	d.newReleases++
	return fmt.Sprintf("REL%d", len(d.s.PlannedReleases)+d.newReleases)
}

func (d *decider) joinable(r *PlannedRelease, it *Item) error {
	if it == nil {
		return fail(CodeNotFound, "unknown item")
	}
	if it.Workstream != r.Workstream {
		return fail(CodeConflict, "item %s is in workstream %s, not %s", it.ID, it.Workstream, r.Workstream)
	}
	if it.Status == ItemDropped {
		return fail(CodeConflict, "item %s is dropped", it.ID)
	}
	if it.PlannedRelease != "" {
		return fail(CodeConflict, "item %s is already in release %s", it.ID, it.PlannedRelease)
	}
	if r.closed() {
		return fail(CodeConflict, "release %s is %s", r.ID, r.Status)
	}
	if r.started() && !d.s.memberDeployed(it, nil) {
		return fail(CodeConflict, "release %s has started; only an item that is already deployed or done can join it", r.ID)
	}
	if d.s.Workstreams[it.Workstream].ReleaseSettings().Finish == ReleaseFinishRelease && (it.Status == ItemAwaitingRelease || it.Status == ItemReleasing) {
		return fail(CodeConflict, "item %s is in its own Release; it finishes there", it.ID)
	}
	return nil
}

func (d *decider) enrollable(r *PlannedRelease, it *Item) error {
	if err := d.mayEnroll(it); err != nil {
		return err
	}
	if err := d.joinable(r, it); err != nil {
		return err
	}
	if it != nil && it.ProposedRelease != nil {
		return fail(CodeConflict, "item %s has a proposed release awaiting plan approval; approve, decline, park or drop that plan before adding it to a release directly", it.ID)
	}
	return nil
}

func (d *decider) mayEnroll(it *Item) error {
	if !d.cfg.SignIn || d.cfg.isOperator(d.actor) || canActAsItemOwner(d.s, d.cfg, it, d.actor) {
		return nil
	}
	return fail(CodeForbidden, "only the owner of item %s or an instance operator can add it to a release directly; a planner tags it with the plan", it.ID)
}

func (d *decider) ownerCanAct(workstream, owner string) error {
	if !d.cfg.SignIn || canContribute(d.s, d.cfg, d.s.Workstreams[workstream], owner) {
		return nil
	}
	return fail(CodeInvalid, "release owner %s has no role in workstream %s, so could not advance, resume or sign off the release; name an owner who can", owner, workstream)
}

func (d *decider) createRelease(workstream string, spec ReleaseSpec, members []ReleaseMember) (string, error) {
	if err := spec.Validate(); err != nil {
		return "", err
	}
	if err := d.ownerCanAct(workstream, spec.Owner); err != nil {
		return "", err
	}
	if spec.PlannedIn == "" {
		spec.PlannedIn = "plan"
	}
	if spec.HypothesisFrom == "" && len(members) > 0 {
		spec.HypothesisFrom = members[0].ItemID
	}
	if !slices.ContainsFunc(members, func(m ReleaseMember) bool { return m.ItemID == spec.HypothesisFrom }) {
		return "", fail(CodeInvalid, "release hypothesis_from must name one of its items")
	}
	id := d.nextPlannedReleaseID()
	for i := range members {
		members[i].JoinedAt = d.now
	}
	d.emit(EvPlannedReleaseCreated, plannedReleaseCreated{ReleaseID: id, Workstream: workstream, ReleaseSpec: spec, Members: members})
	return id, nil
}

type CreateReleaseRequest struct {
	Workstream string   `json:"workstream"`
	Items      []string `json:"items"`
	ReleaseSpec
}

func (e *Engine) CreatePlannedRelease(ctx context.Context, actor, requestID string, req CreateReleaseRequest) (Result, error) {
	ctx = e.requirePermission(ctx, "contribute", Subject{}, req.Workstream)
	return e.execute(ctx, actor, requestID, func(d *decider) error {
		ws := d.s.Workstreams[req.Workstream]
		if ws == nil {
			return errUnknown("workstream", req.Workstream)
		}
		if len(req.Items) == 0 {
			return fail(CodeInvalid, "a release needs at least one item")
		}
		probe := &PlannedRelease{Workstream: req.Workstream, Status: PlannedReleasePlanned}
		var members []ReleaseMember
		for _, id := range req.Items {
			it := d.s.Items[id]
			if it == nil {
				return errUnknown("item", id)
			}
			if slices.ContainsFunc(members, func(m ReleaseMember) bool { return m.ItemID == id }) {
				return fail(CodeInvalid, "item %s is listed twice", id)
			}
			if err := d.enrollable(probe, it); err != nil {
				return err
			}
			members = append(members, ReleaseMember{ItemID: id})
		}
		spec := req.ReleaseSpec
		if spec.PlannedIn == "" {
			spec.PlannedIn = "refine"
		}
		_, err := d.createRelease(req.Workstream, spec, members)
		return err
	})
}

func (e *Engine) JoinPlannedRelease(ctx context.Context, actor, requestID, releaseID, itemID string) (Result, error) {
	ctx = e.requirePermission(ctx, "contribute", Subject{Kind: SubjectItem, ID: itemID}, "")
	return e.execute(ctx, actor, requestID, func(d *decider) error {
		r := d.s.PlannedReleases[releaseID]
		if r == nil {
			return errUnknown("release", releaseID)
		}
		it := d.s.Items[itemID]
		if it == nil {
			return errUnknown("item", itemID)
		}
		if err := d.enrollable(r, it); err != nil {
			return err
		}
		d.emit(EvPlannedReleaseJoined, plannedReleaseJoined{ReleaseID: r.ID, ItemID: it.ID})
		return nil
	})
}

func (e *Engine) ProposeRelease(ctx context.Context, actor, requestID, itemID string, choice ReleaseChoice) (Result, error) {
	ctx = e.requirePermission(ctx, "contribute", Subject{Kind: SubjectItem, ID: itemID}, "")
	return e.execute(ctx, actor, requestID, func(d *decider) error {
		return d.proposeRelease(d.s.Items[itemID], itemID, "", choice, false)
	})
}

func (e *Engine) ProposeRunRelease(ctx context.Context, actor, requestID, runID string, choice ReleaseChoice) (Result, error) {
	ctx = e.requirePermission(ctx, "run-propose", Subject{ID: runID}, "")
	return e.execute(ctx, actor, requestID, func(d *decider) error {
		r, err := d.openRun(runID)
		if err != nil {
			return err
		}
		if r.Stage != "plan" {
			return fail(CodeConflict, "run %s is not a planning run", runID)
		}
		it := d.s.Items[r.ItemID]
		if it == nil || it.PlanRunID != r.ID {
			return fail(CodeConflict, "planning run %s no longer holds item %s", r.ID, r.ItemID)
		}
		if d.runGrant.RunID != r.ID && d.actor != r.Claimant {
			return fail(CodeForbidden, "only run %s's claimant or its run token can propose through it", r.ID)
		}
		return d.proposeRelease(it, it.ID, r.ID, choice, false)
	})
}

func (d *decider) proposeRelease(it *Item, itemID, runID string, choice ReleaseChoice, withPlan bool) error {
	if it == nil {
		return errUnknown("item", itemID)
	}
	if it.Status != ItemPlanning {
		return fail(CodeConflict, "item %s is %s; a plan tags its release while it is planning", it.ID, it.Status)
	}
	if len(it.Proposal) > 0 && !withPlan {
		return fail(CodeConflict, "item %s already has a proposed plan; tag the release before proposing, so it is reviewed with the plan", it.ID)
	}
	if (choice.Release == "") == (choice.New == nil) {
		return fail(CodeInvalid, "name an existing release or describe a new one, not both")
	}
	seen := map[int]bool{}
	for _, position := range choice.Slices {
		if position < 1 || seen[position] {
			return fail(CodeInvalid, "release slices must be distinct plan positions starting at 1")
		}
		seen[position] = true
	}
	if choice.Release != "" {
		r := d.s.PlannedReleases[choice.Release]
		if r == nil {
			return errUnknown("release", choice.Release)
		}
		if err := d.joinable(r, it); err != nil {
			return err
		}
		if r.started() {
			return fail(CodeConflict, "release %s has started; a planned item can only join a release that has not", r.ID)
		}
	} else {
		if err := choice.New.Validate(); err != nil {
			return err
		}
		if err := d.ownerCanAct(it.Workstream, choice.New.Owner); err != nil {
			return err
		}
		if choice.New.HypothesisFrom != "" && choice.New.HypothesisFrom != it.ID {
			return fail(CodeInvalid, "a release planned with %s takes its hypothesis from %s", it.ID, it.ID)
		}
		if err := d.joinable(&PlannedRelease{Workstream: it.Workstream, Status: PlannedReleasePlanned}, it); err != nil {
			return err
		}
	}
	d.emit(EvReleaseProposed, releaseProposed{ItemID: it.ID, RunID: runID, Choice: choice})
	if d.proposedReleases == nil {
		d.proposedReleases = map[string]*ReleaseChoice{}
	}
	d.proposedReleases[it.ID] = &choice
	return nil
}

func (d *decider) releaseChoice(it *Item) *ReleaseChoice {
	if choice := d.proposedReleases[it.ID]; choice != nil {
		return choice
	}
	return it.ProposedRelease
}

func (d *decider) checkProposedRelease(it *Item, specs []SliceSpec) error {
	choice := d.releaseChoice(it)
	if choice == nil {
		return nil
	}
	for _, position := range choice.Slices {
		if position > len(specs) {
			return fail(CodeInvalid, "the release tags slice %d, but the plan has %d slices", position, len(specs))
		}
	}
	return nil
}

func (d *decider) proposedReleaseRefusal(it *Item) error {
	choice := d.releaseChoice(it)
	if choice == nil || choice.New == nil {
		return nil
	}
	err := choice.New.Validate()
	if err == nil {
		return nil
	}
	message := err.Error()
	var invalid *Error
	if errors.As(err, &invalid) {
		message = invalid.Message
	}
	return fail(CodeOf(err), "plan for %s cannot be approved because its proposed release is invalid: %s; propose the plan again with a valid release", it.ID, message)
}

func (d *decider) proposedReleaseText(it *Item) string {
	return d.releaseChoiceText(it, "Approving it adds", "Approving it creates")
}

func (d *decider) releaseChoiceText(it *Item, adds, creates string) string {
	s := d.s
	choice := d.releaseChoice(it)
	if choice == nil {
		return ""
	}
	tagged := "every slice"
	if len(choice.Slices) > 0 {
		parts := make([]string, len(choice.Slices))
		for i, position := range choice.Slices {
			parts[i] = fmt.Sprint(position)
		}
		tagged = "slices " + strings.Join(parts, ", ")
	}
	if choice.Release != "" {
		name := choice.Release
		if r := s.PlannedReleases[choice.Release]; r != nil {
			name = fmt.Sprintf("%s (%s)", r.ID, r.Name)
		}
		return fmt.Sprintf(" %s %s to release %s.", adds, tagged, name)
	}
	text := fmt.Sprintf(" %s release %q owned by %s with %s; hypothesis: %s.", creates, choice.New.Name, choice.New.Owner, tagged, choice.New.Hypothesis)
	if rollout := choice.New.Rollout; rollout != nil {
		audiences := make([]string, len(rollout.Steps))
		for i, st := range rollout.Steps {
			audiences[i] = st.Audience
		}
		text += fmt.Sprintf(" Rollout of flag %s: %s; rollback: %s.", rollout.Flag, strings.Join(audiences, ", "), rollout.Rollback)
	}
	return text
}

func (d *decider) approveProposedRelease(it *Item, sliceIDs []string) {
	choice := d.releaseChoice(it)
	if choice == nil {
		return
	}
	var tagged []string
	for _, position := range choice.Slices {
		if position <= len(sliceIDs) {
			tagged = append(tagged, sliceIDs[position-1])
		}
	}
	if choice.Release != "" {
		if r := d.s.PlannedReleases[choice.Release]; r != nil && !r.started() {
			d.emit(EvPlannedReleaseJoined, plannedReleaseJoined{ReleaseID: r.ID, ItemID: it.ID, SliceIDs: tagged, ViaPlan: true})
		} else {
			d.note("release %s started or is gone; %s was not added to it", choice.Release, it.ID)
		}
		return
	}
	spec := *choice.New
	spec.HypothesisFrom = it.ID
	if _, err := d.createRelease(it.Workstream, spec, []ReleaseMember{{ItemID: it.ID, SliceIDs: tagged, ViaPlan: true}}); err != nil {
		d.note("release for %s was not created: %v", it.ID, err)
	}
}

func (s *State) checkReleaseOwner(r *PlannedRelease, cfg Config, actor string) error {
	if actor == r.Owner || cfg.isOperator(actor) {
		return nil
	}
	return fail(CodeForbidden, "only release owner %s or an instance operator can do this for release %s", r.Owner, r.ID)
}

func (e *Engine) releaseCommand(ctx context.Context, actor, requestID, releaseID string, owner bool, fn func(d *decider, r *PlannedRelease) error) (Result, error) {
	workstream := ""
	e.View(func(s *State) {
		if r := s.PlannedReleases[releaseID]; r != nil {
			workstream = r.Workstream
		}
	})
	if workstream == "" {
		return Result{}, errUnknown("release", releaseID)
	}
	ctx = e.requirePermission(ctx, "contribute", Subject{}, workstream)
	return e.execute(ctx, actor, requestID, func(d *decider) error {
		r := d.s.PlannedReleases[releaseID]
		if r == nil {
			return errUnknown("release", releaseID)
		}
		if owner {
			if err := d.s.checkReleaseOwner(r, d.cfg, actor); err != nil {
				return err
			}
		}
		return fn(d, r)
	})
}

type RolloutReport struct {
	Step     int    `json:"step"`
	Outcome  string `json:"outcome"`
	Summary  string `json:"summary,omitempty"`
	Evidence string `json:"evidence,omitempty"`
	Reason   string `json:"reason,omitempty"`
}

func (p RolloutReport) Validate() error {
	for _, field := range []struct{ name, value string }{{"summary", p.Summary}, {"evidence", p.Evidence}, {"reason", p.Reason}} {
		if err := releaseText(field.name, field.value, 500, false); err != nil {
			return err
		}
	}
	switch p.Outcome {
	case "passed":
		if strings.TrimSpace(p.Summary) == "" || !evidenceURL(p.Evidence) {
			return fail(CodeInvalid, "a passed health check needs a summary and an absolute HTTP(S) evidence URL without credentials")
		}
	case "failed":
		if strings.TrimSpace(p.Reason) == "" {
			return fail(CodeInvalid, "a failed health check needs a reason")
		}
		if p.Evidence != "" && !evidenceURL(p.Evidence) {
			return fail(CodeInvalid, "health check evidence must be an absolute HTTP(S) URL without credentials")
		}
	default:
		return fail(CodeInvalid, "health check outcome must be passed or failed")
	}
	return nil
}

func evidenceURL(raw string) bool {
	evidence, err := url.Parse(raw)
	return err == nil && evidence.Hostname() != "" && evidence.User == nil && (evidence.Scheme == "https" || evidence.Scheme == "http")
}

func (d *decider) mayReportRollout(ctx context.Context, r *PlannedRelease) error {
	ws := d.s.Workstreams[r.Workstream]
	if isLocalLoop(ctx) || d.actor == r.Owner || d.cfg.isOperator(d.actor) || (ws != nil && slices.Contains(ws.Owners, d.actor)) {
		return nil
	}
	return fail(CodeForbidden, "only release owner %s, a workstream owner or an instance operator can report health checks for release %s", r.Owner, r.ID)
}

func (e *Engine) ReportRolloutStep(ctx context.Context, actor, requestID, releaseID string, report RolloutReport) (Result, error) {
	return e.releaseCommand(ctx, actor, requestID, releaseID, false, func(d *decider, r *PlannedRelease) error {
		if err := d.mayReportRollout(ctx, r); err != nil {
			return err
		}
		if err := report.Validate(); err != nil {
			return err
		}
		if r.Status != PlannedReleaseRolling || r.Phase != RolloutChecking {
			return fail(CodeConflict, "release %s is not checking a rollout step (it is %s %s)", r.ID, r.Status, r.Phase)
		}
		if report.Step != r.Step+1 {
			return fail(CodeConflict, "release %s is checking step %d, not %d", r.ID, r.Step+1, report.Step)
		}
		next := RolloutPaused
		if report.Outcome == "passed" {
			report.Reason = ""
			switch {
			case r.Step+1 >= len(r.Rollout.Steps):
				next = PlannedReleaseRolledOut
			case d.s.Workstreams[r.Workstream].ReleaseSettings().rolloutWaitsForPerson(d.s.releaseTier(r)):
				next = RolloutPerson
			default:
				next = RolloutObserving
			}
		} else {
			report.Summary = ""
		}
		d.emit(EvRolloutStepReported, rolloutStepReported{ReleaseID: r.ID, Next: next, RolloutStepResult: RolloutStepResult{
			Step: r.Step + 1, Audience: r.step().Audience, Outcome: report.Outcome, Summary: report.Summary, Evidence: report.Evidence, Reason: report.Reason, By: d.actor, At: d.now,
		}})
		d.fillReleaseSlot(r.Workstream)
		return nil
	})
}

func (e *Engine) AdvanceRollout(ctx context.Context, actor, requestID, releaseID string, step int) (Result, error) {
	return e.releaseCommand(ctx, actor, requestID, releaseID, true, func(d *decider, r *PlannedRelease) error {
		if r.Status != PlannedReleaseRolling || r.Phase != RolloutPerson {
			return fail(CodeConflict, "release %s is not waiting for a person to advance it", r.ID)
		}
		if step != r.Step+2 {
			return fail(CodeConflict, "release %s advances to step %d, not %d", r.ID, r.Step+2, step)
		}
		d.emit(EvRolloutAdvanced, releaseRef{ReleaseID: r.ID, Step: step})
		return nil
	})
}

func (e *Engine) ResumeRollout(ctx context.Context, actor, requestID, releaseID string, step int) (Result, error) {
	return e.releaseCommand(ctx, actor, requestID, releaseID, true, func(d *decider, r *PlannedRelease) error {
		if r.Status != PlannedReleaseRolling || r.Phase != RolloutPaused {
			return fail(CodeConflict, "release %s is not paused", r.ID)
		}
		if step != r.Step+1 {
			return fail(CodeConflict, "release %s is paused at step %d, not %d", r.ID, r.Step+1, step)
		}
		d.emit(EvRolloutResumed, releaseRef{ReleaseID: r.ID, Step: step})
		return nil
	})
}

func (e *Engine) SignOffPlannedRelease(ctx context.Context, actor, requestID, releaseID, note, link string) (Result, error) {
	return e.releaseCommand(ctx, actor, requestID, releaseID, true, func(d *decider, r *PlannedRelease) error {
		if err := releaseText("note", note, 500, false); err != nil {
			return err
		}
		if err := checkSignoffLink(link); err != nil {
			return err
		}
		if r.Status != PlannedReleaseRolledOut {
			return fail(CodeConflict, "release %s is %s; the owner signs off once the rollout completes", r.ID, r.Status)
		}
		var finishing []*Item
		for _, m := range r.Members {
			it := d.s.Items[m.ItemID]
			if it != nil && it.Status != ItemDone && it.Status != ItemDropped && d.s.memberDeployed(it, nil) {
				finishing = append(finishing, it)
			}
		}
		var refused []string
		for _, it := range finishing {
			if d.s.inItemRelease(it) && d.s.checkReleaseDoneByHand(d.cfg, it, d.actor) != nil {
				refused = append(refused, it.ID)
			}
		}
		if len(refused) > 0 {
			return fail(CodeForbidden, "release %s cannot finish %s: each is in its own Release, so only its item owner, named approver, open sign-off owner or an instance operator can finish it; have them finish it first", r.ID, strings.Join(refused, ", "))
		}
		finished := make([]string, len(finishing))
		for i, it := range finishing {
			finished[i] = it.ID
		}
		d.emit(EvPlannedReleaseSignedOff, plannedReleaseSignedOff{ReleaseID: r.ID, Note: note, Link: link, Finished: finished})
		freed := 0
		if d.releaseFinished == nil {
			d.releaseFinished = map[string]bool{}
		}
		for _, it := range finishing {
			d.releaseFinished[it.ID] = true
			if it.HoldsRelease {
				freed++
			}
			if it.ReleaseRunID != "" {
				d.emit(EvRunClosed, runClosed{RunID: it.ReleaseRunID, Reason: CloseSuperseded})
			}
			d.closeSliceReleaseRuns(it, "release "+r.ID+" signed off")
			d.closeOpenFlags(Subject{Kind: SubjectItem, ID: it.ID}, "", "release "+r.ID+" signed off")
			d.emit(EvReleaseDone, releaseDone{ItemID: it.ID, By: d.actor, PlannedRelease: r.ID, SignoffLink: link, DroppedSlices: d.s.droppedSlices(it, "")})
		}
		if freed > 0 {
			d.fillReleaseSlots(r.Workstream, d.s.Workstreams[r.Workstream].Limits().Release-d.s.StageUsage(r.Workstream).Release+freed)
		}
		return nil
	})
}

func (d *decider) finishDeployed(it *Item) {
	if d.s.finishesWithRelease(it) {
		d.awaitPlannedRelease(it)
		return
	}
	d.emit(EvItemDone, itemDone{ItemID: it.ID, DroppedSlices: d.s.droppedSlices(it, "")})
}

func (d *decider) awaitPlannedRelease(it *Item) {
	if it.HoldsRelease {
		d.emit(EvReleaseSlotFreed, itemRef{ItemID: it.ID})
	}
	d.emit(EvItemAwaitsRelease, itemRef{ItemID: it.ID})
	if it.HoldsRelease {
		d.fillReleaseSlot(it.Workstream)
	}
}

func (d *decider) releaseSlotsTakenNow(ws string) int {
	taken := d.rolloutTaken[ws]
	for _, held := range []map[string]bool{d.releaseSlotTaken, d.heldReleaseSlots} {
		for id := range held {
			if it := d.s.Items[id]; it != nil && it.Workstream == ws {
				taken++
			}
		}
	}
	return taken
}

func (d *decider) takeQueuedRolloutSlots(ws string, free int) int {
	for _, r := range d.s.sortedPlannedReleases() {
		if free <= 0 {
			break
		}
		if r.Workstream == ws && r.Status == PlannedReleaseRolling && r.Phase == RolloutQueued && !d.rolloutSlotTaken[r.ID] && len(d.s.liveMembers(r)) > 0 {
			d.takeRolloutSlot(r)
			free--
		}
	}
	return free
}

func (d *decider) takeRolloutSlot(r *PlannedRelease) {
	d.countRolloutSlot(r)
	d.emit(EvRolloutSlotTaken, releaseRef{ReleaseID: r.ID, Step: r.Step + 1})
}

func (d *decider) countRolloutSlot(r *PlannedRelease) {
	if d.rolloutTaken == nil {
		d.rolloutTaken = map[string]int{}
	}
	if d.rolloutSlotTaken == nil {
		d.rolloutSlotTaken = map[string]bool{}
	}
	d.rolloutTaken[r.Workstream]++
	d.rolloutSlotTaken[r.ID] = true
}

func (d *decider) tickPlannedReleases() {
	slotFree := func(ws string) bool {
		return !d.holdRelease && d.s.Workstreams[ws].Limits().Release-d.s.StageUsage(ws).Release-d.releaseSlotsTakenNow(ws) > 0
	}
	for _, r := range d.s.sortedPlannedReleases() {
		if r.started() && !r.closed() && len(d.s.liveMembers(r)) == 0 {
			d.emit(EvPlannedReleaseAbandoned, releaseRef{ReleaseID: r.ID})
			if r.HoldsRelease {
				d.fillReleaseSlot(r.Workstream)
			}
			continue
		}
		switch {
		case r.Status == PlannedReleasePlanned && d.s.releaseReady(r):
			d.emit(EvPlannedReleaseStarted, releaseRef{ReleaseID: r.ID})
		case r.Status == PlannedReleaseRolling && r.Phase == RolloutObserving && !d.now.Before(r.WakeAt):
			takes := slotFree(r.Workstream)
			if takes {
				d.countRolloutSlot(r)
			}
			d.emit(EvRolloutStepWoken, rolloutStepWoken{ReleaseID: r.ID, Step: r.Step + 1, TakesSlot: takes})
		case r.Status == PlannedReleaseRolling && r.Phase == RolloutExposure && (!d.s.Workstreams[r.Workstream].FeatureFlagSettings().exposureWaits() || d.s.rolloutExposureReached(r)):
			d.closeRolloutExposureAsk(r)
			d.emit(EvRolloutExposureReached, rolloutExposureEvent{ReleaseID: r.ID, Step: r.Step + 1})
		case r.Status == PlannedReleaseRolling && r.Phase == RolloutExposure:
			d.tickRolloutExposure(r)
		case r.Status == PlannedReleaseRolling && r.Phase == RolloutQueued && !d.rolloutSlotTaken[r.ID] && slotFree(r.Workstream):
			d.takeRolloutSlot(r)
		case r.Status == PlannedReleaseRolling && r.Phase == RolloutChecking && !d.now.Before(r.CheckingSince.Add(d.cfg.StallTimeout)):
			d.emit(EvRolloutStepReported, rolloutStepReported{ReleaseID: r.ID, Next: RolloutPaused, RolloutStepResult: RolloutStepResult{
				Step: r.Step + 1, Audience: r.step().Audience, Outcome: "failed", Reason: fmt.Sprintf("no health check was reported within %s", d.cfg.StallTimeout), By: SystemActor, At: d.now,
			}})
			d.fillReleaseSlot(r.Workstream)
		}
		if d.linkCreatedFlagCleanup(r) {
			continue
		}
		if r.Rollout != nil && r.Rollout.reachesEveryone() && r.CleanupItem == "" && !r.RolledOutAt.IsZero() && r.Status != PlannedReleaseAbandoned &&
			!d.now.Before(r.RolledOutAt.Add(d.s.Workstreams[r.Workstream].ReleaseSettings().cleanupSoak())) {
			d.fileFlagCleanup(r)
		}
	}
}

func (d *decider) fileFlagCleanup(r *PlannedRelease) {
	last := r.Rollout.Steps[len(r.Rollout.Steps)-1].Audience
	soak := d.s.Workstreams[r.Workstream].ReleaseSettings().cleanupSoak()
	itemID := d.addFlagCleanupItem(r.Workstream, "release:"+r.ID, r.ID+"-flag-cleanup", r.Owner, r.Rollout.Flag, r.Rollout.OldPath,
		fmt.Sprintf("Release %s (%s) reached %s on %s and soaked for %s. Remove flag %s and the old code path %s.",
			r.ID, r.Name, last, r.RolledOutAt.UTC().Format(time.RFC3339), soak, r.Rollout.Flag, r.Rollout.OldPath))
	d.emit(EvFlagCleanupFiled, flagCleanupFiled{ReleaseID: r.ID, ItemID: itemID})
}

func (d *decider) addFlagCleanupItem(workstream, source, ref, owner, flag, oldPath, intent string) string {
	rank := 1
	for _, it := range d.s.Items {
		if it.Workstream == workstream && it.Rank >= rank {
			rank = it.Rank + 1
		}
	}
	itemID := d.nextItemID()
	d.emit(EvItemAdded, itemAdded{
		Workstream:    workstream,
		Source:        source,
		ItemID:        itemID,
		Ref:           ref,
		Title:         fmt.Sprintf("Remove flag %s and the old path %s", flag, oldPath),
		Intent:        intent,
		Criteria:      []string{fmt.Sprintf("Flag %s is removed", flag), fmt.Sprintf("The old path %s is removed", oldPath)},
		Labels:        []string{"flag-cleanup"},
		Owner:         owner,
		PredictedTier: 1,
		Rank:          rank,
	})
	return itemID
}

func (s *State) applyPlannedRelease(e Event) error {
	if s.PlannedReleases == nil {
		s.PlannedReleases = map[string]*PlannedRelease{}
	}
	switch e.Type {
	case EvPlannedReleaseCreated:
		var p plannedReleaseCreated
		if err := json.Unmarshal(e.Data, &p); err != nil {
			return err
		}
		if s.PlannedReleases[p.ReleaseID] != nil {
			return fmt.Errorf("release %s already exists", p.ReleaseID)
		}
		r := &PlannedRelease{ID: p.ReleaseID, Workstream: p.Workstream, Name: p.Name, Owner: p.Owner, Hypothesis: p.Hypothesis,
			HypothesisFrom: p.HypothesisFrom, PlannedIn: p.PlannedIn, Rollout: p.Rollout, Status: PlannedReleasePlanned, CreatedAt: e.At, Members: []ReleaseMember{}}
		s.PlannedReleases[r.ID] = r
		for _, m := range p.Members {
			if err := s.addReleaseMember(r, m.ItemID, m.SliceIDs, m.ViaPlan, e.At); err != nil {
				return err
			}
		}
	case EvPlannedReleaseJoined:
		var p plannedReleaseJoined
		if err := json.Unmarshal(e.Data, &p); err != nil {
			return err
		}
		r := s.PlannedReleases[p.ReleaseID]
		if r == nil {
			return errUnknown("release", p.ReleaseID)
		}
		return s.addReleaseMember(r, p.ItemID, p.SliceIDs, p.ViaPlan, e.At)
	case EvReleaseProposed:
		var p releaseProposed
		if err := json.Unmarshal(e.Data, &p); err != nil {
			return err
		}
		it := s.Items[p.ItemID]
		if it == nil {
			return errUnknown("item", p.ItemID)
		}
		choice := p.Choice
		it.ProposedRelease = &choice
	default:
		var p rolloutStepReported
		if err := json.Unmarshal(e.Data, &p); err != nil {
			return err
		}
		r := s.PlannedReleases[p.ReleaseID]
		if r == nil {
			return errUnknown("release", p.ReleaseID)
		}
		return s.applyRollout(e, r, p)
	}
	return nil
}

func (s *State) addReleaseMember(r *PlannedRelease, itemID string, sliceIDs []string, viaPlan bool, at time.Time) error {
	it := s.Items[itemID]
	if it == nil {
		return errUnknown("item", itemID)
	}
	if r.member(itemID) != nil {
		return fmt.Errorf("item %s is already in release %s", itemID, r.ID)
	}
	r.Members = append(r.Members, ReleaseMember{ItemID: itemID, SliceIDs: slices.Clone(sliceIDs), JoinedAt: at, AfterStart: r.started(), ViaPlan: viaPlan})
	it.PlannedRelease, it.ProposedRelease = r.ID, nil
	ids := sliceIDs
	if len(ids) == 0 {
		ids = it.Slices
	}
	for _, id := range ids {
		if sl := s.Slices[id]; sl != nil {
			sl.PlannedRelease = r.ID
		}
	}
	return nil
}

func (s *State) withdrawPlannedMembership(it *Item) {
	it.ProposedRelease = nil
	r := s.PlannedReleases[it.PlannedRelease]
	if r == nil || r.started() {
		return
	}
	if m := r.member(it.ID); m == nil || !m.ViaPlan {
		return
	}
	r.Members = slices.DeleteFunc(r.Members, func(m ReleaseMember) bool { return m.ItemID == it.ID })
	it.PlannedRelease = ""
}

func (s *State) applyRollout(e Event, r *PlannedRelease, p rolloutStepReported) error {
	observe := func(step int) {
		r.Step, r.Phase, r.HoldsRelease = step, RolloutObserving, false
		r.WakeAt, r.ExposureSince, r.ExposureFlag = e.At.Add(r.step().window()), time.Time{}, ""
	}
	switch e.Type {
	case EvPlannedReleaseStarted:
		r.StartedAt = e.At
		if r.Rollout == nil {
			r.Status, r.RolledOutAt = PlannedReleaseRolledOut, e.At
			return nil
		}
		r.Status = PlannedReleaseRolling
		observe(0)
	case EvRolloutStepWoken:
		var woken rolloutStepWoken
		if err := json.Unmarshal(e.Data, &woken); err != nil {
			return err
		}
		r.Phase, r.HoldsRelease = RolloutQueued, woken.TakesSlot
		if woken.TakesSlot {
			r.Phase, r.CheckingSince = RolloutChecking, e.At
		}
	case EvRolloutSlotTaken:
		r.Phase, r.HoldsRelease, r.CheckingSince = RolloutChecking, true, e.At
	case EvRolloutStepReported:
		r.Results = append(r.Results, p.RolloutStepResult)
		r.HoldsRelease, r.CheckingSince = false, time.Time{}
		switch p.Next {
		case PlannedReleaseRolledOut:
			r.Status, r.Phase, r.WakeAt, r.RolledOutAt = PlannedReleaseRolledOut, "", time.Time{}, e.At
		case RolloutObserving:
			observe(r.Step + 1)
		default:
			r.Phase, r.WakeAt, r.ExposureSince, r.ExposureFlag = p.Next, time.Time{}, time.Time{}, ""
		}
	case EvRolloutAdvanced:
		observe(r.Step + 1)
	case EvRolloutResumed:
		observe(r.Step)
	case EvPlannedReleaseSignedOff:
		var signed plannedReleaseSignedOff
		if err := json.Unmarshal(e.Data, &signed); err != nil {
			return err
		}
		r.Status, r.SignedOffAt, r.SignedOffBy, r.SignoffNote, r.SignoffLink = PlannedReleaseDone, e.At, e.Actor, signed.Note, signed.Link
	case EvPlannedReleaseAbandoned:
		r.Status, r.Phase, r.WakeAt, r.HoldsRelease, r.CheckingSince, r.AbandonedAt = PlannedReleaseAbandoned, "", time.Time{}, false, time.Time{}, e.At
		r.ExposureSince, r.ExposureFlag = time.Time{}, ""
	case EvFlagCleanupFiled:
		var filed flagCleanupFiled
		if err := json.Unmarshal(e.Data, &filed); err != nil {
			return err
		}
		r.CleanupItem = filed.ItemID
	}
	return nil
}

type BoardReleaseMember struct {
	ID       string `json:"id"`
	ItemID   string `json:"itemId"`
	Ref      string `json:"ref"`
	Title    string `json:"title"`
	Stage    string `json:"stage"`
	Deployed bool   `json:"deployed"`
	Joined   string `json:"joined,omitempty"`
}

type BoardStageStatus struct {
	State string `json:"state"`
	Line  string `json:"line"`
	By    string `json:"by,omitempty"`
	Link  string `json:"link,omitempty"`
}

type BoardRelease struct {
	ID             string               `json:"id"`
	Name           string               `json:"name"`
	Owner          string               `json:"owner"`
	PlannedIn      string               `json:"plannedIn"`
	Hypothesis     string               `json:"hypothesis"`
	HypothesisFrom string               `json:"hypothesisFrom"`
	Members        []BoardReleaseMember `json:"members"`
	Status         BoardStageStatus     `json:"status"`
	Signoff        string               `json:"signoff,omitempty"`
}

func sliceStage(sl *Slice) string {
	switch sl.Status {
	case SliceSubmitted, SlicePROpen:
		return "Test"
	case SliceInReview, SliceApproved:
		return "Review"
	case SliceMerged:
		return "Deploy"
	default:
		return "Execute"
	}
}

func (s *State) itemStage(it *Item, sliceIDs []string) string {
	switch it.Status {
	case ItemReady, ItemShelved:
		return "Backlog"
	case ItemPlanning:
		return "Plan"
	}
	order := []string{"Execute", "Test", "Review", "Deploy"}
	stage := "Deploy"
	ids := sliceIDs
	if len(ids) == 0 {
		ids = it.Slices
	}
	for _, id := range ids {
		if sl := s.Slices[id]; sl != nil && sl.Status != SliceDropped && slices.Index(order, sliceStage(sl)) < slices.Index(order, stage) {
			stage = sliceStage(sl)
		}
	}
	return stage
}

func (s *State) BoardReleases(keptItems map[string]bool) []BoardRelease {
	var out []BoardRelease
	for _, r := range s.sortedPlannedReleases() {
		if !slices.ContainsFunc(r.Members, func(m ReleaseMember) bool { return keptItems[m.ItemID] }) {
			continue
		}
		if view, shown := s.BoardRelease(r); shown {
			out = append(out, view)
		}
	}
	return out
}

func (s *State) BoardRelease(r *PlannedRelease) (BoardRelease, bool) {
	view := BoardRelease{ID: r.ID, Name: r.Name, Owner: r.Owner, Hypothesis: r.Hypothesis, PlannedIn: "Plan", Members: []BoardReleaseMember{}}
	if r.PlannedIn == "refine" {
		view.PlannedIn = "Refine"
	}
	if from := s.Items[r.HypothesisFrom]; from != nil {
		view.HypothesisFrom = from.Ref
	}
	for _, m := range s.liveMembers(r) {
		it := s.Items[m.ItemID]
		joined := ""
		if m.AfterStart {
			joined = "joined " + m.JoinedAt.UTC().Format("2006-01-02 15:04 UTC") + ", after the release started"
		}
		if len(s.liveSliceIDs(m.SliceIDs)) == 0 {
			deployed := s.memberDeployed(it, nil)
			view.Members = append(view.Members, BoardReleaseMember{ID: it.ID, ItemID: it.ID, Ref: it.Ref, Title: it.Title, Stage: s.memberStage(it, nil, deployed), Deployed: deployed, Joined: joined})
			continue
		}
		for _, id := range m.SliceIDs {
			sl := s.Slices[id]
			if sl == nil || sl.Status == SliceDropped {
				continue
			}
			deployed := s.memberDeployed(it, []string{id})
			view.Members = append(view.Members, BoardReleaseMember{ID: sl.ID, ItemID: it.ID, Ref: it.Ref, Title: sl.Title, Stage: s.memberStage(it, []string{id}, deployed), Deployed: deployed, Joined: joined})
		}
	}
	if len(view.Members) == 0 || r.closed() {
		return view, false
	}
	view.Status = s.releaseStatus(r)
	if r.Status == PlannedReleaseRolledOut {
		view.Signoff = r.Owner
	}
	return view, true
}

func (s *State) memberStage(it *Item, sliceIDs []string, deployed bool) string {
	if deployed {
		return "Deployed"
	}
	return s.itemStage(it, sliceIDs)
}

func (s *State) releaseStatus(r *PlannedRelease) BoardStageStatus {
	var link string
	if n := len(r.Results); n > 0 {
		link = r.Results[n-1].Evidence
	}
	step := r.step()
	switch r.Status {
	case PlannedReleasePlanned:
		return BoardStageStatus{State: "queued", Line: "Starts when every member is deployed"}
	case PlannedReleaseRolledOut:
		if r.Rollout == nil {
			return BoardStageStatus{State: "needs-person", Line: fmt.Sprintf("Every member is deployed · %s signs off to finish", r.Owner), By: r.Owner, Link: link}
		}
		last := r.Rollout.Steps[len(r.Rollout.Steps)-1].Audience
		return BoardStageStatus{State: "needs-person", Line: fmt.Sprintf("Reached %s · %s signs off to finish", last, r.Owner), By: r.Owner, Link: link}
	}
	switch r.Phase {
	case RolloutQueued:
		return BoardStageStatus{State: "queued", Line: fmt.Sprintf("Flag %s on for %s · waiting for a Release slot to check health", r.Rollout.Flag, step.Audience), Link: link}
	case RolloutChecking:
		return BoardStageStatus{State: "moving", Line: fmt.Sprintf("Flag %s on for %s · checking %s", r.Rollout.Flag, step.Audience, step.HealthCheck), By: "release runner", Link: link}
	case RolloutPerson:
		next := r.Rollout.Steps[r.Step+1].Audience
		return BoardStageStatus{State: "needs-person", Line: fmt.Sprintf("%s healthy · %s advances it to %s", step.Audience, r.Owner, next), By: r.Owner, Link: link}
	case RolloutExposure:
		return BoardStageStatus{State: "moving", Line: rolloutExposureLine(r), By: "release runner", Link: link}
	case RolloutPaused:
		reason := ""
		if n := len(r.Results); n > 0 {
			reason = r.Results[n-1].Reason
		}
		return BoardStageStatus{State: "failed", Line: fmt.Sprintf("Health check failed at %s: %s · paused until %s resumes or rolls back (%s)", step.Audience, reason, r.Owner, r.Rollout.Rollback), By: r.Owner, Link: link}
	default:
		return BoardStageStatus{State: "moving", Line: fmt.Sprintf("Flag %s on for %s · observing until %s", r.Rollout.Flag, step.Audience, r.WakeAt.UTC().Format("2006-01-02 15:04 UTC")), By: "release runner", Link: link}
	}
}
