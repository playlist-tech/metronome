package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
)

const plannedReleaseUsage = "usage: release planned list [--workstream W] [--json] | show REL | create --workstream W --item I... --name N --owner O --hypothesis H [--hypothesis-from ITEM] [--planned-in refine|plan] [--rollout FILE] | join REL --item ITEM | step REL --step N --outcome passed|failed [--summary T] [--evidence URL] [--reason T] | advance REL --step N | resume REL --step N | signoff REL [--note T] [--link URL]"

const proposeReleaseUsage = "usage: release propose ITEM (--release REL | --name N --owner O --hypothesis H [--hypothesis-from ITEM] [--planned-in refine|plan] [--rollout FILE]) [--slice N]..."

type intList []int

func (l *intList) String() string { return fmt.Sprint([]int(*l)) }

func (l *intList) Set(value string) error {
	n, err := strconv.Atoi(value)
	if err != nil || n < 1 {
		return fmt.Errorf("want a plan position from 1")
	}
	*l = append(*l, n)
	return nil
}

type releaseSpecFlags struct {
	spec    flow.ReleaseSpec
	rollout string
}

func addReleaseSpecFlags(fs *flag.FlagSet) *releaseSpecFlags {
	f := &releaseSpecFlags{}
	fs.StringVar(&f.spec.Name, "name", "", "")
	fs.StringVar(&f.spec.Owner, "owner", "", "")
	fs.StringVar(&f.spec.Hypothesis, "hypothesis", "", "")
	fs.StringVar(&f.spec.HypothesisFrom, "hypothesis-from", "", "")
	fs.StringVar(&f.spec.PlannedIn, "planned-in", "", "")
	fs.StringVar(&f.rollout, "rollout", "", "")
	return f
}

func (f *releaseSpecFlags) set() bool {
	return f.spec != (flow.ReleaseSpec{}) || f.rollout != ""
}

func (f *releaseSpecFlags) build() (flow.ReleaseSpec, error) {
	spec := f.spec
	if f.rollout != "" {
		var rollout flow.ReleaseRollout
		if err := readJSON(f.rollout, &rollout); err != nil {
			return spec, usagef("--rollout: %v", err)
		}
		spec.Rollout = &rollout
	}
	if strings.TrimSpace(spec.Name) == "" || strings.TrimSpace(spec.Owner) == "" || strings.TrimSpace(spec.Hypothesis) == "" {
		return spec, usagef("--name, --owner and --hypothesis are required")
	}
	return spec, nil
}

func releasePath(id string) string {
	return "/v1/releases/" + escapePathSegment(id)
}

