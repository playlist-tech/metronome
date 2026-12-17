package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

func TestIntentionalWaitRoutes(t *testing.T) {
	storage := store.NewMemory()
	eng, err := flow.NewEngine(t.Context(), operatedConfig(), storage, nil)
	if err != nil {
		t.Fatal(err)
	}
	must := boardRequireResult(t)
	must(eng.SyncBacklog(t.Context(), "operator", "", "", []flow.BacklogItem{{Ref: "EX-1", Title: "Example", Owner: "pat"}}))
	must(eng.StartPlan(t.Context(), "pat", "", "", "I1"))
	must(eng.ProposePlan(t.Context(), "planner", "", "I1", []flow.SliceSpec{{Title: "Example", Repo: "example/app", Approvers: []string{"rev"}}}, ""))
	must(eng.ApprovePlan(t.Context(), "pat", "", "I1", nil))
	claim, err := eng.Claim(t.Context(), "pat", "", "laptop", "", "")
	if err != nil {
		t.Fatal(err)
	}
	svc := api.NewService()
	svc.Ready(eng, storage)
	revisit := time.Now().Add(48 * time.Hour).UTC().Truncate(time.Second)
	body := `{"reason":"Waiting on the vendor","revisit_at":"` + revisit.Format(time.RFC3339) + `"}`
	post := func(path, auth, key, body string, want int) flow.Result {
		t.Helper()
		req := httptest.NewRequest("POST", path, strings.NewReader(body))
		if strings.HasPrefix(auth, flow.RunTokenPrefix) {
			req.Header.Set("Authorization", "Bearer "+auth)
		} else {
			req.Header.Set(api.HeaderActor, auth)
		}
		if key != "" {
			req.Header.Set(api.HeaderRequestID, key)
		}
		before := eng.LastSeq()
		rec := httptest.NewRecorder()
		svc.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s as %s: %d %s", path, auth, rec.Code, rec.Body)
		}
		var result flow.Result
		if want != http.StatusOK {
			if eng.LastSeq() != before {
				t.Fatalf("%s as %s: a refused request wrote events", path, auth)
			}
			return result
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	wait := func() *flow.IntentionalWait {
		var w *flow.IntentionalWait
		eng.View(func(s *flow.State) { w = s.SliceView("I1.1").IntentionalWait })
		return w
	}

	for _, path := range []string{"/v1/slices/I1.1/intentional-wait", "/v1/items/I1/intentional-wait"} {
		for _, actor := range []string{"stranger", claim.RunToken} {
			post(path, actor, "", body, http.StatusForbidden)
			post(path+"/clear", actor, "", `{}`, http.StatusForbidden)
		}
	}
	post("/v1/slices/I1.1/intentional-wait", "pat", "", `{"reason":"Waiting","revisit_at":"2020-01-01T00:00:00Z"}`, http.StatusBadRequest)
	post("/v1/slices/I1.1/intentional-wait", "pat", "", `{"reason":"","revisit_at":"`+revisit.Format(time.RFC3339)+`"}`, http.StatusBadRequest)
	post("/v1/slices/I9.9/intentional-wait", "pat", "", body, http.StatusNotFound)

	set := post("/v1/slices/I1.1/intentional-wait", "rev", "set-1", body, http.StatusOK)
	if len(set.Events) != 1 || set.Events[0].Type != flow.EvFlowWaitAnnotated {
		t.Fatalf("set = %+v", set)
	}
	if w := wait(); w == nil || w.By != "rev" || w.Reason != "Waiting on the vendor" || !w.RevisitAt.Equal(revisit) {
		t.Fatalf("slice view = %+v", w)
	}
	if again := post("/v1/slices/I1.1/intentional-wait", "rev", "set-1", body, http.StatusOK); !again.Duplicate {
		t.Fatalf("request-ID replay = %+v", again)
	}
	post("/v1/slices/I1.1/intentional-wait", "rev", "set-1", `{"reason":"Other","revisit_at":"`+revisit.Format(time.RFC3339)+`"}`, http.StatusConflict)
	if item := post("/v1/items/I1/intentional-wait", "operator", "", body, http.StatusOK); len(item.Events) != 1 {
		t.Fatalf("item set = %+v", item)
	}

	cleared := post("/v1/slices/I1.1/intentional-wait/clear", "pat", "clear-1", `{}`, http.StatusOK)
	if len(cleared.Events) != 1 || cleared.Events[0].Type != flow.EvFlowWaitCleared || wait() != nil {
		t.Fatalf("clear = %+v, wait = %+v", cleared, wait())
	}
	if noop := post("/v1/slices/I1.1/intentional-wait/clear", "pat", "", `{}`, http.StatusOK); len(noop.Events) != 0 || noop.Duplicate {
		t.Fatalf("clearing an absent annotation = %+v", noop)
	}
}
