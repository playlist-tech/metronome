package flow_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

var choicesWithoutRunAgain = []string{flow.DeployChoiceFixForward, flow.DeployChoiceRevert, flow.DeployChoiceDeployDone, flow.DeployChoiceDrop}

func (h *harness) deployChoices(id string) (choices []string) {
	h.eng.View(func(s *flow.State) { choices = s.ItemView(id).DeployChoices })
	return choices
}

func (h *harness) deployQuestion(flag string) (question string) {
	h.eng.View(func(s *flow.State) { question = s.Flags[flag].Question })
	return question
}

func (h *harness) failAgain(result flow.DeployResult) string {
	h.t.Helper()
	h.ok(h.eng.ResolveDeployFailure(ctx(), "pat", "", h.deployFailure("I1"), flow.DeployChoiceRunAgain, "try again", ""))
	h.reportDeploy(result)
	flag := h.deployFailure("I1")
	if flag == "" {
		h.t.Fatal("the failed deploy raised no failed-deploy ask")
	}
	return flag
}

func (h *harness) wantRunAgain(flag string) {
	h.t.Helper()
	if got := h.deployChoices("I1"); !slices.Equal(got, flow.DeployChoices) {
		h.t.Fatalf("choices %v, want %v", got, flow.DeployChoices)
	}
	if got := h.eng.DeployFailureChoices(flag); !slices.Equal(got, flow.DeployChoices) {
		h.t.Fatalf("engine choices %v", got)
	}
}

func (h *harness) wantRunAgainWithdrawn(flag string) {
	h.t.Helper()
	if got := h.deployChoices("I1"); !slices.Equal(got, choicesWithoutRunAgain) {
		h.t.Fatalf("choices %v, want %v", got, choicesWithoutRunAgain)
	}
	if got := h.eng.DeployFailureChoices(flag); !slices.Equal(got, choicesWithoutRunAgain) {
		h.t.Fatalf("engine choices %v", got)
	}
	before := h.eng.LastSeq()
	for _, choice := range []string{"", flow.DeployChoiceRunAgain} {
		_, err := h.eng.ResolveDeployFailure(ctx(), "pat", "", flag, choice, "try again", "")
		wantCode(h.t, err, flow.CodeConflict)
		if err == nil || !strings.Contains(err.Error(), "run-again is withdrawn") {
			h.t.Fatal(err)
		}
	}
	_, err := h.eng.ResolveFlag(ctx(), "pat", "", flag, "try again")
	wantCode(h.t, err, flow.CodeConflict)
	_, err = h.eng.ResolveFlagAsOwner(ctx(), "pat", "", flag, "try again", "pat")
	wantCode(h.t, err, flow.CodeConflict)
	if h.eng.LastSeq() != before || !h.flagOpen(flag) || h.itemStatus("I1") != flow.ItemDeploying {
		h.t.Fatal("a withdrawn run-again changed state")
	}
	_, err = h.eng.ClaimDeploy(ctx(), "pat", "", flow.DeployClaimRequest{Runner: "watcher"})
	wantCode(h.t, err, flow.CodeNoWork)
}

func reportedRepeats(t *testing.T, events []flow.Event) map[string]int {
	t.Helper()
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Type != flow.EvDeployReported {
			continue
		}
		var data struct {
			FailedRepeats map[string]int `json:"failed_repeats"`
		}
		if err := json.Unmarshal(events[i].Data, &data); err != nil {
			t.Fatal(err)
		}
		return data.FailedRepeats
	}
	t.Fatal("no deploy_reported event")
	return nil
}

