package flow

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

const (
	ReadinessNoRunner      = "no_runner"
	ReadinessSubmittedNoPR = "submitted_no_pr"
	ReadinessNoReleasePath = "no_release_path"

	ReadinessReleaseEvidenceMissing = "release_evidence_missing"

	ReadinessProblem  = "problem"
	ReadinessDeferred = "deferred"
	ReadinessManual   = "manual"

	ReadinessItemOwner       = "item_owner"
	ReadinessApprover        = "approver"
	ReadinessWorkstreamOwner = "workstream_owner"
	ReadinessOperator        = "operator"
	ReadinessRunner          = "runner"
)

type ReadinessActor struct {
	Role string `json:"role"`
	Name string `json:"name,omitempty"`
}

// ReadinessAlert says whether flow health would notify about a case: Covered needs the matching check on, and for
// submitted_no_pr its threshold set (NoThreshold marks it on without one), and at least one valid notification target
// that fires on new findings.
type ReadinessAlert struct {
	Check        string `json:"check,omitempty"`
	Enabled      bool   `json:"enabled"`
	NoThreshold  bool   `json:"no_threshold,omitempty"`
	NotifyTarget bool   `json:"notify_target"`
	Covered      bool   `json:"covered"`
}

type ReadinessCase struct {
	Kind      string           `json:"kind"`
	Status    string           `json:"status"`
	ItemID    string           `json:"item_id"`
	Ref       string           `json:"ref,omitempty"`
	SliceID   string           `json:"slice_id,omitempty"`
	Summary   string           `json:"summary,omitempty"`
	Since     time.Time        `json:"since,omitzero"`
	WhoCanAct []ReadinessActor `json:"who_can_act"`
	Recovery  string           `json:"recovery"`
	Behind    int              `json:"behind"`
	Alert     ReadinessAlert   `json:"alert"`
	Wait      *IntentionalWait `json:"wait,omitempty"`
}

type Readiness struct {
	Workstream string          `json:"workstream"`
	At         time.Time       `json:"at,omitzero"`
	Problems   int             `json:"problems"`
	Deferred   int             `json:"deferred"`
	Manual     int             `json:"manual"`
	Cases      []ReadinessCase `json:"cases"`
}

// WorkstreamReadiness lists the workstream's work that has no viable next actor. It reads state only, whatever the
// flow-health settings, and records nothing. Instance-file dispatchers are not in state, so they are not counted.
func (e *Engine) WorkstreamReadiness(workstream string) (Readiness, error) {
	now := e.clock()
	var out Readiness
	var err error
	e.View(func(s *State) { out, err = s.readiness(e.cfg, workstream, now) })
	return out, err
}

func (s *State) WorkstreamReadiness(cfg Config, workstream string, now time.Time) (Readiness, error) {
	return s.readiness(cfg, workstream, now)
}

// Board drops the fields that read the clock, the report's time and the summaries that state how long ago a case
// started, so the board stays a function of state between events.
func (r Readiness) Board() Readiness {
	out := Readiness{Workstream: r.Workstream, Problems: r.Problems, Deferred: r.Deferred, Manual: r.Manual, Cases: make([]ReadinessCase, len(r.Cases))}
	for i, c := range r.Cases {
		c.Summary = ""
		out.Cases[i] = c
	}
	return out
}

func (s *State) readiness(cfg Config, workstream string, now time.Time) (Readiness, error) {
	ws := s.Workstreams[workstream]
	if ws == nil {
		return Readiness{}, errUnknown("workstream", workstream)
	}
	r := readinessRun{s: s, cfg: cfg, ws: ws, now: now, behind: map[string]int{}, notify: hasFlowHealthTarget(cfg, ws)}
	for _, b := range s.SliceBlockers(workstream) {
		if b.End == BlockerActionable {
			r.behind[b.Kind+" "+b.ID] = b.Behind
		}
	}
	out := Readiness{Workstream: workstream, At: now, Cases: []ReadinessCase{}}
	out.Cases = append(out.Cases, r.noRunner()...)
	out.Cases = append(out.Cases, r.submittedNoPR()...)
	out.Cases = append(out.Cases, r.noReleasePath()...)
	out.Cases = append(out.Cases, r.releaseEvidenceMissing()...)
	slices.SortStableFunc(out.Cases, func(a, b ReadinessCase) int {
		if c := a.Since.Compare(b.Since); c != 0 {
			return c
		}
		return strings.Compare(a.SliceID+" "+a.ItemID, b.SliceID+" "+b.ItemID)
	})
	for _, c := range out.Cases {
		switch c.Status {
		case ReadinessProblem:
			out.Problems++
		case ReadinessDeferred:
			out.Deferred++
		case ReadinessManual:
			out.Manual++
		}
	}
	return out, nil
}

