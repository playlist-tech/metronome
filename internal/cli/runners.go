package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"text/tabwriter"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

func (a *app) runners(ctx context.Context, args []string) error {
	fs := newFlags("runners")
	stage := fs.String("stage", flow.StageExecute, "")
	asJSON := fs.Bool("json", false, "")
	if err := parse(fs, args, 1); err != nil {
		return err
	}
	if !flow.ValidWorkstreamName(fs.Arg(0)) {
		return usagef("invalid workstream name")
	}
	var runners flow.StageRunners
	if err := a.client.Get(ctx, workstreamPath(fs.Arg(0))+"/runners?stage="+url.QueryEscape(*stage), &runners); err != nil {
		return err
	}
	if *asJSON {
		return json.NewEncoder(a.out).Encode(runners)
	}
	w := tabwriter.NewWriter(a.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "KIND\tNAME\tRUNNER\tOWNER\tFREE\tLAST CHECK-IN")
	for _, d := range runners.Dispatchers {
		free := fmt.Sprintf("%d of %d", d.Free, d.Concurrency)
		if d.Paused {
			free = "paused"
		}
		fmt.Fprintf(w, "dispatcher\t%s\t%s\t-\t%s\t-\n", sourceMetadata(d.Name), sourceMetadata(d.Runner), free)
	}
	for _, c := range runners.CheckIns {
		fmt.Fprintf(w, "check-in\t-\t%s\t%s\t-\t%s\n", sourceMetadata(c.Runner), sourceMetadata(c.Owner), c.LastCheckIn.UTC().Format(time.RFC3339))
	}
	return w.Flush()
}
