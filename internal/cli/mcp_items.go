package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type changeOwnerInput struct {
	ItemID string `json:"item_id"`
	Owner  string `json:"owner" jsonschema:"the new item owner"`
}

type fixForwardInput struct {
	ItemID string `json:"item_id"`
	Reason string `json:"reason" jsonschema:"what the new slice must fix; recorded in the slice brief with the runner's evidence"`
}

type fixDeployInput struct {
	ItemID string `json:"item_id"`
	Reason string `json:"reason" jsonschema:"what the new slice must do; recorded in the slice brief with the deploy result's summary and evidence"`
	Revert bool   `json:"revert,omitempty" jsonschema:"add a slice that reverts the item's merged pull requests instead of a fix-forward slice"`
}

type assignRunnerInput struct {
	ItemID string `json:"item_id"`
	Runner string `json:"runner" jsonschema:"the new runner"`
}

type askQuestionInput struct {
	ItemID   string       `json:"item_id,omitempty"`
	SliceID  string       `json:"slice_id,omitempty"`
	Type     flow.AskType `json:"type" jsonschema:"decide, answer, approve or verify"`
	Question string       `json:"question"`
	Owner    string       `json:"owner,omitempty" jsonschema:"defaults to the item owner"`
}

func (s *mcpSession) registerItemWrites(server *mcp.Server) {
	destructive := true
	annotations := &mcp.ToolAnnotations{DestructiveHint: &destructive}
	mcp.AddTool(server, &mcp.Tool{Name: "revise_criteria", Description: "Revise acceptance criteria as the current owner after confirmation.", Annotations: annotations}, confirmedTool(s, "revise_criteria", prepareReviseCriteria, commitReviseCriteria))
	mcp.AddTool(server, &mcp.Tool{Name: "change_owner", Description: "Change an item's owner and move their open asks after the person confirms.", Annotations: annotations},
		confirmedTool(s, "change_owner", prepareChangeOwner, commitChangeOwner))
	mcp.AddTool(server, &mcp.Tool{Name: "finish_release", Description: "Finish a release directly by hand after the person confirms, superseding any open release run. This is not the ask owner's sign_off_release.", Annotations: annotations},
		confirmedTool(s, "finish_release", prepareFinishRelease, commitFinishRelease))
	mcp.AddTool(server, &mcp.Tool{Name: "record_deploy", Description: "Record a deploy the person ran by hand after they confirm, with an optional link and note; the item finishes, and its open deploy run is superseded unless another build item still holds it, in which case the run stays open for those items.", Annotations: annotations},
		confirmedTool(s, "record_deploy", prepareRecordDeploy, commitRecordDeploy))
	mcp.AddTool(server, &mcp.Tool{Name: "fix_forward_release", Description: "Fix forward from a failed release after the person confirms: adds a follow-up slice, through the workstream's plan gate, to the same item whose brief carries the failure reason, the runner's evidence and the given reason.", Annotations: annotations},
		confirmedTool(s, "fix_forward_release", prepareFixForward, commitFixForward))
	mcp.AddTool(server, &mcp.Tool{Name: "record_outcome_link", Description: "Record by hand, after the person confirms, that a later step undid one of an item's recorded decisions (its decision_outcomes on the board), with a required reason. The link is stored marked source hand with the person's name and the reason. Item owner or instance operator.", Annotations: annotations},
		confirmedTool(s, "record_outcome_link", prepareRecordOutcomeLink, commitRecordOutcomeLink))
	mcp.AddTool(server, &mcp.Tool{Name: "fix_deploy", Description: "On a failed deploy, after the person confirms: adds one follow-up slice, through the workstream's plan gate, to the same item. It fixes forward, or with revert it reverts the item's merged pull requests; its brief carries the deploy result's summary and evidence and the given reason.", Annotations: annotations},
		confirmedTool(s, "fix_deploy", prepareFixDeploy, commitFixDeploy))
	mcp.AddTool(server, &mcp.Tool{Name: "assign_runner", Description: "Assign an item to a runner after the person confirms, without changing open runs.", Annotations: annotations},
		confirmedTool(s, "assign_runner", prepareAssignRunner, commitAssignment))
	mcp.AddTool(server, &mcp.Tool{Name: "unassign_runner", Description: "Clear an item's runner assignment after the person confirms, without changing open runs.", Annotations: annotations},
		confirmedTool(s, "unassign_runner", prepareUnassignRunner, commitAssignment))
	mcp.AddTool(server, &mcp.Tool{Name: "ask_question", Description: "Open an ask on an item or slice with an editable question after the person confirms.", Annotations: annotations},
		confirmedTool(s, "ask_question", prepareAskQuestion, commitAskQuestion))
}