type readinessRun struct {
	s      *State
	cfg    Config
	ws     *Workstream
	now    time.Time
	behind map[string]int
	notify bool
}

func hasFlowHealthTarget(cfg Config, ws *Workstream) bool {
	for _, t := range ws.Notify {
		valid, err := normalizeNotifyTargets(cfg, []NotifyTarget{t})
		if err == nil && len(valid) == 1 && valid[0].Fires(NotifyNewCluster) {
			return true
		}
	}
	return false
}

func (r readinessRun) alert(check string) ReadinessAlert {
	settings := r.ws.FlowHealthSettings()
	on, _ := settings.Check(check)
	noThreshold := false
	if check == FlowCheckSubmittedNoPR {
		_, threshold := settings.SubmittedNoPR.After()
		noThreshold = on.Enabled && !threshold
	}
	return ReadinessAlert{Check: check, Enabled: on.Enabled, NoThreshold: noThreshold, NotifyTarget: r.notify, Covered: on.Enabled && !noThreshold && r.notify}
}

func (r readinessRun) wait(sl *Slice, it *Item) *IntentionalWait {
	if sl != nil && sl.IntentionalWait.ActiveAt(r.now) {
		wait := *sl.IntentionalWait
		return &wait
	}
	if it.IntentionalWait.ActiveAt(r.now) {
		wait := *it.IntentionalWait
		return &wait
	}
	return nil
}

func (r readinessRun) owners() []ReadinessActor {
	var out []ReadinessActor
	for _, owner := range r.ws.Owners {
		out = append(out, ReadinessActor{Role: ReadinessWorkstreamOwner, Name: owner})
	}
	return append(out, ReadinessActor{Role: ReadinessOperator})
}

func (r readinessRun) itemCase(kind string, it *Item, sl *Slice) ReadinessCase {
	c := ReadinessCase{Kind: kind, Status: ReadinessProblem, ItemID: it.ID, Ref: it.Ref, Wait: r.wait(sl, it)}
	if sl != nil {
		c.SliceID = sl.ID
	}
	if c.Wait != nil {
		c.Status = ReadinessDeferred
	}
	return c
}

func (r readinessRun) noRunner() []ReadinessCase {
	s, name := r.s, r.ws.Name
	var out []ReadinessCase
	for _, f := range s.NoRunnerFindings(name, r.now, nil) {
		out = append(out, r.noRunnerCase(s.Slices[f.Key], f))
	}
	dispatchers, claimants := s.stageClaimants(name, StageExecute, nil)
	waiters := map[string][]string{}
	for _, b := range s.SliceBlockers(name) {
		if b.End == BlockerActionable && b.Kind == BlockerSlice {
			waiters[b.ID] = append(waiters[b.ID], b.SliceID)
		}
	}
	for _, sl := range sortedSlices(s) {
		if sl.Workstream != name || !s.intentionallyWaiting(sl, r.now) || !s.noRunnerCandidateIgnoringWait(sl, r.now) {
			continue
		}
		it := s.Items[sl.ItemID]
		if reason := stageClaimReason(it, "Execute", dispatchers, claimants); reason != "" {
			out = append(out, r.noRunnerCase(sl, s.noRunnerFinding(it, sl, reason, waiters[sl.ID])))
		}
	}
	return out
}

func (r readinessRun) noRunnerCase(sl *Slice, f FlowFinding) ReadinessCase {
	it := r.s.Items[sl.ItemID]
	c := r.itemCase(ReadinessNoRunner, it, sl)
	c.Summary, c.Since, c.Behind, c.Alert = f.Summary, f.Since, r.behind[BlockerSlice+" "+sl.ID], r.alert(FlowCheckNoRunner)
	if a := it.Assignment; a != nil {
		c.WhoCanAct = append([]ReadinessActor{{Role: ReadinessRunner, Name: a.Runner}}, r.owners()...)
		c.Recovery = fmt.Sprintf("metronome dispatcher add %s NAME --command REGISTERED_COMMAND --runner %s --assigned", r.ws.Name, a.Runner)
		return c
	}
	c.WhoCanAct = r.owners()
	c.Recovery = fmt.Sprintf("metronome dispatcher add %s NAME --command REGISTERED_COMMAND --runner RUNNER", r.ws.Name)
	return c
}