func TestDeployRetryLimitWithdrawsRunAgain(t *testing.T) {
	h := newHarness(t, nil)
	first := h.failedDeploy()
	h.wantRunAgain(first)
	if got := reportedRepeats(t, h.eng.EventsAfter(0, 0)); got["I1"] != 1 {
		t.Fatal(got)
	}
	before := h.eng.LastSeq()
	second := h.failAgain(deployFailed)
	if got := reportedRepeats(t, h.eng.EventsAfter(before, 0)); got["I1"] != 2 {
		t.Fatal(got)
	}
	question := h.deployQuestion(second)
	for _, want := range []string{"failed 2 times in a row with the same result: Schema publish failed", "run-again is withdrawn", "fix-forward, revert, deploy-done, drop"} {
		if !strings.Contains(question, want) {
			t.Fatalf("question %q lacks %q", question, want)
		}
	}
	if strings.Contains(question, "a plain answer queues the deploy again") {
		t.Fatal(question)
	}
	h.wantRunAgainWithdrawn(second)
	h.eng = h.reload()
	h.wantRunAgainWithdrawn(second)
	h.ok(h.eng.ResolveDeployFailure(ctx(), "pat", "", second, flow.DeployChoiceDeployDone, "ran it by hand", ""))
	h.wantDone("I1")
}

func TestDeployRetryLimitLeavesDropAvailable(t *testing.T) {
	h := newHarness(t, nil)
	h.failedDeploy()
	flag := h.failAgain(deployFailed)
	h.wantRunAgainWithdrawn(flag)
	h.ok(h.eng.ResolveDeployFailure(ctx(), "pat", "", flag, flow.DeployChoiceDrop, "not needed", ""))
	if h.itemStatus("I1") != flow.ItemDropped {
		t.Fatal(h.item("I1"))
	}
}

func TestDeployRetryCountResets(t *testing.T) {
	other := deployFailed
	other.Summary = "Migration timed out"
	rebuilt := deployFailed
	rebuilt.Build = "build-42"
	for name, between := range map[string]flow.DeployResult{"a changed summary": other, "a changed build": rebuilt} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, nil)
			h.failedDeploy()
			before := h.eng.LastSeq()
			flag := h.failAgain(between)
			if got := reportedRepeats(t, h.eng.EventsAfter(before, 0)); got["I1"] != 1 {
				t.Fatal(got)
			}
			h.wantRunAgain(flag)
			if q := h.deployQuestion(flag); !strings.Contains(q, "a plain answer queues the deploy again") {
				t.Fatal(q)
			}
			flag = h.failAgain(between)
			h.wantRunAgainWithdrawn(flag)
		})
	}
	t.Run("a result that is not a failure", func(t *testing.T) {
		h := newHarness(t, nil)
		h.failedDeploy()
		h.ok(h.eng.ResolveDeployFailure(ctx(), "pat", "", h.deployFailure("I1"), flow.DeployChoiceRunAgain, "try again", ""))
		h.reportDeploy(flow.DeployResult{Verdict: flow.VerdictNeedsPerson, Ask: "Approve the production window"})
		h.ok(h.eng.ResolveFlag(ctx(), "pat", "", h.openDeployAsk("I1").ID, "approved"))
		h.reportDeploy(deployFailed)
		h.wantRunAgain(h.deployFailure("I1"))
	})
}

