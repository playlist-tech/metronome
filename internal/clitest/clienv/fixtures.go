package clienv

import (
	"bytes"
	"encoding/json"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

func Intp(tier int) *int { return &tier }

func ApprovedItem(e *Env, item flow.BacklogItem, slices []flow.SliceSpec) {
	e.T.Helper()
	e.OK("pat", "backlog", "sync", e.File("backlog.json", api.BacklogRequest{Items: []flow.BacklogItem{item}}))
	e.OK("agent", "plan", "start")
	e.OK("agent", "plan", "propose", "I1", "--slices", e.File("slices.json", slices))
	e.OK("pat", "plan", "approve", "I1")
}

func NewBriefEnv(t *testing.T) *Env {
	return NewBriefEnvWithClock(t, nil)
}

func NewBriefEnvWithClock(t *testing.T, clock *RunClock) *Env {
	t.Helper()
	e := NewEnvWithClock(t, store.NewMemory(), clock)
	ApprovedItem(e, flow.BacklogItem{
		Ref: "ACME-1", Title: "Add export", Intent: "Let customers download their data\nInclude all records", Owner: "pat", PredictedTier: Intp(1),
	}, []flow.SliceSpec{
		{Title: "API endpoint", Repo: "acme/app", Criteria: []string{"GET /export returns CSV", "An empty account exports a header row\nNo data rows"}, Approvers: []string{"rev", "sam"}},
		{Title: "Docs", Repo: "acme/docs"},
	})
	return e
}

const DecisionPlan = `{"slices":[{"title":"Export","repo":"acme/app"}],"decisions":[{"question":"Which label?","assumed":"Export"},{"question":"Which format?","options":["CSV","JSON"],"assumed":"CSV","affects":[1]}]}`

func MCPDecisionPlan(t *testing.T) *Env {
	t.Helper()
	env := NewEnv(t)
	SeedPlanning(env)
	env.OK("planner", "plan", "start", "I1")
	env.OK("planner", "plan", "propose", "I1", "--slices", env.File("plan.json", json.RawMessage(DecisionPlan)))
	return env
}

func SeedPlanning(e *Env) {
	e.OK("pat", "backlog", "sync", e.File("items.json", map[string]any{"items": []flow.BacklogItem{{Ref: "ACME-1", Title: "Export", Owner: "pat"}}}))
}

func WaitFor(t *testing.T, cond func() bool) {
	t.Helper()
	// Generous bound: -race x30 on loaded macOS runners can stall a single poll window past 10s.
	deadline := time.Now().Add(60 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for condition")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

type RunOutputBuffer struct {
	mu   sync.Mutex
	data bytes.Buffer
}

func (buf *RunOutputBuffer) Write(data []byte) (int, error) {
	buf.mu.Lock()
	defer buf.mu.Unlock()
	return buf.data.Write(data)
}

func (buf *RunOutputBuffer) String() string {
	buf.mu.Lock()
	defer buf.mu.Unlock()
	return buf.data.String()
}

type RoundTripFunc func(*http.Request) (*http.Response, error)

func (transport RoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return transport(req)
}

func SliceDropEnv(t *testing.T) (*Env, *flow.Engine) {
	t.Helper()
	e, engine := NewWriteEnv(t)
	service := api.NewService()
	service.Ready(engine, nil)
	e.HTTP.Transport = HandlerTransport{Handler: service}
	ApprovedItem(e, flow.BacklogItem{Ref: "ACME-1", Title: "Export", Owner: "pat"}, []flow.SliceSpec{{Title: "Export API", Repo: "acme/app"}, {Title: "Docs", Repo: "acme/docs"}})
	return e, engine
}