func (a *app) plannedRelease(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return usagef(plannedReleaseUsage)
	}
	switch args[0] {
	case "list":
		return a.listPlannedReleases(ctx, args[1:])
	case "show":
		fs := newFlags("release planned show")
		if err := parse(fs, args[1:], 1); err != nil {
			return err
		}
		var release flow.PlannedRelease
		if err := a.client.Get(ctx, releasePath(fs.Arg(0)), &release); err != nil {
			return err
		}
		return writeJSON(a.out, release)
	case "create":
		fs := newFlags("release planned create")
		var req flow.CreateReleaseRequest
		fs.StringVar(&req.Workstream, "workstream", "", "")
		var items repeated
		fs.Var(&items, "item", "")
		spec := addReleaseSpecFlags(fs)
		if err := parse(fs, args[1:], 0); err != nil {
			return err
		}
		if req.Workstream == "" || len(items) == 0 {
			return usagef("--workstream and at least one --item are required")
		}
		var err error
		if req.ReleaseSpec, err = spec.build(); err != nil {
			return err
		}
		req.Items = []string(items)
		return a.post(ctx, "/v1/releases", req)
	case "join":
		fs := newFlags("release planned join")
		item := fs.String("item", "", "")
		if err := parse(fs, args[1:], 1); err != nil {
			return err
		}
		if *item == "" {
			return usagef("--item ITEM is required")
		}
		return a.post(ctx, releasePath(fs.Arg(0))+"/join", api.ReleaseJoinRequest{ItemID: *item})
	case "step":
		fs := newFlags("release planned step")
		var report flow.RolloutReport
		fs.IntVar(&report.Step, "step", 0, "")
		fs.StringVar(&report.Outcome, "outcome", "", "")
		fs.StringVar(&report.Summary, "summary", "", "")
		fs.StringVar(&report.Evidence, "evidence", "", "")
		fs.StringVar(&report.Reason, "reason", "", "")
		if err := parse(fs, args[1:], 1); err != nil {
			return err
		}
		if report.Step < 1 {
			return usagef("--step N is required, counting from 1")
		}
		if err := report.Validate(); err != nil {
			return usagef("%s", err)
		}
		return a.post(ctx, releasePath(fs.Arg(0))+"/steps", report)
	case "advance", "resume":
		fs := newFlags("release planned " + args[0])
		step := fs.Int("step", 0, "")
		if err := parse(fs, args[1:], 1); err != nil {
			return err
		}
		if *step < 1 {
			return usagef("--step N is required, counting from 1")
		}
		return a.post(ctx, releasePath(fs.Arg(0))+"/"+args[0], api.RolloutStepRequest{Step: *step})
	case "signoff":
		fs := newFlags("release planned signoff")
		var req api.ReleaseSignOffRequest
		fs.StringVar(&req.Note, "note", "", "")
		fs.StringVar(&req.Link, "link", "", "")
		if err := parse(fs, args[1:], 1); err != nil {
			return err
		}
		return a.post(ctx, releasePath(fs.Arg(0))+"/signoff", req)
	}
	return usagef(plannedReleaseUsage)
}

func (a *app) listPlannedReleases(ctx context.Context, args []string) error {
	fs := newFlags("release planned list")
	workstream := fs.String("workstream", "", "")
	asJSON := fs.Bool("json", false, "")
	if err := parse(fs, args, 0); err != nil {
		return err
	}
	path := "/v1/releases"
	if *workstream != "" {
		path += "?workstream=" + url.QueryEscape(*workstream)
	}
	var releases []flow.PlannedRelease
	if err := a.client.Get(ctx, path, &releases); err != nil {
		return err
	}
	if *asJSON {
		if releases == nil {
			releases = []flow.PlannedRelease{}
		}
		return json.NewEncoder(a.out).Encode(releases)
	}
	if len(releases) == 0 {
		fmt.Fprintln(a.out, "no planned releases")
		return nil
	}
	w := tabwriter.NewWriter(a.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "ID\tWORKSTREAM\tSTATUS\tSTEP\tPHASE\tOWNER\tMEMBERS\tNAME")
	for _, r := range releases {
		step := "-"
		if r.Rollout != nil {
			step = fmt.Sprintf("%d/%d", r.Step, len(r.Rollout.Steps))
		}
		members := make([]string, 0, len(r.Members))
		for _, m := range r.Members {
			members = append(members, m.ItemID)
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", r.ID, r.Workstream, r.Status, step, dash(r.Phase), sourceMetadata(r.Owner), dash(strings.Join(members, ",")), sourceMetadata(r.Name))
	}
	return w.Flush()
}

func (a *app) proposeRelease(ctx context.Context, args []string) error {
	fs := newFlags("release propose")
	var choice flow.ReleaseChoice
	fs.StringVar(&choice.Release, "release", "", "")
	var positions intList
	fs.Var(&positions, "slice", "")
	spec := addReleaseSpecFlags(fs)
	if err := parse(fs, args, 1); err != nil {
		return err
	}
	switch {
	case choice.Release != "" && spec.set():
		return usagef("--release cannot be combined with the new release flags; " + proposeReleaseUsage)
	case choice.Release == "":
		if !spec.set() {
			return usagef(proposeReleaseUsage)
		}
		created, err := spec.build()
		if err != nil {
			return err
		}
		choice.New = &created
	}
	choice.Slices = positions
	return a.post(ctx, "/v1/items/"+escapePathSegment(fs.Arg(0))+"/planned-release", choice)
}
