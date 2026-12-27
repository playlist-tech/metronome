package cli

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
)

const advisorUsage = "usage: advisor add|set|list|remove|pause|resume WORKSTREAM [NAME]"

// advisor manages a workstream's stored advisors: commands the operator registered with kind advise that the
// server runs on open asks, attaching what they recommend.
func (a *app) advisor(ctx context.Context, args []string) error {
	if slices.Contains(args, "--") {
		return usagef("raw commands are not accepted; name a registered command with --command")
	}
	if len(args) == 0 {
		return usagef(advisorUsage)
	}
	action, args := args[0], args[1:]
	fs := newFlags("advisor " + action)
	switch action {
	case "list":
		asJSON := fs.Bool("json", false, "")
		if err := parse(fs, args, 1); err != nil {
			return err
		}
		if !flow.ValidWorkstreamName(fs.Arg(0)) {
			return usagef("invalid workstream name")
		}
		return a.listAdvisors(ctx, fs.Arg(0), *asJSON)
	case "remove", "pause", "resume":
		if err := parse(fs, args, 2); err != nil {
			return err
		}
		if !flow.ValidWorkstreamName(fs.Arg(0)) || !flow.ValidWorkstreamName(fs.Arg(1)) {
			return usagef("invalid workstream or advisor name")
		}
		return a.post(ctx, workstreamPath(fs.Arg(0))+"/advisors/"+escapePathSegment(fs.Arg(1))+"/"+action, struct{}{})
	case "add", "set":
	default:
		return usagef(advisorUsage)
	}
	command := loopFlag(fs, fs.String, "command")
	every := loopFlag(fs, fs.String, "every")
	batch := loopFlag(fs, fs.Int, "batch")
	concurrency := loopFlag(fs, fs.Int, "concurrency")
	timeout := loopFlag(fs, fs.String, "timeout")
	maxFailures := loopFlag(fs, fs.Int, "max-failures")
	recheck := loopFlag(fs, fs.String, "recheck")
	noParams := fs.Bool("no-params", false, "")
	params := map[string]string{}
	fs.Func("param", "", func(pair string) error {
		key, value, ok := strings.Cut(pair, "=")
		if !ok || key == "" {
			return errors.New("expected KEY=VALUE")
		}
		if _, exists := params[key]; exists {
			return errors.New("duplicate parameter")
		}
		params[key] = value
		return nil
	})
	if err := parse(fs, args, 2); err != nil {
		return err
	}
	if *noParams && len(params) != 0 {
		return usagef("--param and --no-params cannot be used together")
	}
	ws, name := fs.Arg(0), fs.Arg(1)
	if !flow.ValidWorkstreamName(ws) || !flow.ValidWorkstreamName(name) {
		return usagef("invalid workstream or advisor name")
	}
	patch := flow.AdvisorPatch{Batch: batch(), Concurrency: concurrency(), Timeout: timeout(), MaxFailures: maxFailures(), Recheck: recheck()}
	patch.Command, patch.Every = command(), every()
	if *noParams || len(params) != 0 {
		patch.Params = &params
	}
	path := workstreamPath(ws) + "/advisors"
	if action == "set" {
		return a.post(ctx, path+"/"+escapePathSegment(name), patch)
	}
	if patch.Command == nil || *patch.Command == "" {
		return usagef("--command must name an operator-registered command")
	}
	spec := flow.DefaultAdvisorSpec()
	spec.Name = name
	patch.Apply(&spec)
	if err := spec.Validate(); err != nil {
		return usagef("%s", err)
	}
	return a.post(ctx, path, spec)
}

func (a *app) listAdvisors(ctx context.Context, ws string, asJSON bool) error {
	var views []api.AdvisorView
	if err := a.client.Get(ctx, workstreamPath(ws)+"/advisors", &views); err != nil {
		return err
	}
	if asJSON {
		return writeJSON(a.out, views)
	}
	tw := tabwriter.NewWriter(a.out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tCOMMAND\tPARAMS\tEVERY\tBATCH\tCONCURRENCY\tTIMEOUT\tMAX FAILURES\tRECHECK\tPAUSED\tSTATE")
	for _, v := range views {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%d\t%d\t%s\t%d\t%s\t%t\t%s\n", v.Name, v.Command, dash(loopParamsText(v.Params)), v.Every, v.Batch, v.Concurrency,
			v.Timeout, v.MaxFailures, dash(v.Recheck), v.Paused, dash(v.State))
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	for _, v := range views {
		if v.State == "stopped" && v.LastError != "" {
			fmt.Fprintf(a.out, "%s: %s\n", v.Name, a.redact(v.LastError))
		}
		if v.Summary != "" {
			fmt.Fprintf(a.out, "%s: %s\n", v.Name, a.redact(v.Summary))
		}
	}
	return nil
}
