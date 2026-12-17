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
	DeployChoiceDeployDone = "deploy-done"
	DeployChoiceDrop       = "drop"
)

var DeployChoices = []string{DeployChoiceRunAgain, DeployChoiceFixForward, DeployChoiceDeployDone, DeployChoiceDrop}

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
	return choice == DeployChoiceFixForward || choice == DeployChoiceDeployDone || choice == DeployChoiceDrop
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
	eventTypes := map[string]string{DeployChoiceFixForward: EvDeployFixForward, DeployChoiceDeployDone: EvDeployRecorded, DeployChoiceDrop: EvItemDropped}
	check := commandCheck{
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
	return e.executeChecked(ctx, actor, requestID, check, func(d *decider) error {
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

// An owner pin is a confirmation against the ask's addressee at the time it was shown; refuse it once the ask has moved, as resolveFlag does.
func checkDeployChoiceOwner(f *Flag, owner string) error {
	if owner != "" && f.Owner != owner {
		return fail(CodeConflict, "flag %s is owned by %s, not %s", f.ID, f.Owner, owner)
	}
	return nil
}

func checkDeployChoice(choice, text string) error {
	return checkReleaseChoiceText(choice, text)
}

func (d *decider) applyDeployChoice(it *Item, f *Flag, choice, text, owner string, audit *SlackDecisionAudit) error {
	d.markClosed(f.ID)
	d.emit(EvFlagResolved, flagResolved{FlagID: f.ID, Owner: owner, Answer: releaseChoiceAnswer(choice, text), Resolution: flagAnswered, SlackDecisionAudit: audit})
	if choice == DeployChoiceFixForward {
		return d.deployFixForward(it, f, text)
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
}

func (d *decider) deployFixForward(it *Item, failure *Flag, text string) error {
	repo, err := d.fixForwardRepo(it, failure)
	if err != nil {
		return err
	}
	rec := it.Deploy
	var notes strings.Builder
	fmt.Fprintf(&notes, "Fix forward from the failed deploy of %s (deploy attempt %d).\n", it.Title, rec.Attempts)
	fmt.Fprintf(&notes, "Deploy summary: %s\n", rec.Summary)
	if rec.Build != "" {
		fmt.Fprintf(&notes, "Build: %s\n", rec.Build)
	}
	if rec.Status.Link != "" {
		fmt.Fprintf(&notes, "Deploy link: %s\n", rec.Status.Link)
	}
	for _, link := range rec.Evidence {
		fmt.Fprintf(&notes, "Evidence: %s\n", link)
	}
	fmt.Fprintf(&notes, "Owner's text (%s): %s\n", d.actor, text)
	notes.WriteString("Every earlier slice of this item has merged. Fix the failure on top of them; the item returns to Deploy when this slice merges.")
	spec := fixForwardSpec(rec.Summary, repo, notes.String())
	event := deployFixForward{
		ItemID: it.ID, By: d.actor, FlagID: failure.ID,
		Title: spec.Title, Repo: spec.Repo, Notes: spec.Notes, Criteria: spec.Criteria, Reason: text,
	}
	event.Gate, event.SliceID = d.fixForwardGate(it)
	d.emit(EvDeployFixForward, event)
	if event.Gate == nil {
		d.proposeFixForward(it, spec)
	}
	return nil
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
	if p.Gate != nil {
		s.addFixForwardSlice(it, e, p.SliceID, p.Title, p.Repo, p.Notes, p.Criteria)
	}
	it.Status, it.DeployRunID = ItemExecuting, ""
	it.fixedForwardDeployAttempts = it.Deploy.Attempts
	it.Deploy = nil
	return nil
}