func (r readinessRun) submittedNoPR() []ReadinessCase {
	var out []ReadinessCase
	for _, sl := range r.s.submittedWithoutPR(r.ws.Name) {
		it, since := r.s.Items[sl.ItemID], r.s.sliceMoves[sl.ID].At
		c := r.itemCase(ReadinessSubmittedNoPR, it, sl)
		c.Since, c.Behind, c.Alert = since, r.behind[BlockerSlice+" "+sl.ID], r.alert(FlowCheckSubmittedNoPR)
		c.Summary = fmt.Sprintf("%s slice %d submitted %s ago on branch %q with no PR recorded", stageAgeRef(it), sl.Seq, shortDuration(r.now.Sub(since)), sl.Branch)
		if c.Behind > 0 {
			c.Summary += fmt.Sprintf("; %d waiting behind it", c.Behind)
		}
		if it.Owner != "" {
			c.WhoCanAct = append(c.WhoCanAct, ReadinessActor{Role: ReadinessItemOwner, Name: it.Owner})
		}
		c.WhoCanAct = append(c.WhoCanAct, r.owners()...)
		c.Recovery = fmt.Sprintf("open a pull request from branch %s in %s; metronome github poll records it on slice %s", sl.Branch, sl.Repo, sl.ID)
		out = append(out, c)
	}
	return out
}

func (r readinessRun) noReleasePath() []ReadinessCase {
	s, name := r.s, r.ws.Name
	if !r.ws.UsesStage(StageRelease) {
		return nil
	}
	dispatchers, claimants := s.stageClaimants(name, StageRelease, nil)
	manual := r.ws.ReleaseSettings().Manual
	var out []ReadinessCase
	for _, it := range s.itemsIn(name) {
		if !s.releaseUnclaimable(it) {
			continue
		}
		reason := stageClaimReason(it, "Release", dispatchers, claimants)
		if reason == "" {
			continue
		}
		c := r.itemCase(ReadinessNoReleasePath, it, nil)
		c.Since, c.Behind = s.itemMoves[it.ID].At, r.itemBehind(it)
		c.Alert = ReadinessAlert{NotifyTarget: r.notify}
		if manual {
			if c.Status == ReadinessProblem {
				c.Status = ReadinessManual
			}
			c.Summary = fmt.Sprintf("%s waits for release, which a person finishes: the workstream declares a manual release path", stageAgeRef(it))
			c.WhoCanAct = r.releaseDoneActors(it)
			c.Recovery = "metronome release-done " + it.ID
			if unmerged := s.unmergedSlices(it); it.Status == ItemReleasing && len(unmerged) > 0 {
				noun := "slice"
				if len(unmerged) > 1 {
					noun = "slices"
				}
				c.Recovery = fmt.Sprintf("merge the pull request of %s %s (metronome github poll records the merge); release-done refuses %s until its slices have merged, then metronome release-done %s", noun, strings.Join(unmerged, ", "), it.ID, it.ID)
				if s.releaseEvidenceStalled(it) {
					c.Recovery = fmt.Sprintf("record evidence for each acceptance criterion first (%s), since the pull request of %s %s cannot become ready without it; then merge it (metronome github poll records the merge) and run metronome release-done %s",
						strings.Join(ReleaseEvidenceCommands(it), "; "), noun, strings.Join(unmerged, ", "), it.ID)
				}
			}
			if it.Status == ItemAwaitingRelease {
				c.WhoCanAct = append(r.owners()[:len(r.ws.Owners):len(r.ws.Owners)], c.WhoCanAct...)
				c.Recovery = fmt.Sprintf("metronome workstream set %s --release %d gives it a Release slot (finishing a releasing item with metronome release-done frees one too); once it is releasing and its slices have merged, metronome release-done %s", name, r.releaseLimitFor(it), it.ID)
			}
			out = append(out, c)
			continue
		}
		c.Summary = fmt.Sprintf("%s waits for release, %s, and the workstream declares no manual release path", stageAgeRef(it), reason)
		if c.Behind > 0 {
			c.Summary += fmt.Sprintf("; %d waiting behind it", c.Behind)
		}
		if a := it.Assignment; a != nil {
			c.WhoCanAct = append([]ReadinessActor{{Role: ReadinessRunner, Name: a.Runner}}, r.owners()...)
			c.Recovery = fmt.Sprintf("metronome dispatcher add %s NAME --stage release --command REGISTERED_COMMAND --runner %s --assigned", name, a.Runner)
		} else {
			c.WhoCanAct = r.owners()
			c.Recovery = fmt.Sprintf("metronome dispatcher add %s NAME --stage release --command REGISTERED_COMMAND --runner RUNNER", name)
		}
		out = append(out, c)
	}
	return out
}

