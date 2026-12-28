package flow

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

const (
	DeployChoiceRunAgain   = "run-again"
	DeployChoiceFixForward = "fix-forward"
	DeployChoiceRevert     = "revert"
	DeployChoiceDeployDone = "deploy-done"
	DeployChoiceDrop       = "drop"
)

var DeployChoices = []string{DeployChoiceRunAgain, DeployChoiceFixForward, DeployChoiceRevert, DeployChoiceDeployDone, DeployChoiceDrop}

var deployChoicesWithoutRunAgain = DeployChoices[1:]

// DeployFailureChoices lists the choices the failed-deploy ask flagID offers now.
func (e *Engine) DeployFailureChoices(flagID string) []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.state.deployFailureChoices(flagID)
}

func (s *State) deployFailureChoices(flagID string) []string {
	if s.deployFailureRunAgainWithdrawn(flagID) {
		return slices.Clone(deployChoicesWithoutRunAgain)
	}
	return slices.Clone(DeployChoices)
}

func (s *State) deployFailureRunAgainWithdrawn(flagID string) bool {
	return s.isDeployFailureAsk(flagID) && s.deployRunAgainWithdrawn(s.Items[s.Flags[flagID].Subject.ID])
}

func (s *State) checkDeployRunAgain(flagID string) error {
	if !s.deployFailureRunAgainWithdrawn(flagID) {
		return nil
	}
	it := s.Items[s.Flags[flagID].Subject.ID]
	repeats := "an unreadable number of"
	if !it.Deploy.repeatsUnread {
		repeats = fmt.Sprint(it.Deploy.FailedRepeats)
	}
	return fail(CodeConflict, "%s is withdrawn: the deploy of %s failed %s times in a row with the same result (%s), at release.deploy_retry_limit %d; choose %s", DeployChoiceRunAgain, it.ID, repeats, it.Deploy.Summary, s.deployRetryLimit(it), strings.Join(deployChoicesWithoutRunAgain, ", "))
}

func (e *Engine) IsDeployFailureAsk(flagID string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.state.isDeployFailureAsk(flagID)
}

func (s *State) isDeployFailureAsk(flagID string) bool {
	f := s.Flags[flagID]
	if f == nil || f.Closed || f.Ask != AskDecide || f.Subject.Kind != SubjectItem {
		return false
	}
	it := s.Items[f.Subject.ID]
	return it != nil && it.Status == ItemDeploying && it.Deploy != nil && it.Deploy.Failure == flagID
}

func (e *Engine) RaisedForFailedDeploy(flagID string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.state.raisedForFailedDeploy(flagID)
}

func (s *State) raisedForFailedDeploy(flagID string) bool {
	f := s.Flags[flagID]
	return f != nil && f.deployFailure && f.Subject.Kind == SubjectItem
}

func knownDeployChoice(choice string) bool {
	return choice == DeployChoiceFixForward || choice == DeployChoiceRevert || choice == DeployChoiceDeployDone || choice == DeployChoiceDrop
}

func (e *Engine) ResolveDeployFailure(ctx context.Context, actor, requestID, flagID, choice, text, owner string) (Result, error) {
	if _, scoped := ctx.Value(runGrantKey{}).(RunGrant); scoped {
		return Result{}, fail(CodeForbidden, "a run token cannot choose how a failed deploy continues; requires an item owner, recorded distinct approver or operator")
	}
	switch {
	case choice == "" || choice == DeployChoiceRunAgain:
		return e.ResolveFlagAsOwner(ctx, actor, requestID, flagID, text, owner)
	case !knownDeployChoice(choice):
		return Result{}, fail(CodeInvalid, "unknown deploy choice %q; use %s", choice, strings.Join(DeployChoices, ", "))
	}
	e.mu.Lock()
	failure := e.state.raisedForFailedDeploy(flagID)
	itemID := ""
	var ownerErr error
	if failure {
		itemID = e.state.Flags[flagID].Subject.ID
		ownerErr = checkDeployChoiceOwner(e.state.Flags[flagID], owner)
	}
	e.mu.Unlock()
	if !failure {
		return Result{}, fail(CodeConflict, "flag %s is not a failed-deploy ask", flagID)
	}
	if ownerErr != nil {
		return Result{}, ownerErr
	}
	ctx = e.requirePermission(ctx, "deploy-choice", Subject{Kind: SubjectItem, ID: itemID}, "")
	return e.executeChecked(ctx, actor, requestID, e.deployChoiceCheck(itemID, choice), func(d *decider) error {
		if !d.s.isDeployFailureAsk(flagID) {
			return fail(CodeConflict, "item %s has no failed deploy waiting for a decision", itemID)
		}
		if err := checkDeployChoiceOwner(d.s.Flags[flagID], owner); err != nil {
			return err
		}
		if err := checkDeployChoice(choice, text); err != nil {
			return err
		}
		return d.applyDeployChoice(d.s.Items[itemID], d.s.Flags[flagID], choice, text, "", nil)
	})
}

