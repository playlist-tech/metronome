package cli

import (
	"context"
	"strings"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
)

const intentionalWaitUsage = "usage: wait ITEM|SLICE --reason TEXT --revisit YYYY-MM-DD|RFC3339\n       wait ITEM|SLICE --clear"

func parseRevisit(value string) (time.Time, error) {
	value = strings.TrimSpace(value)
	if day, err := time.Parse(time.DateOnly, value); err == nil {
		return day, nil
	}
	at, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return time.Time{}, usagef("--revisit takes a date (YYYY-MM-DD, midnight UTC) or an RFC 3339 time")
	}
	return at, nil
}

func intentionalWaitPath(subject flow.Subject) string {
	kind := "items"
	if subject.Kind == flow.SubjectSlice {
		kind = "slices"
	}
	return "/v1/" + kind + "/" + escapePathSegment(subject.ID) + "/intentional-wait"
}

func (a *app) intentionalWait(ctx context.Context, args []string) error {
	fs := newFlags("wait")
	reason := fs.String("reason", "", "")
	revisit := fs.String("revisit", "", "")
	clear := fs.Bool("clear", false, "")
	if err := parse(fs, args, 1); err != nil {
		return err
	}
	id := fs.Arg(0)
	if id == "" {
		return usagef(intentionalWaitUsage)
	}
	path := intentionalWaitPath(criteriaSubject(id))
	if *clear {
		if *reason != "" || *revisit != "" {
			return usagef("--clear takes no --reason or --revisit")
		}
		return a.post(ctx, path+"/clear", nil)
	}
	if *reason == "" || *revisit == "" {
		return usagef(intentionalWaitUsage)
	}
	at, err := parseRevisit(*revisit)
	if err != nil {
		return err
	}
	return a.post(ctx, path, api.IntentionalWaitRequest{Reason: *reason, RevisitAt: at})
}
