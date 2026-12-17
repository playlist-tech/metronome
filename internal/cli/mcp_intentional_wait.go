package cli

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
)

type setIntentionalWaitInput struct {
	TargetID string `json:"target_id" jsonschema:"item ID (I3) or slice ID (I3.1) whose wait is intentional"`
	Reason   string `json:"reason"`
	Revisit  string `json:"revisit" jsonschema:"date to look again: YYYY-MM-DD (midnight UTC) or an RFC 3339 time, in the future"`
}

type clearIntentionalWaitInput struct {
	TargetID string `json:"target_id" jsonschema:"item ID (I3) or slice ID (I3.1)"`
}

type intentionalWaitPin struct {
	Subject   flow.Subject
	Status    string
	RevisitAt time.Time
	Current   flow.IntentionalWait
}

func intentionalWaitTarget(ctx context.Context, client api.Client, id string) (intentionalWaitPin, string, error) {
	if strings.TrimSpace(id) == "" {
		return intentionalWaitPin{}, "", fmt.Errorf("target_id is required")
	}
	var board api.Board
	if err := client.Get(ctx, "/v1/board", &board); err != nil {
		return intentionalWaitPin{}, "", err
	}
	pin := intentionalWaitPin{Subject: criteriaSubject(id)}
	var wait *flow.IntentionalWait
	var describe string
	if pin.Subject.Kind == flow.SubjectSlice {
		sl := inboxSlice(board, id)
		if sl == nil {
			return intentionalWaitPin{}, "", fmt.Errorf("unknown slice %s", id)
		}
		pin.Status, wait = string(sl.Status), sl.IntentionalWait
		describe = fmt.Sprintf("slice %s: %q (%s)", sl.ID, sl.Title, sl.Status)
	} else {
		it := boardItem(board, id)
		if it == nil {
			return intentionalWaitPin{}, "", fmt.Errorf("unknown item %s", id)
		}
		pin.Status, wait = string(it.Status), it.IntentionalWait
		describe = fmt.Sprintf("item %s: %q (%s)", it.ID, it.Title, it.Status)
	}
	if wait != nil {
		pin.Current = *wait
	}
	return pin, describe, nil
}

func prepareSetIntentionalWait(ctx context.Context, client api.Client, _ string, input setIntentionalWaitInput) (confirmation[intentionalWaitPin], error) {
	revisit, err := parseRevisit(input.Revisit)
	if err != nil {
		return confirmation[intentionalWaitPin]{}, fmt.Errorf("revisit takes a date (YYYY-MM-DD, midnight UTC) or an RFC 3339 time")
	}
	pin, describe, err := intentionalWaitTarget(ctx, client, input.TargetID)
	if err != nil {
		return confirmation[intentionalWaitPin]{}, err
	}
	pin.RevisitAt = revisit.UTC()
	message := fmt.Sprintf("Record an intentional wait on %s?\nno_runner and submitted_no_pr raise nothing for it until %s.", describe, pin.RevisitAt.Format(time.RFC3339))
	if pin.Current.By != "" {
		message += fmt.Sprintf("\nReplaces the wait %s set until %s: %q", pin.Current.By, pin.Current.RevisitAt.UTC().Format(time.RFC3339), pin.Current.Reason)
	}
	return confirmation[intentionalWaitPin]{pin: pin, message: message, edit: "reason", value: input.Reason}, nil
}

func commitSetIntentionalWait(ctx context.Context, client api.Client, _ string, pin intentionalWaitPin, reason, nonce string) (any, error) {
	var result flow.Result
	if err := client.Post(ctx, intentionalWaitPath(pin.Subject), "mcp-confirm:"+nonce, api.IntentionalWaitRequest{Reason: reason, RevisitAt: pin.RevisitAt}, &result); err != nil {
		return nil, err
	}
	return mcpCommitResult(result), nil
}

func prepareClearIntentionalWait(ctx context.Context, client api.Client, _ string, input clearIntentionalWaitInput) (confirmation[intentionalWaitPin], error) {
	pin, describe, err := intentionalWaitTarget(ctx, client, input.TargetID)
	if err != nil {
		return confirmation[intentionalWaitPin]{}, err
	}
	if pin.Current.By == "" {
		return confirmation[intentionalWaitPin]{pin: pin, message: fmt.Sprintf("Clear the intentional wait on %s?\nNone is set, so nothing changes.", describe)}, nil
	}
	return confirmation[intentionalWaitPin]{pin: pin, message: fmt.Sprintf("Clear the intentional wait on %s?\n%s set it until %s: %q\nIts findings can raise again on the next round.",
		describe, pin.Current.By, pin.Current.RevisitAt.UTC().Format(time.RFC3339), pin.Current.Reason)}, nil
}

func commitClearIntentionalWait(ctx context.Context, client api.Client, _ string, pin intentionalWaitPin, _, nonce string) (any, error) {
	var result flow.Result
	if err := client.Post(ctx, intentionalWaitPath(pin.Subject)+"/clear", "mcp-confirm:"+nonce, struct{}{}, &result); err != nil {
		return nil, err
	}
	return mcpCommitResult(result), nil
}
