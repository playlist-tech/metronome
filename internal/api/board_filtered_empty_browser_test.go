package api_test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/oidc"
	"github.com/jystringfellow/metronome/internal/store"
	"github.com/jystringfellow/metronome/internal/supervise"
)

func TestBoardPageFilteredEmptyColumn(t *testing.T) {
	boardBrowserPath(t)
	ctx := t.Context()
	st := store.NewMemory()
	eng, err := flow.NewEngine(ctx, flow.DefaultConfig(), st, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.CreateWorkstream(ctx, "pat", "", "team", flow.PartialLimits{}); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.SyncBacklog(ctx, "pat", "", "team", []flow.BacklogItem{
		{Ref: "ACME-1", Title: "Tracked work", Owner: "pat", Labels: []string{"example"}},
	}); err != nil {
		t.Fatal(err)
	}
	health := supervise.NewHealth(time.Now, nil)
	loops := []supervise.Loop{{
		Name: "intake team", Kind: "intake", Workstream: "team", Every: time.Hour,
		Round: func(context.Context) error { return errors.New("exit 23") },
	}, {
		Name: "dispatch team/planner", Kind: "dispatch", Workstream: "team", Target: "planner", Stage: "plan", Every: time.Hour,
		Round: func(ctx context.Context) error {
			supervise.ReporterFrom(ctx).Summarize("no work to claim")
			return nil
		},
	}}
	supervise.Run(ctx, loops, supervise.Options{Health: health, Wait: func(context.Context, time.Duration) error { return context.Canceled }})
	svc := api.NewService(api.AuthOptions{Authenticator: oidc.Issuers{}, AnonymousReads: true})
	svc.Health(health)
	svc.Ready(eng, st)
	page := openBoardBrowser(t, svc)
	page.allowErrors(browserErrorEntry{"/v1/whoami", http.StatusUnauthorized})
	const emptyText = `(stage => document.querySelector('[data-empty="' + stage + '"]')?.textContent)`

	page.open("/?workstream=team&open=backlog%2Cplan")
	page.waitFor(`document.querySelector('[data-stage="backlog"] [data-card]') && ` + emptyText + `('plan')?.startsWith('Plan is empty: dispatch planner last ran')`)
	page.check(`!document.querySelector('[data-empty="backlog"]')`)

	boardSetView(page, "/?workstream=team&open=backlog%2Cplan&label=other")
	page.waitFor(emptyText + `('backlog') === 'No matching cards in Backlog'`)
	page.check(emptyText + `('plan').startsWith('Plan is empty: dispatch planner last ran') && !document.querySelector('[data-stage="backlog"] [data-card]')`)

	boardSetView(page, "/?workstream=team&open=backlog%2Cplan&label=example")
	page.waitFor(`document.querySelector('[data-stage="backlog"] [data-card]') && !document.querySelector('[data-empty="backlog"]')`)
}
