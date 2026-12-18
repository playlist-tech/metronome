package clirun_test

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

func heldPlanEnv(t *testing.T) (*env, *flow.Engine) {
	t.Helper()
	clock := clienv.NewRunClock()
	ctx := t.Context()
	storage := store.NewMemory()
	eng, err := flow.NewEngine(ctx, clienv.OperatedConfig(), storage, clock.Now)
	if err != nil {
		t.Fatal(err)
	}
	ok := func(_ flow.Result, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	claim := func() string {
		t.Helper()
		result, err := eng.ClaimPlan(ctx, "planner", "", "laptop", "", "I1")
		if err != nil {
			t.Fatal(err)
		}
		claim, found := flow.PlanClaimFrom(result)
		if !found {
			t.Fatalf("no plan claim in %+v", result)
		}
		return claim.RunID
	}
	ok(eng.SyncBacklog(ctx, "pat", "", "default", []flow.BacklogItem{{Ref: "ACME-1", Title: "Example", Owner: "pat"}, {Ref: "ACME-2", Title: "Other", Owner: "pat"}}))
	ok(eng.StartPlan(ctx, "pat", "", "default", "I1"))
	ok(eng.ProposeRunPlan(ctx, "planner", "", claim(), "I1", []flow.SliceSpec{{Title: "slice 1", Repo: "acme/app"}}, nil))
	ok(eng.SendBackPlan(ctx, "pat", "", "I1", "split it smaller"))
	for range flow.InvalidPlanHoldThreshold {
		runID := claim()
		if _, err := eng.ProposeRunPlan(ctx, "planner", "", runID, "I1", []flow.SliceSpec{{Title: "slice 1", Repo: "acme/app", AfterItems: []string{"ACME-9"}}}, nil); flow.CodeOf(err) != flow.CodeInvalid {
			t.Fatalf("invalid plan for %s = %v", runID, err)
		}
		ok(eng.ReleaseRun(ctx, "planner", "", runID))
	}
	svc := api.NewService()
	svc.Ready(eng, storage)
	e := &env{T: t, HTTP: &http.Client{Transport: clienv.HandlerTransport{Handler: svc}}, Dir: t.TempDir(), Clock: clock}
	if it := heldItem(e); it.PlanHold == nil {
		t.Fatalf("I1 is not held: %+v", it)
	}
	return e, eng
}

func heldItem(e *env) flow.Item {
	e.T.Helper()
	for _, it := range e.Board().Items {
		if it.ID == "I1" {
			return it
		}
	}
	e.T.Fatal("I1 is not on the board")
	return flow.Item{}
}

func openItemAsks(e *env, itemID string) []flow.Flag {
	e.T.Helper()
	var open []flow.Flag
	for _, f := range e.Board().Flags {
		if !f.Closed && f.Subject == (flow.Subject{Kind: flow.SubjectItem, ID: itemID}) {
			open = append(open, f)
		}
	}
	return open
}

func runTokenFor(t *testing.T, eng *flow.Engine, itemID string) string {
	t.Helper()
	result, err := eng.ClaimPlan(t.Context(), "planner", "", "laptop", "", itemID)
	if err != nil || result.RunToken == "" {
		t.Fatalf("plan claim of %s = %+v, %v", itemID, result, err)
	}
	return result.RunToken
}

func TestPlanLiftCLIWithoutGuidance(t *testing.T) {
	for _, lifter := range []string{"pat", "operator"} {
		t.Run(lifter, func(t *testing.T) {
			e, eng := heldPlanEnv(t)
			hold := heldItem(e).PlanHold

			token := runTokenFor(t, eng, "I2")
			request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, e.ServerURL()+"/v1/items/I1/plan/lift", nil)
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("Authorization", "Bearer "+token)
			request.Header.Set(api.HeaderActor, "planner")
			response, err := e.HTTP.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(response.Body)
			response.Body.Close()
			if response.StatusCode != http.StatusForbidden || !strings.Contains(string(body), "run token") {
				t.Fatalf("lift with a run token = %d %s, want forbidden", response.StatusCode, body)
			}
			if out, code := e.Run("sam", "plan", "lift", "I1"); code == 0 || !strings.Contains(out, "item owner") {
				t.Fatalf("lift by a non-owner exited %d:\n%s", code, out)
			}
			if it := heldItem(e); it.PlanHold == nil || it.PlanHold.FlagID != hold.FlagID {
				t.Fatalf("refused lifts changed the hold: %+v", it.PlanHold)
			}

			if out := e.OK(lifter, "plan", "lift", "I1"); !strings.Contains(out, flow.EvFlagResolved) {
				t.Fatalf("plan lift:\n%s", out)
			}
			if it := heldItem(e); it.PlanHold != nil || it.PlanGuidance != "" || it.InvalidPlanStreak != 0 {
				t.Fatalf("item after the lift = %+v", it)
			}
			if open := openItemAsks(e, "I1"); len(open) != 0 {
				t.Fatalf("asks left open after the lift: %+v", open)
			}

			var brief struct {
				History flow.PlanHistory `json:"history"`
			}
			if err := json.Unmarshal([]byte(e.OK("planner", "next", "--stage", "plan", "--runner", "laptop", "--item", "I1", "--json")), &brief); err != nil {
				t.Fatal(err)
			}
			history := brief.History
			if history.OwnerGuidance || history.SendBackReason != "split it smaller" || strings.Contains(history.SendBackReason, hold.Message) {
				t.Fatalf("brief guidance = %q (owner guidance %v), want the send-back reason and no guidance", history.SendBackReason, history.OwnerGuidance)
			}
			if len(history.SendBacks) != 1 || history.SendBacks[0].Reason != "split it smaller" {
				t.Fatalf("send_backs = %+v", history.SendBacks)
			}
		})
	}
}

