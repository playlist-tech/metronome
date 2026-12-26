package cli

import (
	"context"
	"flag"
	"fmt"
	"net/url"
	"text/tabwriter"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
)

func (a *app) finished(ctx context.Context, args []string) error {
	fs := newFlags("finished")
	archived := fs.Bool("archived", false, "")
	ws := fs.String("workstream", "", "")
	group := fs.String("group", "", "")
	label := fs.String("label", "", "")
	how := fs.String("how", "", "")
	basis := fs.String("basis", "", "")
	text := fs.String("q", "", "")
	asJSON := fs.Bool("json", false, "")
	if err := parse(fs, args, 0); err != nil {
		return err
	}
	query := url.Values{"workstream": {*ws}, "limit": {"100"}}
	if *archived {
		query.Set("archived", "true")
	}
	fs.Visit(func(option *flag.Flag) {
		switch option.Name {
		case "group":
			query.Set("group", *group)
		case "label":
			query.Set("label", *label)
		case "how":
			query.Set("how", *how)
		case "basis":
			query.Set("basis", *basis)
		case "q":
			query.Set("q", *text)
		}
	})
	all, err := finishedAll(ctx, a.client, query)
	if err != nil {
		return err
	}
	if *asJSON {
		return writeJSON(a.out, all)
	}
	tw := tabwriter.NewWriter(a.out, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "FINISHED\tITEM\tREF\tHOW\tBASIS\tBY\tTITLE")
	for _, entry := range all.Finished {
		basis := entry.Basis
		if basis == "" {
			basis = "-"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", entry.At.Format(time.RFC3339), entry.Item.ID, entry.Item.Ref, entry.How, basis, entry.By, entry.Item.Title)
	}
	return tw.Flush()
}

// finishedAll follows the finished route's next cursor through every page,
// as both `metronome finished` and the list_finished MCP tool read it.
func finishedAll(ctx context.Context, client *api.Client, query url.Values) (api.FinishedPage, error) {
	var all api.FinishedPage
	for {
		var page api.FinishedPage
		if err := client.Get(ctx, "/v1/board/finished?"+query.Encode(), &page); err != nil {
			return api.FinishedPage{}, err
		}
		all.Finished = append(all.Finished, page.Finished...)
		all.Total, all.Matching = page.Total, page.Matching
		if page.Next == "" {
			break
		}
		if page.Next == query.Get("cursor") {
			return api.FinishedPage{}, fmt.Errorf("invalid finished page cursor")
		}
		query.Set("cursor", page.Next)
	}
	if all.Finished == nil {
		all.Finished = []api.FinishedEntry{}
	}
	return all, nil
}