func (r readinessRun) releaseEvidenceMissing() []ReadinessCase {
	var out []ReadinessCase
	for _, it := range r.s.itemsIn(r.ws.Name) {
		if !r.s.releaseEvidenceStalled(it) {
			continue
		}
		c := r.itemCase(ReadinessReleaseEvidenceMissing, it, nil)
		c.Since, c.Behind = r.s.itemMoves[it.ID].At, r.itemBehind(it)
		c.Alert = ReadinessAlert{NotifyTarget: r.notify}
		c.Summary = fmt.Sprintf("%s holds its Release slot, but %s cannot merge until %d of %d acceptance criteria have evidence",
			stageAgeRef(it), strings.Join(r.s.unmergedSlices(it), ", "), len(it.MissingEvidence()), len(it.Criteria))
		c.WhoCanAct = r.releaseDoneActors(it)
		c.Recovery = strings.Join(ReleaseEvidenceCommands(it), "; ")
		out = append(out, c)
	}
	return out
}

// releaseLimitFor is the Release limit that gives an item awaiting release a slot when the limit is raised to it.
// Raising the limit fills free slots in the order releaseSlotClaimants gives, the one fillReleaseSlots uses, so the
// limit is the slots in use, which stay taken, plus the item's place in that order; it is above the current limit,
// since only a raise fills slots.
func (r readinessRun) releaseLimitFor(it *Item) int {
	claimants := r.s.releaseSlotClaimants(r.ws.Name, r.now, releaseSlotClaims{})
	place := slices.IndexFunc(claimants, func(c releaseSlotClaimant) bool { return c.item == it })
	if place < 0 {
		place = len(claimants)
	}
	return max(r.s.StageUsage(r.ws.Name).Release+place+1, r.ws.Limits().Release+1)
}

// unmergedSlices lists the slices of an item that have neither merged nor been dropped, which release-done refuses.
func (s *State) unmergedSlices(it *Item) []string {
	var out []string
	for _, sl := range s.itemSlices(it.ID) {
		if sl.Status != SliceMerged && sl.Status != SliceDropped {
			out = append(out, sl.ID)
		}
	}
	return out
}

func (r readinessRun) releaseDoneActors(it *Item) []ReadinessActor {
	var out []ReadinessActor
	if it.Owner != "" {
		out = append(out, ReadinessActor{Role: ReadinessItemOwner, Name: it.Owner})
	}
	if recordedDistinctApprover(it, it.Approver) {
		out = append(out, ReadinessActor{Role: ReadinessApprover, Name: it.Approver})
	}
	return append(out, ReadinessActor{Role: ReadinessOperator})
}

func (r readinessRun) itemBehind(it *Item) int {
	behind := r.behind[BlockerItem+" "+it.ID]
	for _, id := range it.Slices {
		behind += r.behind[BlockerSlice+" "+id]
	}
	return behind
}

func (s *State) itemsIn(workstream string) []*Item {
	var out []*Item
	for _, it := range s.Items {
		if it.Workstream == workstream {
			out = append(out, it)
		}
	}
	slices.SortFunc(out, func(a, b *Item) int {
		if flagIDLess(a.ID, b.ID) {
			return -1
		}
		if flagIDLess(b.ID, a.ID) {
			return 1
		}
		return 0
	})
	return out
}

// releaseUnclaimable reports whether an item waits for a Release stage claim that a release runner has to make: it
// needs release, and no release run or open ask already holds it.
func (s *State) releaseUnclaimable(it *Item) bool {
	if it.Source == FlowHealthSource || (it.Status != ItemAwaitingRelease && it.Status != ItemReleasing) || !s.releaseRequired(it) {
		return false
	}
	if run := s.Runs[it.ReleaseRunID]; run != nil && !run.Closed {
		return false
	}
	subject := Subject{Kind: SubjectItem, ID: it.ID}
	for _, flag := range s.Flags {
		if !flag.Closed && !flag.withdrawn && flag.Subject == subject {
			return false
		}
	}
	return true
}