func (e *Engine) deployChoiceCheck(itemID, choice string) commandCheck {
	eventTypes := map[string]string{DeployChoiceFixForward: EvDeployFixForward, DeployChoiceRevert: EvDeployRevert, DeployChoiceDeployDone: EvDeployRecorded, DeployChoiceDrop: EvItemDropped}
	return commandCheck{
		precheck: func(s *State, actor string) error {
			it := s.Items[itemID]
			if it == nil {
				return errUnknown("item", itemID)
			}
			if canChooseDeployFailure(s, e.cfg, it, actor) {
				return nil
			}
			return fail(CodeForbidden, "failed-deploy choices require an item owner with an active workstream role, a distinct recorded approver or an instance operator")
		},
		matchRetry: func(events []Event, actor string) bool {
			for _, event := range events {
				if event.Actor == actor && event.Type == eventTypes[choice] && strings.Contains(string(event.Data), `"`+itemID+`"`) {
					return true
				}
			}
			return false
		},
	}
}

// FixDeploy adds a fix-forward or revert slice to an item whose failed deploy waits for a decision.
func (e *Engine) FixDeploy(ctx context.Context, actor, requestID, itemID, choice, reason string) (Result, error) {
	if _, scoped := ctx.Value(runGrantKey{}).(RunGrant); scoped {
		return Result{}, fail(CodeForbidden, "a run token cannot choose how a failed deploy continues; requires an item owner, recorded distinct approver or operator")
	}
	if choice == "" {
		choice = DeployChoiceFixForward
	}
	if choice != DeployChoiceFixForward && choice != DeployChoiceRevert {
		return Result{}, fail(CodeInvalid, "a deploy fix is %s or %s, not %q", DeployChoiceFixForward, DeployChoiceRevert, choice)
	}
	ctx = e.requirePermission(ctx, "deploy-choice", Subject{Kind: SubjectItem, ID: itemID}, "")
	return e.executeChecked(ctx, actor, requestID, e.deployChoiceCheck(itemID, choice), func(d *decider) error {
		it := d.s.Items[itemID]
		if it == nil {
			return errUnknown("item", itemID)
		}
		if it.Deploy == nil || !d.s.isDeployFailureAsk(it.Deploy.Failure) {
			return fail(CodeConflict, "item %s has no failed deploy waiting for a decision", itemID)
		}
		if err := checkDeployChoice(choice, reason); err != nil {
			return err
		}
		return d.applyDeployChoice(it, d.s.Flags[it.Deploy.Failure], choice, reason, "", nil)
	})
}

// An owner pin is a confirmation against the ask's addressee at the time it was shown; refuse it once the ask has moved, as resolveFlag does.
func checkDeployChoiceOwner(f *Flag, owner string) error {
	if owner != "" && f.Owner != owner {
		return fail(CodeConflict, "flag %s is owned by %s, not %s", f.ID, f.Owner, owner)
	}
	return nil
}

func checkDeployChoice(choice, text string) error {
	if err := checkReleaseChoiceText(choice, text); err != nil {
		return err
	}
	if choice == DeployChoiceRevert && strings.TrimSpace(text) == "" {
		return fail(CodeInvalid, "revert needs a reason")
	}
	return nil
}