func TestDeployRetryLimitSetting(t *testing.T) {
	t.Run("a higher limit allows more repeats", func(t *testing.T) {
		h := newHarness(t, nil)
		h.mergedForDeploy(1)
		h.ok(h.eng.SetReleaseSettings(ctx(), "operator", "", flow.DefaultWorkstream, flow.PartialReleaseSettings{DeployRetryLimit: new(3)}))
		h.reportDeploy(deployFailed)
		h.wantRunAgain(h.failAgain(deployFailed))
		flag := h.failAgain(deployFailed)
		if q := h.deployQuestion(flag); !strings.Contains(q, "failed 3 times in a row") {
			t.Fatal(q)
		}
		h.wantRunAgainWithdrawn(flag)
	})
	t.Run("zero turns the bound off", func(t *testing.T) {
		h := newHarness(t, nil)
		h.mergedForDeploy(1)
		h.ok(h.eng.SetReleaseSettings(ctx(), "operator", "", flow.DefaultWorkstream, flow.PartialReleaseSettings{DeployRetryLimit: new(0)}))
		h.reportDeploy(deployFailed)
		for range 3 {
			h.wantRunAgain(h.failAgain(deployFailed))
		}
		h.eng = h.reload()
		h.wantRunAgain(h.deployFailure("I1"))
	})
	t.Run("turning the bound off gives run-again back to an open ask", func(t *testing.T) {
		h := newHarness(t, nil)
		h.failedDeploy()
		flag := h.failAgain(deployFailed)
		h.wantRunAgainWithdrawn(flag)
		h.ok(h.eng.SetReleaseSettings(ctx(), "operator", "", flow.DefaultWorkstream, flow.PartialReleaseSettings{DeployRetryLimit: new(0)}))
		h.wantRunAgain(flag)
		h.ok(h.eng.ResolveFlag(ctx(), "pat", "", flag, "try again"))
		h.ok(h.eng.ClaimDeploy(ctx(), "pat", "", flow.DeployClaimRequest{Runner: "watcher"}))
	})
	t.Run("resolve, inherit and sources", func(t *testing.T) {
		h := newHarness(t, nil)
		check := func(eng *flow.Engine, workstream string, limit int, source string) {
			t.Helper()
			view := workstreamView(eng, workstream)
			if view.Release.DeployRetryLimit != limit || view.Sources["release.deploy_retry_limit"] != source {
				t.Fatalf("%s: limit %d from %q, want %d from %q", workstream, view.Release.DeployRetryLimit, view.Sources["release.deploy_retry_limit"], limit, source)
			}
		}
		check(h.eng, "default", flow.DefaultDeployRetryLimit, flow.SettingSourceBuiltIn)
		h.ok(h.eng.SetReleaseSettings(ctx(), "operator", "", "default", flow.PartialReleaseSettings{DeployRetryLimit: new(4)}))
		if again := h.ok(h.eng.SetReleaseSettings(ctx(), "operator", "", "default", flow.PartialReleaseSettings{DeployRetryLimit: new(4)})); len(again.Events) != 0 {
			t.Fatal("an unchanged setting wrote events")
		}
		check(h.eng, "default", 4, flow.SettingSourceWorkstream)
		check(h.reload(), "default", 4, flow.SettingSourceWorkstream)
		h.ok(h.eng.SetReleaseSettings(ctx(), "operator", "", "default", flow.PartialReleaseSettings{DeployRetryLimit: new(0)}))
		check(h.reload(), "default", 0, flow.SettingSourceWorkstream)
		h.ok(h.eng.InheritWorkstreamSettings(ctx(), "operator", "", "default", []string{"release.deploy_retry_limit"}))
		check(h.eng, "default", flow.DefaultDeployRetryLimit, flow.SettingSourceBuiltIn)
		check(h.reload(), "default", flow.DefaultDeployRetryLimit, flow.SettingSourceBuiltIn)
		if !slices.Contains(flow.WorkstreamSettingFields, "release.deploy_retry_limit") {
			t.Fatal(flow.WorkstreamSettingFields)
		}

		inherited := newHarness(t, func(cfg *flow.Config) {
			cfg.WorkstreamDefaults.Release = flow.PartialReleaseSettings{DeployRetryLimit: new(5)}
		})
		inherited.workstream("example", flow.PartialLimits{})
		check(inherited.eng, "example", 5, flow.SettingSourceDefaults)
		inherited.ok(inherited.eng.SetReleaseSettings(ctx(), "operator", "", "example", flow.PartialReleaseSettings{DeployRetryLimit: new(1)}))
		check(inherited.eng, "example", 1, flow.SettingSourceWorkstream)
		inherited.ok(inherited.eng.InheritWorkstreamSettings(ctx(), "operator", "", "example", []string{"release.deploy_retry_limit"}))
		check(inherited.eng, "example", 5, flow.SettingSourceDefaults)
	})
	t.Run("out-of-range values are refused", func(t *testing.T) {
		h := newHarness(t, nil)
		for _, limit := range []int{-1, 21} {
			refused(h, flow.CodeInvalid, "release deploy_retry_limit must be 0 (off) or 1 to 20", func() (flow.Result, error) {
				return h.eng.SetReleaseSettings(ctx(), "operator", "", "default", flow.PartialReleaseSettings{DeployRetryLimit: new(limit)})
			})
			if _, err := (flow.WorkstreamDefaults{Release: flow.PartialReleaseSettings{DeployRetryLimit: new(limit)}}).Canonical(); err == nil {
				t.Fatal("invalid defaults accepted")
			}
		}
	})
	t.Run("only an owner or operator, never a run token", func(t *testing.T) {
		h := newHarness(t, nil)
		h.ok(h.eng.AddCollaborator(ctx(), "operator", "", flow.DefaultWorkstream, "sam"))
		set := func(c ...string) func() (flow.Result, error) {
			return func() (flow.Result, error) {
				scoped := ctx()
				if len(c) > 1 {
					scoped = flow.WithRunGrant(ctx(), flow.RunGrant{RunID: "R1", Actor: c[0]})
				}
				return h.eng.SetReleaseSettings(scoped, c[0], "", flow.DefaultWorkstream, flow.PartialReleaseSettings{DeployRetryLimit: new(3)})
			}
		}
		refused(h, flow.CodeForbidden, "owner or operator", set("sam"))
		refused(h, flow.CodeForbidden, "a run token cannot manage workstream loops", set("operator", "run"))
		h.ok(set("operator")())
	})
}