func itemForConfirmation(ctx context.Context, client api.Client, itemID string) (api.Board, *flow.Item, error) {
	if strings.TrimSpace(itemID) == "" {
		return api.Board{}, nil, fmt.Errorf("item_id is required")
	}
	return boardAndPlan(ctx, client, itemID, nil)
}

func itemDescription(item *flow.Item) string {
	return fmt.Sprintf("%q (%s, %s)", item.Title, item.ID, item.Status)
}

type changeOwnerPin struct {
	ItemID        string
	Owner         string
	ExpectedOwner string
}

func prepareChangeOwner(ctx context.Context, client api.Client, _ string, input changeOwnerInput) (confirmation[changeOwnerPin], error) {
	if input.Owner == "" || !flow.ValidIdentity(input.Owner) {
		return confirmation[changeOwnerPin]{}, fmt.Errorf("a valid new owner is required")
	}
	board, item, err := itemForConfirmation(ctx, client, input.ItemID)
	if err != nil {
		return confirmation[changeOwnerPin]{}, err
	}
	if input.Owner == item.Owner {
		return confirmation[changeOwnerPin]{}, fmt.Errorf("%s already owns %s", input.Owner, item.ID)
	}
	subjects := map[flow.Subject]bool{{Kind: flow.SubjectItem, ID: item.ID}: true}
	for _, slice := range board.Slices {
		if slice.ItemID == item.ID {
			subjects[flow.Subject{Kind: flow.SubjectSlice, ID: slice.ID}] = true
		}
	}
	var asks []string
	for _, flag := range board.Flags {
		if item.IsHandAmendApprovalAsk(flag.Subject, flag.Ask) {
			continue
		}
		if !flag.Closed && flag.Owner == item.Owner && subjects[flag.Subject] {
			asks = append(asks, fmt.Sprintf("- %s on %s %s (%s): %q", flag.ID, flag.Subject.Kind, flag.Subject.ID, flag.Ask, flag.Question))
		}
	}
	slices.Sort(asks)
	if len(asks) == 0 {
		asks = []string{"None visible"}
	}
	message := fmt.Sprintf("Change owner of %s?\nCurrent owner: %s\nNew owner: %s\nOpen asks that will move:\n%s\nPending proposed actions on those asks will close as stale.",
		itemDescription(item), item.Owner, input.Owner, strings.Join(asks, "\n"))
	return confirmation[changeOwnerPin]{pin: changeOwnerPin{ItemID: item.ID, Owner: input.Owner, ExpectedOwner: item.Owner}, message: message}, nil
}

func commitChangeOwner(ctx context.Context, client api.Client, _ string, pin changeOwnerPin, _, nonce string) (any, error) {
	return postInboxAction(ctx, client, "/v1/items/"+url.PathEscape(pin.ItemID)+"/owner", nonce, api.ItemOwnerRequest{Owner: pin.Owner, ExpectedOwner: &pin.ExpectedOwner}, "")
}

type finishReleasePin struct {
	ItemID string
	Wait   flow.ReleaseWaitRef
}