func (d *decider) applyDeployChoice(it *Item, f *Flag, choice, text, owner string, audit *SlackDecisionAudit) error {
	d.markClosed(f.ID)
	d.emitChoiceAnswer(choice, flagResolved{FlagID: f.ID, Owner: owner, Answer: releaseChoiceAnswer(choice, text), Resolution: flagAnswered, SlackDecisionAudit: audit})
	if choice == DeployChoiceFixForward {
		return d.deployFixForward(it, f, text)
	}
	if choice == DeployChoiceRevert {
		return d.deployRevert(it, f, text)
	}
	if choice == DeployChoiceDeployDone {
		d.closeOpenFlags(Subject{Kind: SubjectItem, ID: it.ID}, "", "deploy finished by hand")
		d.emit(EvDeployRecorded, deployRecorded{ItemID: it.ID, By: d.actor})
		d.finishDeployed(it)
		return nil
	}
	d.closeOpenFlags(Subject{Kind: SubjectItem, ID: it.ID}, "", "item dropped")
	d.emit(EvItemDropped, itemDone{ItemID: it.ID, DroppedSlices: d.s.droppedSlices(it, ""), Reason: strings.TrimSpace(text)})
	return nil
}

type deployFixForward struct {
	ItemID   string    `json:"item_id"`
	By       string    `json:"by"`
	FlagID   string    `json:"flag_id"`
	SliceID  string    `json:"slice_id,omitempty"`
	Gate     *PlanGate `json:"gate,omitempty"`
	Title    string    `json:"title"`
	Repo     string    `json:"repo"`
	Notes    string    `json:"notes"`
	Criteria []string  `json:"criteria,omitempty"`
	Reason   string    `json:"reason"`
	Reverts  []string  `json:"reverts,omitempty"`

	OutcomeLink *OutcomeLink `json:"outcome_link,omitempty"`
}

func (d *decider) deployFixForward(it *Item, failure *Flag, text string) error {
	repo, err := d.fixForwardRepo(it, failure)
	if err != nil {
		return err
	}
	rec := it.Deploy
	var notes strings.Builder
	fmt.Fprintf(&notes, "Fix forward from the failed deploy of %s (deploy attempt %d).\n", it.Title, rec.Attempts)
	d.writeDeployFailureNotes(&notes, rec, text)
	notes.WriteString("Every earlier slice of this item has merged. Fix the failure on top of them; the item returns to Deploy when this slice merges.")
	spec := fixForwardSpec(rec.Summary, repo, notes.String())
	event := deployFixForward{
		ItemID: it.ID, By: d.actor, FlagID: failure.ID,
		Title: spec.Title, Repo: spec.Repo, Notes: spec.Notes, Criteria: spec.Criteria, Reason: text,
		OutcomeLink: hostLink(OutcomeFixedForward, it.signoffRef),
	}
	event.Gate, event.SliceID = d.fixForwardGate(it)
	d.emit(EvDeployFixForward, event)
	if event.Gate == nil {
		d.proposeFixForward(it, spec, "fix-forward")
	}
	return nil
}

func (d *decider) writeDeployFailureNotes(notes *strings.Builder, rec *DeployRecord, text string) {
	fmt.Fprintf(notes, "Deploy summary: %s\n", rec.Summary)
	if rec.Build != "" {
		fmt.Fprintf(notes, "Build: %s\n", rec.Build)
	}
	if rec.Status.Link != "" {
		fmt.Fprintf(notes, "Deploy link: %s\n", rec.Status.Link)
	}
	for _, link := range rec.Evidence {
		fmt.Fprintf(notes, "Evidence: %s\n", link)
	}
	if rec.Recommend != "" {
		fmt.Fprintf(notes, "Deploy watcher's recommendation (%s): %s\n", rec.Recommend, rec.RecommendReason)
	}
	fmt.Fprintf(notes, "Owner's text (%s): %s\n", d.actor, text)
}

