package cli

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

func readinessPath(workstream string) string {
	return workstreamPath(workstream) + "/ready"
}

func (a *app) workstreamReady(ctx context.Context, args []string) error {
	fs := newFlags("workstream ready")
	asJSON := fs.Bool("json", false, "")
	if err := parse(fs, args, 1); err != nil {
		return err
	}
	var report flow.Readiness
	if err := a.client.Get(ctx, readinessPath(fs.Arg(0)), &report); err != nil {
		return err
	}
	if *asJSON {
		return writeJSON(a.out, report)
	}
	writeReadiness(a.out, report)
	return nil
}

// printReadinessAfter prints the workstream's readiness report after a setting changed, when it has anything to say.
// The setting is already recorded, so a failed read is a note rather than an error.
func (a *app) printReadinessAfter(ctx context.Context, workstream string, err error) error {
	if err != nil {
		return err
	}
	var report flow.Readiness
	if err := a.client.Get(ctx, readinessPath(workstream), &report); err != nil {
		fmt.Fprintf(a.errOut, "note readiness report unavailable: %s\n", a.redact(err.Error()))
		return nil
	}
	if len(report.Cases) > 0 {
		writeReadiness(a.out, report)
	}
	return nil
}

func writeReadiness(w io.Writer, r flow.Readiness) {
	if len(r.Cases) == 0 {
		fmt.Fprintf(w, "workstream %s ready: every queued slice, submitted slice and release has a next actor\n", r.Workstream)
		return
	}
	fmt.Fprintf(w, "workstream %s ready: %d with no next actor, %d deferred, %d manual\n", r.Workstream, r.Problems, r.Deferred, r.Manual)
	for _, c := range r.Cases {
		subject := c.ItemID
		if c.SliceID != "" {
			subject = c.SliceID
		}
		fmt.Fprintf(w, "%s %s %s: %s\n", c.Status, c.Kind, subject, c.Summary)
		if c.Wait != nil {
			fmt.Fprintf(w, "  intentional wait by %s until %s: %s\n", c.Wait.By, c.Wait.RevisitAt.UTC().Format(time.RFC3339), c.Wait.Reason)
		}
		fmt.Fprintf(w, "  who can act: %s\n", readinessActors(c.WhoCanAct))
		fmt.Fprintf(w, "  recovery: %s\n", c.Recovery)
		fmt.Fprintf(w, "  waiting behind: %d\n", c.Behind)
		fmt.Fprintf(w, "  alert: %s\n", readinessAlert(c.Alert))
	}
}

func readinessActors(actors []flow.ReadinessActor) string {
	var out []string
	for _, actor := range actors {
		role := strings.ReplaceAll(actor.Role, "_", " ")
		if actor.Name != "" {
			role += " " + actor.Name
		}
		out = append(out, role)
	}
	return dash(strings.Join(out, ", "))
}

func readinessAlert(alert flow.ReadinessAlert) string {
	if alert.Covered {
		return "covered by flow_health." + alert.Check + " and a notification target"
	}
	var parts []string
	if alert.Check == "" {
		parts = append(parts, "no flow-health check covers this case")
	} else if !alert.Enabled {
		parts = append(parts, "flow_health."+alert.Check+" is off")
	} else if alert.Check == flow.FlowCheckSubmittedNoPR && alert.NotifyTarget {
		parts = append(parts, "flow_health."+alert.Check+" has no threshold")
	}
	if !alert.NotifyTarget {
		parts = append(parts, "no valid notification target")
	}
	return "not covered: " + strings.Join(parts, "; ")
}
