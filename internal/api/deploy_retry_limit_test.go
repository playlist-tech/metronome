package api_test

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

func repeatedlyFailedDeployEngine(t *testing.T) (*flow.Engine, string) {
	t.Helper()
	eng, flag := failedDeployEngine(t, operatedConfig(), store.NewMemory(), nil)
	must := boardRequireResult(t)
	must(eng.ResolveFlag(t.Context(), "pat", "", flag, "try again"))
	must(eng.ClaimDeploy(t.Context(), "runner", "", flow.DeployClaimRequest{Runner: "watcher", Item: "I1"}))
	must(eng.ReportDeploy(t.Context(), "runner", "", "R3", flow.DeployResult{Verdict: flow.VerdictFailed, Summary: "Schema publish failed"}, false))
	eng.View(func(st *flow.State) { flag = st.ItemView("I1").DeployFailure })
	if flag == "" {
		t.Fatal("no failed-deploy ask")
	}
	return eng, flag
}

func TestRepeatedFailedDeployWithdrawsRunAgainRoute(t *testing.T) {
	for _, c := range []struct {
		body   string
		code   int
		status flow.ItemStatus
	}{
		{`{"answer":"try again"}`, http.StatusConflict, flow.ItemDeploying},
		{`{"choice":"run-again","answer":"try again"}`, http.StatusConflict, flow.ItemDeploying},
		{`{"choice":"fix-forward","answer":"the schema needs a default"}`, http.StatusOK, flow.ItemExecuting},
		{`{"choice":"deploy-done","answer":"ran it by hand"}`, http.StatusOK, flow.ItemDone},
		{`{"choice":"drop","answer":"not needed"}`, http.StatusOK, flow.ItemDropped},
	} {
		t.Run(c.body, func(t *testing.T) {
			eng, flag := repeatedlyFailedDeployEngine(t)
			var board api.Board
			server := httptest.NewServer(api.Handler(eng))
			t.Cleanup(server.Close)
			client := api.Client{BaseURL: server.URL, HTTP: server.Client(), Actor: "pat"}
			if err := client.Get(t.Context(), "/v1/board", &board); err != nil {
				t.Fatal(err)
			}
			index := slices.IndexFunc(board.Items, func(it flow.Item) bool { return it.ID == "I1" })
			if index < 0 || !slices.Equal(board.Items[index].DeployChoices, []string{flow.DeployChoiceFixForward, flow.DeployChoiceRevert, flow.DeployChoiceDeployDone, flow.DeployChoiceDrop}) {
				t.Fatal(board.Items)
			}
			before := eng.LastSeq()
			req := httptest.NewRequest("POST", "/v1/flags/"+flag+"/resolve", strings.NewReader(c.body))
			req.Header.Set(api.HeaderActor, "pat")
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			api.Handler(eng).ServeHTTP(rec, req)
			if rec.Code != c.code {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
			if c.code == http.StatusConflict && (!strings.Contains(rec.Body.String(), "run-again is withdrawn") || eng.LastSeq() != before) {
				t.Fatal(rec.Body.String())
			}
			var status flow.ItemStatus
			eng.View(func(st *flow.State) { status = st.Items["I1"].Status })
			if status != c.status {
				t.Fatal(status)
			}
		})
	}
}

func TestDeployRetryLimitReleaseRoute(t *testing.T) {
	_, server := gateEngine(t)
	client := api.Client{BaseURL: server.URL, HTTP: server.Client(), Actor: "operator"}
	var result flow.Result
	if err := client.Post(t.Context(), "/v1/workstreams/default/release", "", map[string]int{"deploy_retry_limit": 3}, &result); err != nil {
		t.Fatal(err)
	}
	var streams []flow.WorkstreamView
	if err := client.Get(t.Context(), "/v1/workstreams", &streams); err != nil || len(streams) != 1 || streams[0].Release.DeployRetryLimit != 3 || streams[0].Sources["release.deploy_retry_limit"] != flow.SettingSourceWorkstream {
		t.Fatal(streams, err)
	}
	err := client.Post(t.Context(), "/v1/workstreams/default/release", "", map[string]int{"deploy_retry_limit": -1}, &result)
	if err == nil || !strings.Contains(err.Error(), "deploy_retry_limit must be 0 (off) or 1 to 20") {
		t.Fatal(err)
	}
	if err := client.Post(t.Context(), "/v1/workstreams/default/inherit", "", api.InheritRequest{Fields: []string{"release.deploy_retry_limit"}}, &result); err != nil {
		t.Fatal(err)
	}
	if err := client.Get(t.Context(), "/v1/workstreams", &streams); err != nil || streams[0].Release.DeployRetryLimit != flow.DefaultDeployRetryLimit || streams[0].Sources["release.deploy_retry_limit"] != flow.SettingSourceBuiltIn {
		t.Fatal(streams, err)
	}
}