func (d *decider) deployRevert(it *Item, failure *Flag, text string) error {
	repo, err := d.fixForwardRepo(it, failure)
	if err != nil {
		return err
	}
	var merged []*PR
	var reverts []string
	for i, id := range it.Slices {
		if sl := d.s.Slices[id]; sl.Status == SliceMerged && sl.PR != nil && !it.isRevertSlice(i) && !d.s.undoneByRevert(it, i) {
			merged = append(merged, sl.PR)
			reverts = append(reverts, fmt.Sprintf("%s#%d", sl.PR.Repo, sl.PR.Number))
		}
	}
	if len(merged) == 0 {
		return fail(CodeConflict, "item %s has no merged pull request to revert", it.ID)
	}
	rec := it.Deploy
	var notes strings.Builder
	fmt.Fprintf(&notes, "Revert the merged pull requests of %s after its failed deploy (deploy attempt %d).\n", it.Title, rec.Attempts)
	for _, pr := range merged {
		fmt.Fprintf(&notes, "Revert pull request: %s#%d https://github.com/%s/pull/%d", pr.Repo, pr.Number, pr.Repo, pr.Number)
		if pr.MergeCommit != "" {
			fmt.Fprintf(&notes, " (merge commit %s)", pr.MergeCommit)
		}
		notes.WriteString("\n")
	}
	d.writeDeployFailureNotes(&notes, rec, text)
	notes.WriteString("Revert every pull request listed above; the item returns to Deploy when this slice merges.")
	spec := revertSpec(rec.Summary, repo, notes.String())
	event := deployFixForward{
		ItemID: it.ID, By: d.actor, FlagID: failure.ID,
		Title: spec.Title, Repo: spec.Repo, Notes: spec.Notes, Criteria: spec.Criteria, Reason: text, Reverts: reverts,
		OutcomeLink: hostLink(OutcomeReverted, it.signoffRef),
	}
	event.Gate, event.SliceID = d.fixForwardGate(it)
	d.emit(EvDeployRevert, event)
	if event.Gate == nil {
		d.proposeFixForward(it, spec, "revert")
	}
	return nil
}

type followUp struct {
	from   int
	revert bool
}

func (it *Item) isRevertSlice(index int) bool {
	revert := false
	for _, f := range it.followUps {
		if f.from <= index {
			revert = f.revert
		}
	}
	return revert
}

// undoneByRevert reports whether a revert that starts after the slice has already merged to undo it.
// A revert whose slices were all dropped undid nothing, so the slices before it are still deployed.
func (s *State) undoneByRevert(it *Item, index int) bool {
	for k, f := range it.followUps {
		if !f.revert || f.from <= index {
			continue
		}
		end := len(it.Slices)
		if k+1 < len(it.followUps) {
			end = it.followUps[k+1].from
		}
		for j := f.from; j < end && j < len(it.Slices); j++ {
			if sl := s.Slices[it.Slices[j]]; sl != nil && sl.Status == SliceMerged {
				return true
			}
		}
	}
	return false
}

func revertSpec(summary, repo, notes string) SliceSpec {
	return SliceSpec{Title: followUpTitle("Revert: " + summary), Repo: repo, Notes: notes, Criteria: []string{"The changes of the pull requests named in the slice notes are reverted."}}
}

func (s *State) applyDeployFixForward(e Event) error {
	var p deployFixForward
	if err := json.Unmarshal(e.Data, &p); err != nil {
		return err
	}
	it := s.Items[p.ItemID]
	if it == nil || it.Deploy == nil {
		return errUnknown("item", p.ItemID)
	}
	it.recordOutcomeLink(p.OutcomeLink)
	if p.Gate != nil {
		it.followUps = append(it.followUps, followUp{from: len(it.Slices), revert: e.Type == EvDeployRevert})
		s.addFixForwardSlice(it, e, p.SliceID, p.Title, p.Repo, p.Notes, p.Criteria)
	} else {
		it.pendingRevert = e.Type == EvDeployRevert
	}
	it.Status, it.DeployRunID = ItemExecuting, ""
	it.fixedForwardDeployAttempts = it.Deploy.Attempts
	it.Deploy = nil
	return nil
}