func prepareFinishRelease(ctx context.Context, client api.Client, _ string, input itemInput) (confirmation[finishReleasePin], error) {
	board, item, err := itemForConfirmation(ctx, client, input.ItemID)
	if err != nil {
		return confirmation[finishReleasePin]{}, err
	}
	for _, sl := range board.Slices {
		if sl.ItemID == item.ID && sl.ReleasePending {
			return confirmation[finishReleasePin]{}, &flow.Error{Code: flow.CodeConflict, Message: fmt.Sprintf("item %s waits on the release of slice %s", item.ID, sl.ID)}
		}
	}
	if item.ReleaseWait != nil && item.ReleaseWait.Kind == "slice" {
		return confirmation[finishReleasePin]{}, &flow.Error{Code: flow.CodeConflict, Message: item.ReleaseWait.Text}
	}
	if item.Status != flow.ItemReleasing {
		return confirmation[finishReleasePin]{}, planStatusError(item, flow.ItemReleasing)
	}
	if item.ReleaseWait == nil {
		return confirmation[finishReleasePin]{}, &flow.Error{Code: flow.CodeConflict, Message: "item has no release wait"}
	}
	wait := item.ReleaseWait
	waitDescription := wait.Text
	if wait.Kind == "unclaimed" {
		waitDescription = "unclaimed. " + wait.Text
	}
	message := fmt.Sprintf("Finish release for %s by hand?\nRelease wait: %s", itemDescription(item), waitDescription)
	if last := item.LastRelease; last != nil {
		message += fmt.Sprintf("\nOutcome: %q\nSummary: %q\nEvidence: %q", last.Outcome, last.Summary, last.Evidence)
	}
	message += "\nAny open release run will be closed as superseded."
	return confirmation[finishReleasePin]{pin: finishReleasePin{ItemID: item.ID, Wait: wait.Ref()}, message: message}, nil
}

func commitFinishRelease(ctx context.Context, client api.Client, _ string, pin finishReleasePin, _, nonce string) (any, error) {
	return postInboxAction(ctx, client, "/v1/items/"+url.PathEscape(pin.ItemID)+"/release-done", nonce, api.ReleaseDoneRequest{ExpectedWait: &pin.Wait}, "")
}

type recordDeployInput struct {
	ItemID string `json:"item_id"`
	Link   string `json:"link,omitempty" jsonschema:"optional absolute HTTP(S) link to the deploy, such as the pipeline run"`
	Note   string `json:"note,omitempty" jsonschema:"optional single-line note shown with the deploy"`
}

type recordDeployPin struct {
	ItemID string
	Link   string
	Note   string
}

func prepareRecordDeploy(ctx context.Context, client api.Client, _ string, input recordDeployInput) (confirmation[recordDeployPin], error) {
	_, item, err := itemForConfirmation(ctx, client, input.ItemID)
	if err != nil {
		return confirmation[recordDeployPin]{}, err
	}
	if item.Status != flow.ItemDeploying {
		return confirmation[recordDeployPin]{}, planStatusError(item, flow.ItemDeploying)
	}
	message := fmt.Sprintf("Record that %s is deployed?\nThe deploy is recorded with your name and cannot be undone.", itemDescription(item))
	if status := item.DeployStatus; status != nil {
		message += fmt.Sprintf("\nDeploy status: %s: %q", status.State, status.Line)
	}
	if input.Link != "" {
		message += fmt.Sprintf("\nLink: %q", input.Link)
	}
	if input.Note != "" {
		message += fmt.Sprintf("\nNote: %q", input.Note)
	}
	return confirmation[recordDeployPin]{pin: recordDeployPin{ItemID: item.ID, Link: input.Link, Note: input.Note}, message: message}, nil
}

func commitRecordDeploy(ctx context.Context, client api.Client, _ string, pin recordDeployPin, _, nonce string) (any, error) {
	return postInboxAction(ctx, client, "/v1/items/"+url.PathEscape(pin.ItemID)+"/deploy-done", nonce, api.DeployDoneRequest{Link: pin.Link, Note: pin.Note}, "")
}

type fixForwardPin struct {
	ItemID string
	Reason string
}

