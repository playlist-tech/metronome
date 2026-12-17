package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
)

func TestBoardReadShowsWaitingDeployApartFromFailed(t *testing.T) {
	for verdict, want := range map[flow.AdapterVerdict]string{flow.VerdictWaiting: "waiting", flow.VerdictFailed: "failed"} {
		t.Run(string(verdict), func(t *testing.T) {
			eng, svc := mergedDeployBoard(t)
			ok, ctx := boardRequireResult(t), t.Context()
			claim, err := eng.ClaimDeploy(ctx, "pat", "", flow.DeployClaimRequest{Runner: "watcher"})
			if err != nil {
				t.Fatal(err)
			}
			run, _, _ := flow.DeployClaimFrom(claim)
			grant, err := eng.RunGrant(claim.RunToken)
			if err != nil {
				t.Fatal(err)
			}
			result := flow.DeployResult{Verdict: verdict, Summary: "Production deploy waits for an approval"}
			if verdict == flow.VerdictWaiting {
				result.Wake = &flow.WakeCondition{After: "30m"}
			}
			ok(eng.ReportDeploy(flow.WithRunGrant(ctx, grant), "pat", "", run.RunID, result, false))
			rec := httptest.NewRecorder()
			svc.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/board?workstream=default", nil))
			if rec.Code != http.StatusOK {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
			var board api.Board
			if err := json.Unmarshal(rec.Body.Bytes(), &board); err != nil {
				t.Fatal(err)
			}
			if len(board.Items) != 1 || board.Items[0].DeployStatus == nil || board.Items[0].DeployStatus.State != want {
				t.Fatalf("board items = %+v", board.Items)
			}
		})
	}
}
