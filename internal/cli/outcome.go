package cli

import (
	"context"
	"strings"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
)

const outcomeRecordUsage = "usage: outcome record ITEM --kind KIND --ask ASK --revision N --resolution-seq SEQ --reason TEXT"

func (a *app) outcome(ctx context.Context, args []string) error {
	if len(args) == 0 || args[0] != "record" {
		return usagef(outcomeRecordUsage)
	}
	fs := newFlags("outcome record")
	kind := fs.String("kind", "", "")
	ask := fs.String("ask", "", "")
	revision := fs.Int64("revision", 0, "")
	resolution := fs.Int64("resolution-seq", 0, "")
	reason := fs.String("reason", "", "")
	positional, err := positionalArgs(fs, args[1:])
	if err != nil {
		return err
	}
	if len(positional) != 1 || *kind == "" || *ask == "" || *resolution <= 0 {
		return usagef(outcomeRecordUsage)
	}
	if strings.TrimSpace(*reason) == "" {
		return usagef("--reason is required: say why the decision's outcome is %s", *kind)
	}
	return a.post(ctx, "/v1/items/"+escapePathSegment(positional[0])+"/outcome-link", api.OutcomeLinkRequest{
		Kind:     flow.OutcomeKind(*kind),
		Decision: flow.DecisionRef{AskID: *ask, Revision: *revision, ResolutionSeq: *resolution},
		Reason:   *reason,
	})
}