func prepareFixForward(ctx context.Context, client api.Client, _ string, input fixForwardInput) (confirmation[fixForwardPin], error) {
	if strings.TrimSpace(input.Reason) == "" {
		return confirmation[fixForwardPin]{}, fmt.Errorf("reason is required")
	}
	_, item, err := itemForConfirmation(ctx, client, input.ItemID)
	if err != nil {
		return confirmation[fixForwardPin]{}, err
	}
	if item.Status != flow.ItemReleasing || item.ReleaseFailure == "" {
		return confirmation[fixForwardPin]{}, &flow.Error{Code: flow.CodeConflict, Message: "item has no failed release waiting for a decision"}
	}
	message := fmt.Sprintf("Fix forward from the failed release of %s?\nReason: %s", itemDescription(item), input.Reason)
	if last := item.LastRelease; last != nil {
		message += fmt.Sprintf("\nFailure: %q\nEvidence: %q", last.Reason, last.Evidence)
	}
	message += "\nA follow-up slice is added to this item through the workstream's plan gate, so it may wait for the owner to approve it, and the failure ask closes."
	return confirmation[fixForwardPin]{pin: fixForwardPin{ItemID: item.ID, Reason: input.Reason}, message: message}, nil
}

func commitFixForward(ctx context.Context, client api.Client, _ string, pin fixForwardPin, _, nonce string) (any, error) {
	return postInboxAction(ctx, client, "/v1/items/"+url.PathEscape(pin.ItemID)+"/release-fix", nonce, api.FixForwardRequest{Reason: pin.Reason}, "")
}

type recordOutcomeLinkInput struct {
	ItemID        string           `json:"item_id"`
	Kind          flow.OutcomeKind `json:"kind" jsonschema:"how the decision turned out: reopened, reversed, rolled_back, reverted or fixed_forward"`
	AskID         string           `json:"ask_id" jsonschema:"the decision's ask or flag id, as in the item's decision_outcomes"`
	Revision      int64            `json:"revision" jsonschema:"the decision's revision, as in the item's decision_outcomes"`
	ResolutionSeq int64            `json:"resolution_seq" jsonschema:"the seq of the event that recorded the decision, as in the item's decision_outcomes"`
	Reason        string           `json:"reason" jsonschema:"required: why the decision's outcome is this kind; recorded with the link and your name"`
}

type recordOutcomeLinkPin struct {
	ItemID string
	Kind   flow.OutcomeKind
	Ref    flow.DecisionRef
	Reason string
}

func prepareRecordOutcomeLink(ctx context.Context, client api.Client, _ string, input recordOutcomeLinkInput) (confirmation[recordOutcomeLinkPin], error) {
	if strings.TrimSpace(input.Reason) == "" {
		return confirmation[recordOutcomeLinkPin]{}, fmt.Errorf("reason is required")
	}
	if !slices.Contains(flow.OutcomeKinds, input.Kind) {
		return confirmation[recordOutcomeLinkPin]{}, fmt.Errorf("kind must be one of reopened, reversed, rolled_back, reverted or fixed_forward")
	}
	_, item, err := itemForConfirmation(ctx, client, input.ItemID)
	if err != nil {
		return confirmation[recordOutcomeLinkPin]{}, err
	}
	ref := flow.DecisionRef{AskID: input.AskID, Revision: input.Revision, ResolutionSeq: input.ResolutionSeq}
	var decision *flow.DecisionOutcome
	for i := range item.DecisionOutcomes {
		if item.DecisionOutcomes[i].Decision == ref {
			decision = &item.DecisionOutcomes[i]
		}
	}
	if decision == nil {
		return confirmation[recordOutcomeLinkPin]{}, &flow.Error{Code: flow.CodeConflict, Message: fmt.Sprintf("item %s has no recorded decision with ask %s, revision %d and resolution %d", item.ID, ref.AskID, ref.Revision, ref.ResolutionSeq)}
	}
	message := fmt.Sprintf("Record by hand that the %s decision on %s was %s?\nDecision: ask %s, revision %d, resolution %d (currently: %s)\nReason: %s\nThe link is recorded with your name, marked as hand-recorded, and cannot be undone.",
		decision.Kind, itemDescription(item), input.Kind, ref.AskID, ref.Revision, ref.ResolutionSeq, decision.Outcome, input.Reason)
	return confirmation[recordOutcomeLinkPin]{pin: recordOutcomeLinkPin{ItemID: item.ID, Kind: input.Kind, Ref: ref, Reason: input.Reason}, message: message}, nil
}

