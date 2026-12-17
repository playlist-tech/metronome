package flow_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

func (h *harness) deployRepair(id string) *flow.DeployRepair {
	h.t.Helper()
	var repair *flow.DeployRepair
	h.eng.View(func(s *flow.State) { repair = s.ItemView(id).DeployRepair })
	return repair
}

func (h *harness) wantDeployRepair(id string, failedAt time.Time, took time.Duration) {
	h.t.Helper()
	want := &flow.DeployRepair{FailedAt: failedAt, RepairedAt: failedAt.Add(took), Seconds: int64(took / time.Second)}
	if got := h.deployRepair(id); !reflect.DeepEqual(got, want) {
		h.t.Fatalf("deploy repair = %+v, want %+v", got, want)
	}
}

func TestDeployRepairTimeRunsFromTheFailedResultToTheNextDone(t *testing.T) {
	h := newHarness(t, nil)
	h.mergedForDeploy(1)
	failedAt := h.clock.Now()
	h.reportDeploy(deployFailed)
	if h.deployRepair("I1") != nil {
		t.Fatal("an unrepaired failure shows a repair time")
	}
	h.clock.advance(10 * time.Minute)
	h.ok(h.eng.ResolveDeployFailure(ctx(), "pat", "", h.deployFailure("I1"), flow.DeployChoiceRunAgain, "try again", ""))
	h.clock.advance(5 * time.Minute)
	h.reportDeploy(deployedBuild)
	h.wantDone("I1")
	h.wantDeployRepair("I1", failedAt, 15*time.Minute)
	var board []byte
	h.eng.View(func(s *flow.State) { board, _ = json.Marshal(s.ItemView("I1")) })
	if !strings.Contains(string(board), `"deploy_repair":{"failed_at":"`) || !strings.Contains(string(board), `"seconds":900}`) {
		t.Fatalf("the item read does not carry the repair time: %s", board)
	}
}

func TestDeployRepairTimeIsNotRestartedByRepeatedFailures(t *testing.T) {
	h := newHarness(t, nil)
	h.ok(h.eng.SetReleaseSettings(ctx(), "operator", "", flow.DefaultWorkstream, flow.PartialReleaseSettings{DeployRetryLimit: new(0)}))
	h.mergedForDeploy(1)
	failedAt := h.clock.Now()
	h.reportDeploy(deployFailed)
	for range 2 {
		h.clock.advance(20 * time.Minute)
		h.ok(h.eng.ResolveDeployFailure(ctx(), "pat", "", h.deployFailure("I1"), "", "try again", ""))
		h.reportDeploy(deployFailedWithEvidence)
	}
	h.clock.advance(20 * time.Minute)
	h.ok(h.eng.ResolveDeployFailure(ctx(), "pat", "", h.deployFailure("I1"), flow.DeployChoiceDeployDone, "deployed it by hand", ""))
	h.wantDone("I1")
	h.wantDeployRepair("I1", failedAt, time.Hour)
}

func TestDeployRepairTimeSpansAFixForward(t *testing.T) {
	h := newHarness(t, nil)
	failedAt := h.clock.Now()
	flag := h.failedDeployWith(deployFailedWithEvidence)
	h.clock.advance(time.Hour)
	h.ok(h.eng.ResolveDeployFailure(ctx(), "pat", "", flag, flow.DeployChoiceFixForward, "the schema needs a default", ""))
	h.approveFixForward()
	fix := h.claimAndApprove()
	h.ok(h.eng.PRMerged(ctx(), "github", "", fix, ""))
	if h.deployRepair("I1") != nil {
		t.Fatal("a fix forward that has not deployed shows a repair time")
	}
	h.clock.advance(30 * time.Minute)
	h.reportDeploy(deployedBuild)
	h.wantDeployRepair("I1", failedAt, 90*time.Minute)
}

func TestDeployRepairTimeNeedsBothAFailureAndADone(t *testing.T) {
	t.Run("a done with no failure before it", func(t *testing.T) {
		h := newHarness(t, nil)
		h.mergedForDeploy(1)
		h.reportDeploy(deployedBuild)
		h.wantDone("I1")
		if h.deployRepair("I1") != nil {
			t.Fatal(h.deployRepair("I1"))
		}
	})
	t.Run("a deploy recorded by hand with no failure before it", func(t *testing.T) {
		h := newHarness(t, nil)
		h.mergedForDeploy(1)
		h.ok(h.eng.RecordDeploy(ctx(), "pat", "", "I1", "", ""))
		h.wantDone("I1")
		if h.deployRepair("I1") != nil {
			t.Fatal(h.deployRepair("I1"))
		}
	})
	t.Run("a failure still waiting for a decision", func(t *testing.T) {
		h := newHarness(t, nil)
		h.failedDeploy()
		h.clock.advance(time.Hour)
		if h.deployRepair("I1") != nil {
			t.Fatal(h.deployRepair("I1"))
		}
	})
	t.Run("an item dropped after a failure never reaches done", func(t *testing.T) {
		h := newHarness(t, nil)
		flag := h.failedDeploy()
		h.clock.advance(time.Hour)
		h.ok(h.eng.ResolveDeployFailure(ctx(), "pat", "", flag, flow.DeployChoiceDrop, "not needed", ""))
		if h.itemStatus("I1") != flow.ItemDropped || h.deployRepair("I1") != nil {
			t.Fatal(h.item("I1"), h.deployRepair("I1"))
		}
	})
	t.Run("a failure followed by a needs-person result", func(t *testing.T) {
		h := newHarness(t, nil)
		flag := h.failedDeploy()
		h.ok(h.eng.ResolveDeployFailure(ctx(), "pat", "", flag, "", "try again", ""))
		h.reportDeploy(flow.DeployResult{Verdict: flow.VerdictNeedsPerson, Ask: "Approve the production step"})
		if h.deployRepair("I1") != nil {
			t.Fatal(h.deployRepair("I1"))
		}
	})
}

func TestDeployRepairTimeReplaysExactly(t *testing.T) {
	h := newHarness(t, nil)
	h.mergedForDeploy(1)
	failedAt := h.clock.Now()
	h.reportDeploy(deployFailed)
	h.clock.advance(7 * time.Minute)
	h.ok(h.eng.ResolveDeployFailure(ctx(), "pat", "", h.deployFailure("I1"), "", "try again", ""))
	h.reportDeploy(deployedBuild)
	h.clock.advance(time.Hour)
	h.eng = h.reload()
	h.wantDeployRepair("I1", failedAt, 7*time.Minute)
}

func TestPreChangeDeployLogReplaysToTheSameRepairTime(t *testing.T) {
	h := newHarness(t, nil)
	h.loadPreDeployChoiceLog()
	if h.deployRepair("I1") != nil {
		t.Fatal("the old log's open failure shows a repair time")
	}
	failedAt := time.Date(2026, 11, 26, 9, 0, 0, 0, time.UTC)
	took := h.clock.Now().Sub(failedAt)
	h.ok(h.eng.ResolveFlag(ctx(), "pat", "", "F2", "try again"))
	h.reportDeploy(deployedBuild)
	h.wantDeployRepair("I1", failedAt, took)
	h.clock.advance(time.Hour)
	h.eng = h.reload()
	h.wantDeployRepair("I1", failedAt, took)
}