func (h *harness) loadDeployLog(edit func(map[string]json.RawMessage)) {
	h.t.Helper()
	raw, err := os.ReadFile("testdata/pre_deploy_choice_failed.jsonl")
	if err != nil {
		h.t.Fatal(err)
	}
	var events []flow.Event
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	for scanner.Scan() {
		var event flow.Event
		if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
			h.t.Fatal(err)
		}
		if event.Type == flow.EvDeployReported {
			var data map[string]json.RawMessage
			if err := json.Unmarshal(event.Data, &data); err != nil {
				h.t.Fatal(err)
			}
			if _, ok := data["failed_repeats"]; ok {
				h.t.Fatal("fixture is not a pre-change log")
			}
			if edit != nil {
				edit(data)
			}
			if event.Data, err = json.Marshal(data); err != nil {
				h.t.Fatal(err)
			}
		}
		events = append(events, event)
	}
	h.store = store.NewMemory()
	if _, err := h.store.Append(ctx(), events); err != nil {
		h.t.Fatal(err)
	}
	h.eng = h.reload()
}

func TestDeployRetryCountThatCannotBeReadWithdrawsRunAgain(t *testing.T) {
	const flag = "F2"
	for name, repeats := range map[string]string{"zero": `{"I1":0}`, "missing item": `{"I9":1}`, "empty": `{}`, "null": `null`, "not a map": `"two"`, "a list": `[2]`} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, nil)
			h.loadDeployLog(func(data map[string]json.RawMessage) { data["failed_repeats"] = json.RawMessage(repeats) })
			h.wantRunAgainWithdrawn(flag)
			h.ok(h.eng.ResolveDeployFailure(ctx(), "pat", "", flag, flow.DeployChoiceDeployDone, "ran it by hand", ""))
			h.wantDone("I1")
		})
	}
	t.Run("an unreadable count stays unreadable on the next identical failure", func(t *testing.T) {
		h := newHarness(t, nil)
		h.loadDeployLog(func(data map[string]json.RawMessage) { data["failed_repeats"] = json.RawMessage(`{"I1":0}`) })
		h.ok(h.eng.SetReleaseSettings(ctx(), "operator", "", flow.DefaultWorkstream, flow.PartialReleaseSettings{DeployRetryLimit: new(0)}))
		before := h.eng.LastSeq()
		next := h.failAgain(deployFailed)
		if got := reportedRepeats(t, h.eng.EventsAfter(before, 0)); got["I1"] != 0 {
			t.Fatal(got)
		}
		h.ok(h.eng.SetReleaseSettings(ctx(), "operator", "", flow.DefaultWorkstream, flow.PartialReleaseSettings{DeployRetryLimit: new(5)}))
		h.wantRunAgainWithdrawn(next)
	})
	t.Run("the bound turned off ignores an unreadable count", func(t *testing.T) {
		h := newHarness(t, nil)
		h.loadDeployLog(func(data map[string]json.RawMessage) { data["failed_repeats"] = json.RawMessage(`{"I1":0}`) })
		h.ok(h.eng.SetReleaseSettings(ctx(), "operator", "", flow.DefaultWorkstream, flow.PartialReleaseSettings{DeployRetryLimit: new(0)}))
		h.wantRunAgain(flag)
	})
}