func commitRecordOutcomeLink(ctx context.Context, client api.Client, _ string, pin recordOutcomeLinkPin, _, nonce string) (any, error) {
	return postInboxAction(ctx, client, "/v1/items/"+url.PathEscape(pin.ItemID)+"/outcome-link", nonce, api.OutcomeLinkRequest{Kind: pin.Kind, Decision: pin.Ref, Reason: pin.Reason}, "")
}

type fixDeployPin struct {
	ItemID string
	Choice string
	Reason string
}

func prepareFixDeploy(ctx context.Context, client api.Client, _ string, input fixDeployInput) (confirmation[fixDeployPin], error) {
	if strings.TrimSpace(input.Reason) == "" {
		return confirmation[fixDeployPin]{}, fmt.Errorf("reason is required")
	}
	_, item, err := itemForConfirmation(ctx, client, input.ItemID)
	if err != nil {
		return confirmation[fixDeployPin]{}, err
	}
	if item.Status != flow.ItemDeploying || item.DeployFailure == "" {
		return confirmation[fixDeployPin]{}, &flow.Error{Code: flow.CodeConflict, Message: "item has no failed deploy waiting for a decision"}
	}
	choice, action := flow.DeployChoiceFixForward, "Fix forward from"
	if input.Revert {
		choice, action = flow.DeployChoiceRevert, "Revert the merged pull requests after"
	}
	message := fmt.Sprintf("%s the failed deploy of %s?\nReason: %s", action, itemDescription(item), input.Reason)
	if status := item.DeployStatus; status != nil {
		message += fmt.Sprintf("\nDeploy status: %s: %q", status.State, status.Line)
	}
	message += "\nA follow-up slice is added to this item through the workstream's plan gate, so it may wait for the owner to approve it, and the failure ask closes."
	return confirmation[fixDeployPin]{pin: fixDeployPin{ItemID: item.ID, Choice: choice, Reason: input.Reason}, message: message}, nil
}

func commitFixDeploy(ctx context.Context, client api.Client, _ string, pin fixDeployPin, _, nonce string) (any, error) {
	return postInboxAction(ctx, client, "/v1/items/"+url.PathEscape(pin.ItemID)+"/deploy-fix", nonce, api.DeployFixRequest{Choice: pin.Choice, Reason: pin.Reason}, "")
}

type assignmentPin struct {
	ItemID  string
	Runner  string
	Status  flow.ItemStatus
	Current *flow.Assignment
}

func prepareAssignRunner(ctx context.Context, client api.Client, _ string, input assignRunnerInput) (confirmation[assignmentPin], error) {
	if input.Runner == "" || !flow.ValidIdentity(input.Runner) {
		return confirmation[assignmentPin]{}, fmt.Errorf("a valid runner is required")
	}
	return prepareAssignment(ctx, client, input.ItemID, input.Runner)
}

func prepareUnassignRunner(ctx context.Context, client api.Client, _ string, input itemInput) (confirmation[assignmentPin], error) {
	return prepareAssignment(ctx, client, input.ItemID, "")
}