func TestPlanDropCLIEndsTheHold(t *testing.T) {
	for _, dropper := range []string{"pat", "operator"} {
		t.Run(dropper, func(t *testing.T) {
			e, _ := heldPlanEnv(t)
			hold := heldItem(e).PlanHold
			e.OK(dropper, "plan", "drop", "I1")
			if it := heldItem(e); it.Status != flow.ItemDropped || it.PlanHold != nil || it.InvalidPlanStreak != 0 {
				t.Fatalf("dropped held item = %+v", it)
			}
			if open := openItemAsks(e, "I1"); len(open) != 0 {
				t.Fatalf("asks left open after the drop: %+v", open)
			}
			if out := e.OK("pat", "inbox", "pat"); strings.Contains(out, hold.FlagID) {
				t.Fatalf("inbox still lists the hold ask:\n%s", out)
			}
		})
	}
}

func TestStatusShowsTheHeldPlanningItem(t *testing.T) {
	e, _ := heldPlanEnv(t)
	hold := heldItem(e).PlanHold
	e.Clock.Advance(90 * time.Minute)

	out := e.OK("pat", "status", "I1")
	for _, want := range []string{
		"planning held since " + hold.At.UTC().Format(time.RFC3339) + ": the tracker refused the plan from run " + hold.RunID + " as invalid",
		"last refusal: " + hold.Message,
		"hold ask " + hold.FlagID + ": waiting on pat for 1h30m0s",
		"metronome plan lift I1",
		"metronome plan drop I1",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("status lacks %q:\n%s", want, out)
		}
	}

	var status struct {
		Target   flow.Item `json:"target"`
		PlanHold struct {
			HeldAt      time.Time `json:"held_at"`
			RunID       string    `json:"run_id"`
			LastRefusal string    `json:"last_refusal"`
			Ask         flow.Flag `json:"ask"`
			Waited      string    `json:"waited"`
		} `json:"plan_hold"`
	}
	if err := json.Unmarshal([]byte(e.OK("pat", "status", "I1", "--json")), &status); err != nil {
		t.Fatal(err)
	}
	got := status.PlanHold
	if status.Target.PlanHold == nil || got.RunID != hold.RunID || got.LastRefusal != hold.Message || !got.HeldAt.Equal(hold.At) ||
		got.Ask.ID != hold.FlagID || got.Ask.Owner != "pat" || !got.Ask.PlanHold || got.Waited != "1h30m0s" {
		t.Fatalf("status --json plan_hold = %+v (target hold %+v)", got, status.Target.PlanHold)
	}

	if out := e.OK("pat", "board"); !strings.Contains(out, "planning held on ask "+hold.FlagID) {
		t.Fatalf("board:\n%s", out)
	}

	e.OK("pat", "plan", "lift", "I1")
	if out := e.OK("pat", "status", "I1"); strings.Contains(out, "planning held") {
		t.Fatalf("status after the lift:\n%s", out)
	}
	var lifted map[string]any
	if err := json.Unmarshal([]byte(e.OK("pat", "status", "I1", "--json")), &lifted); err != nil || lifted["plan_hold"] != nil {
		t.Fatalf("status --json after the lift = %v (%v)", lifted["plan_hold"], err)
	}
}

func TestInboxAndMyInboxMarkThePlanHoldAsk(t *testing.T) {
	e, _ := heldPlanEnv(t)
	hold := heldItem(e).PlanHold
	e.Clock.Advance(90 * time.Minute)

	if out := e.OK("pat", "inbox", "pat"); !strings.Contains(out, hold.FlagID) || !strings.Contains(out, "1h30m0s (planning held)") {
		t.Fatalf("inbox:\n%s", out)
	}

	peer := clienv.StartMCP(t, e.Deps(), clienv.MCPArgs("pat")...)
	var inbox struct {
		Asks []map[string]any `json:"asks"`
	}
	peer.OK("my_inbox", nil, &inbox)
	if peer.Close() != 0 {
		t.Fatal(peer.Stderr.String())
	}
	if len(inbox.Asks) != 1 || inbox.Asks[0]["id"] != hold.FlagID || inbox.Asks[0]["planning_held"] != true ||
		inbox.Asks[0]["last_refusal"] != hold.Message || inbox.Asks[0]["item_id"] != "I1" || inbox.Asks[0]["waited"] != "1h30m0s" || inbox.Asks[0]["item_work_held"] != nil {
		t.Fatalf("my_inbox = %+v", inbox)
	}
}
