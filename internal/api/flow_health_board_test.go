package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
	"github.com/jystringfellow/metronome/internal/supervise"
)

func TestBoardLoopsCarryFlowHealthChecks(t *testing.T) {
	eng, err := flow.NewEngine(t.Context(), flow.DefaultConfig(), store.NewMemory(), nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	health := supervise.NewHealth(func() time.Time { return now }, nil)
	targets := []flow.NotifyTarget{{Notifier: "chat", Destination: "#flow", On: []flow.NotifyTrigger{flow.NotifyNewCluster}}}
	loop := supervise.Loop{Name: "flow-health default", Kind: "flow_health", Workstream: "default", Every: time.Minute, Round: func(ctx context.Context) error {
		reporter := supervise.ReporterFrom(ctx)
		reporter.FlowHealthChecks([]supervise.FlowHealthCheck{
			{Name: flow.FlowCheckStoppedLoops, Enabled: true, Findings: []supervise.FlowHealthFinding{{Key: "intake", Summary: "intake default stopped", Tier: 2}}},
			{Name: flow.FlowCheckStageAge, Findings: []supervise.FlowHealthFinding{}},
		})
		reporter.NotifyTargets(targets)
		return nil
	}}
	supervise.Run(t.Context(), []supervise.Loop{loop}, supervise.Options{
		Health: health, Now: func() time.Time { return now },
		Wait: func(context.Context, time.Duration) error { return context.Canceled },
	})
	res := httptest.NewRecorder()
	handler(eng, health, nil, nil, newReviewReadStore(), nil).ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/v1/board?workstream=default", nil))
	var board struct {
		Loops []struct {
			Kind       string                      `json:"kind"`
			FlowHealth []supervise.FlowHealthCheck `json:"flow_health"`
			Notify     []flow.NotifyTarget         `json:"notify_targets"`
		} `json:"loops"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &board); err != nil || res.Code != http.StatusOK || len(board.Loops) != 1 {
		t.Fatal(res.Code, res.Body.String(), err)
	}
	got := board.Loops[0]
	if got.Kind != "flow_health" || len(got.FlowHealth) != 2 || got.FlowHealth[0].Name != flow.FlowCheckStoppedLoops || !got.FlowHealth[0].Enabled ||
		len(got.FlowHealth[0].Findings) != 1 || got.FlowHealth[0].Findings[0].Summary != "intake default stopped" || !got.FlowHealth[0].LastFindingAt.Equal(now) ||
		got.FlowHealth[1].Enabled || got.FlowHealth[1].Findings == nil || !got.FlowHealth[1].LastFindingAt.IsZero() || len(got.Notify) != 1 || got.Notify[0].Destination != "#flow" {
		t.Fatalf("loop = %+v", got)
	}
}

func TestBoardLoopsCarryAStoppedLoopFindingThenClearIt(t *testing.T) {
	eng, err := flow.NewEngine(t.Context(), flow.DefaultConfig(), store.NewMemory(), nil)
	if err != nil {
		t.Fatal(err)
	}
	health := supervise.NewHealth(nil, nil)
	stopped := true
	loop := supervise.Loop{Name: "flow-health default", Kind: "flow_health", Workstream: "default", Every: time.Minute, Round: func(ctx context.Context) error {
		findings := []supervise.FlowHealthFinding{}
		if stopped {
			findings = append(findings, supervise.FlowHealthFinding{Key: "manager default", Summary: "stopped after 3 failures: boom", Tier: 2})
		}
		supervise.ReporterFrom(ctx).FlowHealthChecks([]supervise.FlowHealthCheck{{Name: flow.FlowCheckStoppedLoops, Enabled: true, Findings: findings}})
		return nil
	}}
	health.Register([]supervise.Loop{loop})
	read := func() []supervise.FlowHealthFinding {
		supervise.Run(t.Context(), []supervise.Loop{loop}, supervise.Options{Health: health, Wait: func(context.Context, time.Duration) error { return context.Canceled }})
		res := httptest.NewRecorder()
		handler(eng, health, nil, nil, newReviewReadStore(), nil).ServeHTTP(res, httptest.NewRequest(http.MethodGet, "/v1/board?workstream=default", nil))
		var board struct {
			Loops []struct {
				FlowHealth []supervise.FlowHealthCheck `json:"flow_health"`
			} `json:"loops"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &board); err != nil || res.Code != http.StatusOK || len(board.Loops) != 1 || len(board.Loops[0].FlowHealth) != 1 {
			t.Fatal(res.Code, res.Body.String(), err)
		}
		return board.Loops[0].FlowHealth[0].Findings
	}
	if got := read(); len(got) != 1 || got[0].Key != "manager default" || got[0].Summary != "stopped after 3 failures: boom" || got[0].Tier != 2 {
		t.Fatalf("findings = %+v", got)
	}
	stopped = false
	if got := read(); got == nil || len(got) != 0 {
		t.Fatalf("after clearing = %+v", got)
	}
}