func prepareAssignment(ctx context.Context, client api.Client, itemID, runner string) (confirmation[assignmentPin], error) {
	_, item, err := itemForConfirmation(ctx, client, itemID)
	if err != nil {
		return confirmation[assignmentPin]{}, err
	}
	current, next := "none", "none (clear assignment)"
	if item.Assignment != nil {
		current = fmt.Sprintf("%s (assigned by %s)", item.Assignment.Runner, item.Assignment.By)
	}
	if runner != "" {
		next = runner
	}
	message := fmt.Sprintf("Change runner assignment for %s?\nCurrent runner: %s\nNew runner: %s\nOpen runs are not changed.", itemDescription(item), current, next)
	return confirmation[assignmentPin]{pin: assignmentPin{ItemID: item.ID, Runner: runner, Status: item.Status, Current: item.Assignment}, message: message}, nil
}

func commitAssignment(ctx context.Context, client api.Client, _ string, pin assignmentPin, _, nonce string) (any, error) {
	path := "/v1/items/" + url.PathEscape(pin.ItemID)
	if pin.Runner == "" {
		return postInboxAction(ctx, client, path+"/unassign", nonce, struct{}{}, "")
	}
	var result flow.Result
	if err := client.Post(ctx, path+"/assign", "mcp-confirm:"+nonce, api.AssignRequest{Runner: pin.Runner}, &result); err != nil {
		return nil, err
	}
	output := mcpCommitResult(result)
	if len(result.Notes) != 0 {
		output["notes"] = result.Notes
	}
	return output, nil
}

func prepareAskQuestion(ctx context.Context, client api.Client, _ string, input askQuestionInput) (confirmation[api.FlagRequest], error) {
	itemID, sliceID := strings.TrimSpace(input.ItemID), strings.TrimSpace(input.SliceID)
	if (itemID == "") == (sliceID == "") {
		return confirmation[api.FlagRequest]{}, fmt.Errorf("provide exactly one of item_id or slice_id")
	}
	if !input.Type.Valid() {
		return confirmation[api.FlagRequest]{}, fmt.Errorf("unknown ask type %q", input.Type)
	}
	if strings.TrimSpace(input.Question) == "" {
		return confirmation[api.FlagRequest]{}, fmt.Errorf("a question is required")
	}
	if input.Owner != "" && !flow.ValidIdentity(input.Owner) {
		return confirmation[api.FlagRequest]{}, fmt.Errorf("invalid ask owner")
	}
	var board api.Board
	if err := client.Get(ctx, "/v1/board", &board); err != nil {
		return confirmation[api.FlagRequest]{}, err
	}
	subject := flow.Subject{Kind: flow.SubjectItem, ID: itemID}
	var slice *flow.Slice
	if sliceID != "" {
		slice = inboxSlice(board, sliceID)
		if slice == nil {
			return confirmation[api.FlagRequest]{}, fmt.Errorf("unknown slice %s", sliceID)
		}
		itemID = slice.ItemID
		subject = flow.Subject{Kind: flow.SubjectSlice, ID: slice.ID}
	}
	item := boardItem(board, itemID)
	if item == nil {
		return confirmation[api.FlagRequest]{}, fmt.Errorf("unknown item %s", itemID)
	}
	target := "item " + itemDescription(item)
	if slice != nil {
		target = fmt.Sprintf("slice %q (%s) on %s", slice.Title, slice.ID, target)
	}
	owner := input.Owner
	if owner == "" {
		owner = item.Owner
	}
	message := fmt.Sprintf("Open an ask on %s?\nType: %s\nOwner: %s", target, input.Type, owner)
	pin := api.FlagRequest{Subject: subject, Ask: input.Type, Owner: owner}
	return confirmation[api.FlagRequest]{pin: pin, message: message, edit: "question", value: input.Question}, nil
}

func commitAskQuestion(ctx context.Context, client api.Client, _ string, pin api.FlagRequest, question, nonce string) (any, error) {
	if strings.TrimSpace(question) == "" {
		return nil, fmt.Errorf("a question is required")
	}
	pin.Question = question
	var result flow.Result
	if err := client.Post(ctx, "/v1/flags", "mcp-confirm:"+nonce, pin, &result); err != nil {
		return nil, err
	}
	output := mcpCommitResult(result)
	for _, event := range result.Events {
		if event.Type == flow.EvFlagRaised {
			var raised struct {
				FlagID string `json:"flag_id"`
			}
			if err := json.Unmarshal(event.Data, &raised); err != nil {
				return nil, err
			}
			output["ask_id"] = raised.FlagID
			output["status"] = "asked"
			break
		}
	}
	return output, nil
}