func TestDeployRetryLimitKeepsFixForward(t *testing.T) {
	h := newHarness(t, nil)
	h.failedDeploy()
	flag := h.failAgain(deployFailed)
	if q := h.deployQuestion(flag); !strings.HasSuffix(q, "choose how to continue: fix-forward, revert, deploy-done, drop. Answer with --choice CHOICE.") {
		t.Fatalf("question %q", q)
	}
	h.wantRunAgainWithdrawn(flag)
	res := h.ok(h.eng.ResolveDeployFailure(ctx(), "pat", "", flag, flow.DeployChoiceFixForward, "the schema needs a default", ""))
	if releaseEventCount(res, flow.EvDeployFixForward) != 1 {
		t.Fatal(res.Events)
	}
	if it := h.item("I1"); it.Status != flow.ItemExecuting || h.flagOpen(flag) || h.deployFailure("I1") != "" {
		t.Fatalf("%+v", it)
	}
}

// preChangeRepeatedDeployLog loads a log, written before counts were recorded, whose item failed twice in a row
// with the same result and has the second failure's ask open.
func (h *harness) preChangeRepeatedDeployLog() string {
	h.t.Helper()
	h.loadDeployLog(nil)
	flag := h.failAgain(deployFailed)
	events := h.eng.EventsAfter(0, 0)
	for i, event := range events {
		if event.Type != flow.EvDeployReported {
			continue
		}
		var data map[string]json.RawMessage
		if err := json.Unmarshal(event.Data, &data); err != nil {
			h.t.Fatal(err)
		}
		delete(data, "failed_repeats")
		raw, err := json.Marshal(data)
		if err != nil {
			h.t.Fatal(err)
		}
		events[i].Data = raw
	}
	h.store = store.NewMemory()
	if _, err := h.store.Append(ctx(), events); err != nil {
		h.t.Fatal(err)
	}
	h.eng = h.reload()
	if q := h.deployQuestion(flag); flag == "F2" || !strings.Contains(q, "run-again, fix-forward, revert, deploy-done, drop") || !strings.Contains(q, "a plain answer queues the deploy again") {
		h.t.Fatalf("%s is not a second pre-change failed-deploy ask: %q", flag, h.deployQuestion(flag))
	}
	return flag
}

