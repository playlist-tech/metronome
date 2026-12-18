package cli

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net/url"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
)

func (a *app) cycleTimes(ctx context.Context, args []string) error {
	fs := newFlags("cycle-times")
	archived := fs.Bool("archived", false, "")
	ws := fs.String("workstream", "", "")
	group := fs.String("group", "", "")
	label := fs.String("label", "", "")
	start := fs.String("start", "", "")
	end := fs.String("end", "", "")
	asJSON := fs.Bool("json", false, "")
	if err := parse(fs, args, 0); err != nil {
		return err
	}
	query := url.Values{"workstream": {*ws}}
	if *archived {
		query.Set("archived", "true")
	}
	fs.Visit(func(option *flag.Flag) {
		switch option.Name {
		case "group":
			query.Set("group", *group)
		case "label":
			query.Set("label", *label)
		case "start":
			query.Set("start", *start)
		case "end":
			query.Set("end", *end)
		}
	})
	var report api.CycleTimesReport
	if err := a.client.Get(ctx, "/v1/board/cycle-times?"+query.Encode(), &report); err != nil {
		return err
	}
	if *asJSON {
		return writeJSON(a.out, report)
	}
	return writeCycleTimes(a.out, report)
}

func writeCycleTimes(out io.Writer, report api.CycleTimesReport) error {
	bound := func(at *time.Time) string {
		if at == nil {
			return "open"
		}
		return at.Format(time.RFC3339)
	}
	fmt.Fprintf(out, "merged from %s to %s\n", bound(report.Start), bound(report.End))
	tw := tabwriter.NewWriter(out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "WORKSTREAM\tMEASURED\tEXCLUDED\tTOTAL\tWAITING ON CI\tFIXING FAILED CHECKS\tREWORK RUNS\tRERUNS\tFIXING REVIEW FEEDBACK\tFIXING BASE CONFLICTS\tWAITING FOR REVIEWER\tWAITING FOR MERGE\tOTHER\tREVIEW ROUNDS\tBASE CONFLICTS")
	for _, entry := range report.Workstreams {
		m := entry.Medians
		if m == nil {
			fmt.Fprintf(tw, "%s\t%d\t%d\t%s\n", entry.Workstream, entry.Counts.Measured, entry.Counts.Excluded, strings.Repeat("-\t", 12)+"-")
			continue
		}
		fmt.Fprintf(tw, "%s\t%d\t%d\t%ds\t%ds\t%ds\t%ds\t%ds\t%ds\t%ds\t%ds\t%ds\t%ds\t%d\t%d\n", entry.Workstream, entry.Counts.Measured, entry.Counts.Excluded,
			m.TotalSeconds, m.WaitingOnCISeconds, m.FixingFailedChecks.Seconds, m.FixingFailedChecks.ReworkRunsSeconds, m.FixingFailedChecks.RerunsSeconds,
			m.FixingReviewFeedbackSeconds, m.FixingBaseConflictsSeconds, m.WaitingForReviewerSeconds, m.WaitingForMergeSeconds, m.OtherSeconds, m.ReviewRounds, m.BaseConflicts)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	for _, entry := range report.Workstreams {
		for _, kind := range []struct {
			name   string
			events map[string]int
		}{{"missing", entry.Counts.Missing}, {"unreadable", entry.Counts.Unreadable}} {
			names := make([]string, 0, len(kind.events))
			for event := range kind.events {
				names = append(names, event)
			}
			sort.Strings(names)
			for _, event := range names {
				fmt.Fprintf(out, "%s: %d excluded, %s %s\n", entry.Workstream, kind.events[event], kind.name, event)
			}
		}
	}
	return nil
}