type reviseCriteriaInput struct {
	Target   string   `json:"target" jsonschema:"item or slice ID"`
	Revision *int64   `json:"revision" jsonschema:"explicit current criteria revision, initially 0"`
	Criteria []string `json:"criteria"`
	Reason   string   `json:"reason"`
}
type reviseCriteriaPin struct {
	Request flow.ReviseCriteriaRequest
	Owner   string
	Status  string
	Hold    bool
}

func prepareReviseCriteria(ctx context.Context, client api.Client, actor string, input reviseCriteriaInput) (confirmation[reviseCriteriaPin], error) {
	req := flow.ReviseCriteriaRequest{Target: criteriaSubject(input.Target), Revision: input.Revision, Criteria: input.Criteria, Reason: input.Reason}
	if err := flow.ValidateCriteriaRevision(req); err != nil {
		return confirmation[reviseCriteriaPin]{}, err
	}
	var board api.Board
	if err := client.Get(ctx, "/v1/board", &board); err != nil {
		return confirmation[reviseCriteriaPin]{}, err
	}
	var current []string
	var revision int64
	var item *flow.Item
	pin := reviseCriteriaPin{Request: req}
	if req.Target.Kind == flow.SubjectSlice {
		sl := inboxSlice(board, input.Target)
		if sl == nil {
			return confirmation[reviseCriteriaPin]{}, fmt.Errorf("unknown slice")
		}
		item = boardItem(board, sl.ItemID)
		current = sl.Criteria
		revision = sl.CriteriaRevision
		pin.Status = string(sl.Status)
		pin.Hold = sl.AmendHold
	} else {
		item = boardItem(board, input.Target)
		if item == nil {
			return confirmation[reviseCriteriaPin]{}, fmt.Errorf("unknown item")
		}
		current = item.Criteria
		revision = item.CriteriaRevision
		pin.Status = string(item.Status)
	}
	if item == nil || actor == "" || item.Owner != actor {
		return confirmation[reviseCriteriaPin]{}, &flow.Error{Code: flow.CodeForbidden, Message: "only the item owner can revise criteria"}
	}
	if revision != *req.Revision || pin.Hold || item.Status == flow.ItemDone || item.Status == flow.ItemDropped || (req.Target.Kind == flow.SubjectItem && !item.ItemCriteriaRevisable(boardItemAskHeld(board, item.ID))) || pin.Status == string(flow.SliceMerged) {
		return confirmation[reviseCriteriaPin]{}, &flow.Error{Code: flow.CodeConflict, Message: "criteria revision or target state changed"}
	}
	pin.Owner = item.Owner
	return confirmation[reviseCriteriaPin]{pin: pin, message: fmt.Sprintf("Revise criteria of %s at revision %d?\nCurrent: %q\nProposed: %q\nReason: %q", input.Target, revision, current, req.Criteria, req.Reason)}, nil
}
func commitReviseCriteria(ctx context.Context, client api.Client, actor string, pin reviseCriteriaPin, _, nonce string) (any, error) {
	fresh, err := prepareReviseCriteria(ctx, client, actor, reviseCriteriaInput{Target: pin.Request.Target.ID, Revision: pin.Request.Revision, Criteria: pin.Request.Criteria, Reason: pin.Request.Reason})
	if err != nil {
		return nil, err
	}
	if fresh.pin.Owner != pin.Owner || fresh.pin.Status != pin.Status || fresh.pin.Hold != pin.Hold {
		return nil, &flow.Error{Code: flow.CodeConflict, Message: "confirmed criteria target changed"}
	}
	return postInboxAction(ctx, client, "/v1/criteria/revise", nonce, pin.Request, "")
}