func TestPreChangeDeployLogKeepsItsChoices(t *testing.T) {
	for name, answer := range map[string]func(h *harness, flag string) (flow.Result, error){
		"a plain answer": func(h *harness, flag string) (flow.Result, error) {
			return h.eng.ResolveFlag(ctx(), "pat", "", flag, "try again")
		},
		"run-again": func(h *harness, flag string) (flow.Result, error) {
			return h.eng.ResolveDeployFailure(ctx(), "pat", "", flag, flow.DeployChoiceRunAgain, "try again", "")
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, nil)
			flag := h.preChangeRepeatedDeployLog()
			h.wantRunAgain(flag)
			h.ok(answer(h, flag))
			if h.flagOpen(flag) || h.itemStatus("I1") != flow.ItemDeploying {
				t.Fatal(h.item("I1"))
			}
			h.ok(h.eng.ClaimDeploy(ctx(), "pat", "", flow.DeployClaimRequest{Runner: "watcher"}))
		})
	}
	t.Run("replays to the same flags and items as the log with counts", func(t *testing.T) {
		state := func(eng *flow.Engine) (out []byte) {
			eng.View(func(s *flow.State) {
				var err error
				if out, err = json.Marshal([]any{s.Flags, s.Items, s.ItemView("I1")}); err != nil {
					t.Fatal(err)
				}
			})
			return out
		}
		counted := newHarness(t, nil)
		counted.loadDeployLog(nil)
		counted.failAgain(deployFailed)
		old := newHarness(t, nil)
		old.preChangeRepeatedDeployLog()
		if got, want := state(old.eng), state(counted.reload()); !bytes.Equal(got, want) {
			t.Fatalf("pre-change replay differs:\n%s\n%s", got, want)
		}
	})
	t.Run("only failures recorded with a count reach the limit", func(t *testing.T) {
		h := newHarness(t, nil)
		h.preChangeRepeatedDeployLog()
		before := h.eng.LastSeq()
		flag := h.failAgain(deployFailed)
		if got := reportedRepeats(t, h.eng.EventsAfter(before, 0)); got["I1"] != 1 {
			t.Fatal(got)
		}
		h.wantRunAgain(flag)
		before = h.eng.LastSeq()
		flag = h.failAgain(deployFailed)
		if got := reportedRepeats(t, h.eng.EventsAfter(before, 0)); got["I1"] != 2 {
			t.Fatal(got)
		}
		h.wantRunAgainWithdrawn(flag)
	})
	t.Run("at a limit of 1 the next identical failure withdraws run-again", func(t *testing.T) {
		h := newHarness(t, nil)
		flag := h.preChangeRepeatedDeployLog()
		h.ok(h.eng.SetReleaseSettings(ctx(), "operator", "", flow.DefaultWorkstream, flow.PartialReleaseSettings{DeployRetryLimit: new(1)}))
		h.wantRunAgain(flag)
		h.wantRunAgainWithdrawn(h.failAgain(deployFailed))
	})
}

// After an upgrade, the open ask of a pre-change log ending in two identical failures keeps both answers that queue
// the deploy again, and only failures recorded after the upgrade count towards the limit.
func TestPreChangeDeployLogEndingInRepeatsAnswersRunAgain(t *testing.T) {
	for name, answer := range map[string]func(h *harness, flag string) (flow.Result, error){
		"a plain answer": func(h *harness, flag string) (flow.Result, error) {
			return h.eng.ResolveFlag(ctx(), "pat", "", flag, "try again")
		},
		"run-again": func(h *harness, flag string) (flow.Result, error) {
			return h.eng.ResolveDeployFailure(ctx(), "pat", "", flag, flow.DeployChoiceRunAgain, "try again", "")
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, nil)
			flag := h.preChangeRepeatedDeployLog()
			h.eng = h.reload()
			h.wantRunAgain(flag)
			h.ok(answer(h, flag))
			before := h.eng.LastSeq()
			h.reportDeploy(deployFailed)
			if got := reportedRepeats(t, h.eng.EventsAfter(before, 0)); got["I1"] != 1 {
				t.Fatalf("first identical failure after the upgrade counted %v, want 1", got)
			}
			flag = h.deployFailure("I1")
			if q := h.deployQuestion(flag); !strings.Contains(q, "a plain answer queues the deploy again") {
				t.Fatal(q)
			}
			h.eng = h.reload()
			h.wantRunAgain(flag)
			h.ok(answer(h, flag))
			before = h.eng.LastSeq()
			h.reportDeploy(deployFailed)
			if got := reportedRepeats(t, h.eng.EventsAfter(before, 0)); got["I1"] != 2 {
				t.Fatalf("second identical failure after the upgrade counted %v, want 2", got)
			}
			h.wantRunAgainWithdrawn(h.deployFailure("I1"))
		})
	}
}
