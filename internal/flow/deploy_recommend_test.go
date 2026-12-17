package flow_test

import (
	"bytes"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
)

func recommending(choice, reason string) flow.DeployResult {
	result := deployFailedWithEvidence
	result.Recommend, result.RecommendReason = choice, reason
	return result
}

func (h *harness) reportDeployRun(result flow.DeployResult) (string, flow.Result) {
	h.t.Helper()
	claim := h.ok(h.eng.ClaimDeploy(ctx(), "pat", "", flow.DeployClaimRequest{Runner: "watcher"}))
	run, _, _ := flow.DeployClaimFrom(claim)
	grant, err := h.eng.RunGrant(claim.RunToken)
	if err != nil {
		h.t.Fatal(err)
	}
	return run.RunID, h.ok(h.eng.ReportDeploy(flow.WithRunGrant(ctx(), grant), "pat", "", run.RunID, result, false))
}

func (h *harness) autoRunAgainOn() {
	h.t.Helper()
	h.ok(h.eng.SetReleaseSettings(ctx(), "operator", "", flow.DefaultWorkstream, flow.PartialReleaseSettings{DeployAutoRunAgain: new(true)}))
}

type runAgainAccepted struct {
	ItemID string `json:"item_id"`
	FlagID string `json:"flag_id"`
	RunID  string `json:"run_id"`
	Build  string `json:"build"`
	Reason string `json:"reason"`
}

func acceptedRunAgain(t *testing.T, events []flow.Event) []runAgainAccepted {
	t.Helper()
	var out []runAgainAccepted
	for _, event := range events {
		if event.Type != flow.EvDeployRunAgainAccepted {
			continue
		}
		var p runAgainAccepted
		if err := json.Unmarshal(event.Data, &p); err != nil {
			t.Fatal(err)
		}
		if event.Actor != flow.SystemActor {
			t.Fatalf("accepted by %q", event.Actor)
		}
		out = append(out, p)
	}
	return out
}

func TestDeployRecommendValidation(t *testing.T) {
	for _, choice := range []string{flow.DeployChoiceRunAgain, flow.DeployChoiceFixForward, flow.DeployChoiceRevert, flow.DeployChoiceDeployDone} {
		if err := recommending(choice, "the error is transient").Validate(); err != nil {
			t.Fatalf("%s: %v", choice, err)
		}
	}
	if err := deployFailed.Validate(); err != nil {
		t.Fatal(err)
	}
	done := deployedBuild
	done.Recommend, done.RecommendReason = flow.DeployChoiceDeployDone, "healthy"
	for name, result := range map[string]flow.DeployResult{
		"drop is not a recommendation":    recommending(flow.DeployChoiceDrop, "not needed"),
		"an unknown value":                recommending("retry", "transient"),
		"a recommendation needs a reason": recommending(flow.DeployChoiceRunAgain, " "),
		"a reason needs a recommendation": recommending("", "transient"),
		"a multi-line reason":             recommending(flow.DeployChoiceRunAgain, "line one\nline two"),
		"an overlong reason":              recommending(flow.DeployChoiceRunAgain, strings.Repeat("x", 501)),
		"a reason holding a run token":    recommending(flow.DeployChoiceRunAgain, "token mrt_R1_"+strings.Repeat("a", 43)),
		"only a failed verdict":           done,
	} {
		t.Run(name, func(t *testing.T) {
			wantCode(t, result.Validate(), flow.CodeInvalid)
		})
	}
	var decoded flow.DeployResult
	decoder := json.NewDecoder(strings.NewReader(`{"verdict":"failed","summary":"Schema publish failed","recommend":"revert","recommend_reason":"the schema change is not backwards compatible"}`))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&decoded); err != nil || decoded.Recommend != flow.DeployChoiceRevert || decoded.Validate() != nil {
		t.Fatal(decoded, err)
	}
	decoder = json.NewDecoder(strings.NewReader(`{"verdict":"failed","summary":"Schema publish failed","recommendation":"revert"}`))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(new(flow.DeployResult)); err == nil {
		t.Fatal("an unknown field was accepted")
	}
}

func TestDeployAskPresentsTheRecommendation(t *testing.T) {
	for _, choice := range []string{flow.DeployChoiceRunAgain, flow.DeployChoiceFixForward, flow.DeployChoiceRevert, flow.DeployChoiceDeployDone} {
		t.Run(choice, func(t *testing.T) {
			h := newHarness(t, nil)
			flag := h.failedDeployWith(recommending(choice, "the error is transient"))
			if q := h.deployQuestion(flag); !strings.Contains(q, "The deploy watcher recommends "+choice+": the error is transient. Choose how to continue: run-again, fix-forward, revert, deploy-done, drop.") {
				t.Fatalf("question %q", q)
			}
			if !h.flagOpen(flag) || !slices.Equal(h.deployChoices("I1"), flow.DeployChoices) {
				t.Fatal("a recommendation changed the ask")
			}
			if acceptedRunAgain(t, h.eng.EventsAfter(0, 0)) != nil {
				t.Fatal("a recommendation was acted on with the setting off")
			}
		})
	}
	t.Run("without a recommendation", func(t *testing.T) {
		h := newHarness(t, nil)
		flag := h.failedDeployWith(deployFailedWithEvidence)
		if q := h.deployQuestion(flag); strings.Contains(q, "recommends") {
			t.Fatalf("question %q", q)
		}
		h.eng.View(func(s *flow.State) {
			if rec := s.Items["I1"].Deploy; rec.Recommend != "" || rec.RecommendReason != "" {
				t.Fatalf("%+v", rec)
			}
		})
	})
	t.Run("on a question that withdraws run-again", func(t *testing.T) {
		h := newHarness(t, nil)
		h.failedDeploy()
		flag := h.failAgain(recommending(flow.DeployChoiceRevert, "the schema change is not backwards compatible"))
		if q := h.deployQuestion(flag); !strings.Contains(q, "The deploy watcher recommends revert: the schema change is not backwards compatible. run-again is withdrawn") {
			t.Fatalf("question %q", q)
		}
	})
}

func TestDeployRecommendReasonIsRecordedInFollowUpSliceNotes(t *testing.T) {
	for _, choice := range []string{flow.DeployChoiceFixForward, flow.DeployChoiceRevert} {
		t.Run(choice, func(t *testing.T) {
			h := newHarness(t, nil)
			flag := h.failedDeployWith(recommending(choice, "the schema change is not backwards compatible"))
			h.ok(h.eng.ResolveDeployFailure(ctx(), "pat", "", flag, choice, "roll it back", ""))
			notes := h.item("I1").Amend.Patch[0].Notes
			for _, want := range []string{"Deploy watcher's recommendation (" + choice + "): the schema change is not backwards compatible\nOwner's text (pat): roll it back\n"} {
				if !strings.Contains(notes, want) {
					t.Fatalf("slice notes miss %q: %s", want, notes)
				}
			}
		})
	}
	t.Run("a different recommendation is recorded as given", func(t *testing.T) {
		h := newHarness(t, nil)
		flag := h.failedDeployWith(recommending(flow.DeployChoiceRunAgain, "the error is transient"))
		h.ok(h.eng.ResolveDeployFailure(ctx(), "pat", "", flag, flow.DeployChoiceFixForward, "it is not transient", ""))
		if notes := h.item("I1").Amend.Patch[0].Notes; !strings.Contains(notes, "Deploy watcher's recommendation (run-again): the error is transient\n") {
			t.Fatal(notes)
		}
	})
	t.Run("without a recommendation", func(t *testing.T) {
		h := newHarness(t, nil)
		flag := h.failedDeployWith(deployFailedWithEvidence)
		h.ok(h.eng.ResolveDeployFailure(ctx(), "pat", "", flag, flow.DeployChoiceFixForward, "fix it", ""))
		if notes := h.item("I1").Amend.Patch[0].Notes; strings.Contains(notes, "recommendation") {
			t.Fatal(notes)
		}
	})
}

func TestDeployAutoRunAgainAcceptsOncePerBuild(t *testing.T) {
	h := newHarness(t, nil)
	h.mergedForDeploy(1)
	h.autoRunAgainOn()
	h.ok(h.eng.SetReleaseSettings(ctx(), "operator", "", flow.DefaultWorkstream, flow.PartialReleaseSettings{DeployRetryLimit: new(0)}))
	transient := recommending(flow.DeployChoiceRunAgain, "the error is transient")
	transient.Build = "41"
	before := h.eng.LastSeq()
	runID, res := h.reportDeployRun(transient)
	accepted := acceptedRunAgain(t, res.Events)
	if len(accepted) != 1 || accepted[0].RunID != runID || accepted[0].ItemID != "I1" || accepted[0].Build != "41" || accepted[0].Reason != "the error is transient" {
		t.Fatalf("%+v", accepted)
	}
	var resolved bool
	for _, event := range h.eng.EventsAfter(before, 0) {
		if event.Type == flow.EvFlagResolved && strings.Contains(string(event.Data), `"flag_id":"`+accepted[0].FlagID+`"`) {
			resolved = event.Actor == flow.SystemActor && strings.Contains(string(event.Data), `"resolution":"answered"`) && strings.Contains(string(event.Data), "run-again: accepted automatically on the recommendation of deploy run "+runID)
		}
	}
	if !resolved || h.flagOpen(accepted[0].FlagID) || h.deployFailure("I1") != "" || h.itemStatus("I1") != flow.ItemDeploying {
		t.Fatal("the failed-deploy ask was not answered with run-again")
	}
	if status := h.deployStatus("I1"); status.State != flow.StageQueued || status.Line != "Queued again automatically on the recommendation of deploy run "+runID {
		t.Fatal(status)
	}
	h.eng = h.reload()
	if status := h.deployStatus("I1"); status.Line != "Queued again automatically on the recommendation of deploy run "+runID {
		t.Fatal(status)
	}

	_, res = h.reportDeployRun(transient)
	if acceptedRunAgain(t, res.Events) != nil {
		t.Fatal("run-again was accepted twice for one build")
	}
	flag := h.deployFailure("I1")
	if flag == "" || !h.flagOpen(flag) || !strings.Contains(h.deployQuestion(flag), "The deploy watcher recommends run-again") {
		t.Fatal("the second failure of the build did not wait for the owner")
	}
	if status := h.deployStatus("I1"); status.State != flow.StageFailed {
		t.Fatal(status)
	}
	h.ok(h.eng.ResolveDeployFailure(ctx(), "pat", "", flag, flow.DeployChoiceRunAgain, "try again", ""))
	if status := h.deployStatus("I1"); status.Line != "Queued again after the owner answered" {
		t.Fatal(status)
	}

	h.eng = h.reload()
	_, res = h.reportDeployRun(transient)
	if acceptedRunAgain(t, res.Events) != nil {
		t.Fatal("a reload forgot the build's automatic acceptance")
	}
	h.ok(h.eng.ResolveDeployFailure(ctx(), "pat", "", h.deployFailure("I1"), flow.DeployChoiceRunAgain, "try again", ""))

	rebuilt := transient
	rebuilt.Build = "42"
	_, res = h.reportDeployRun(rebuilt)
	if acceptedRunAgain(t, res.Events) != nil {
		t.Fatal("a new build string re-queued the same merge automatically")
	}
	flag = h.deployFailure("I1")
	if flag == "" || !h.flagOpen(flag) {
		t.Fatal("a renamed build did not wait for the owner")
	}

	h.ok(h.eng.ResolveDeployFailure(ctx(), "pat", "", flag, flow.DeployChoiceFixForward, "fix the schema", ""))
	h.approveFixForward()
	h.mergeFollowUp(11)
	if h.itemStatus("I1") != flow.ItemDeploying {
		t.Fatal(h.item("I1"))
	}
	runID, res = h.reportDeployRun(rebuilt)
	if accepted := acceptedRunAgain(t, res.Events); len(accepted) != 1 || accepted[0].RunID != runID || accepted[0].Build != "42" {
		t.Fatalf("the next merge was not accepted: %+v", accepted)
	}
	if got := acceptedRunAgain(t, h.eng.EventsAfter(0, 0)); len(got) != 2 {
		t.Fatalf("%+v", got)
	}
	h.ok(h.eng.ClaimDeploy(ctx(), "pat", "", flow.DeployClaimRequest{Runner: "watcher"}))
}

func TestDeployAutoRunAgainAcceptsEveryItemOfTheBuild(t *testing.T) {
	h := newHarness(t, nil)
	h.mergedForDeploy(2)
	h.autoRunAgainOn()
	runID, res := h.reportDeployRun(recommending(flow.DeployChoiceRunAgain, "the error is transient"))
	accepted := acceptedRunAgain(t, res.Events)
	if len(accepted) != 2 || accepted[0].ItemID != "I1" || accepted[1].ItemID != "I2" || accepted[0].RunID != runID || accepted[1].RunID != runID {
		t.Fatalf("%+v", accepted)
	}
	claim := h.ok(h.eng.ClaimDeploy(ctx(), "pat", "", flow.DeployClaimRequest{Runner: "watcher"}))
	if _, items, _ := flow.DeployClaimFrom(claim); !slices.Equal(items, []string{"I1", "I2"}) {
		t.Fatal(items)
	}
}

func TestDeployAutoRunAgainDoesNothingUnlessItApplies(t *testing.T) {
	for name, c := range map[string]struct {
		on     bool
		limit  int
		result flow.DeployResult
	}{
		"the setting off":                  {false, flow.DefaultDeployRetryLimit, recommending(flow.DeployChoiceRunAgain, "the error is transient")},
		"no recommendation":                {true, flow.DefaultDeployRetryLimit, deployFailedWithEvidence},
		"a fix-forward recommendation":     {true, flow.DefaultDeployRetryLimit, recommending(flow.DeployChoiceFixForward, "needs a code change")},
		"a revert recommendation":          {true, flow.DefaultDeployRetryLimit, recommending(flow.DeployChoiceRevert, "roll back")},
		"a deploy-done recommendation":     {true, flow.DefaultDeployRetryLimit, recommending(flow.DeployChoiceDeployDone, "it is healthy")},
		"run-again withdrawn by the bound": {true, 1, recommending(flow.DeployChoiceRunAgain, "the error is transient")},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t, nil)
			h.mergedForDeploy(1)
			if c.on {
				h.autoRunAgainOn()
			}
			h.ok(h.eng.SetReleaseSettings(ctx(), "operator", "", flow.DefaultWorkstream, flow.PartialReleaseSettings{DeployRetryLimit: new(c.limit)}))
			_, res := h.reportDeployRun(c.result)
			if acceptedRunAgain(t, res.Events) != nil {
				t.Fatal("run-again was accepted automatically")
			}
			for _, event := range res.Events {
				if event.Type == flow.EvFlagResolved {
					t.Fatal(string(event.Data))
				}
			}
			if flag := h.deployFailure("I1"); flag == "" || !h.flagOpen(flag) {
				t.Fatal("the failed deploy does not wait for the owner")
			}
			_, err := h.eng.ClaimDeploy(ctx(), "pat", "", flow.DeployClaimRequest{Runner: "watcher"})
			wantCode(t, err, flow.CodeNoWork)
		})
	}
}

func TestDeployAutoRunAgainSetting(t *testing.T) {
	t.Run("resolve, inherit and sources", func(t *testing.T) {
		h := newHarness(t, nil)
		check := func(eng *flow.Engine, workstream string, on bool, source string) {
			t.Helper()
			view := workstreamView(eng, workstream)
			if view.Release.DeployAutoRunAgain != on || view.Sources["release.deploy_auto_run_again"] != source {
				t.Fatalf("%s: %v from %q, want %v from %q", workstream, view.Release.DeployAutoRunAgain, view.Sources["release.deploy_auto_run_again"], on, source)
			}
		}
		check(h.eng, "default", false, flow.SettingSourceBuiltIn)
		h.autoRunAgainOn()
		if again := h.ok(h.eng.SetReleaseSettings(ctx(), "operator", "", "default", flow.PartialReleaseSettings{DeployAutoRunAgain: new(true)})); len(again.Events) != 0 {
			t.Fatal("an unchanged setting wrote events")
		}
		check(h.eng, "default", true, flow.SettingSourceWorkstream)
		check(h.reload(), "default", true, flow.SettingSourceWorkstream)
		h.ok(h.eng.InheritWorkstreamSettings(ctx(), "operator", "", "default", []string{"release.deploy_auto_run_again"}))
		check(h.eng, "default", false, flow.SettingSourceBuiltIn)
		check(h.reload(), "default", false, flow.SettingSourceBuiltIn)
		if !slices.Contains(flow.WorkstreamSettingFields, "release.deploy_auto_run_again") {
			t.Fatal(flow.WorkstreamSettingFields)
		}

		inherited := newHarness(t, func(cfg *flow.Config) {
			cfg.WorkstreamDefaults.Release = flow.PartialReleaseSettings{DeployAutoRunAgain: new(true)}
		})
		inherited.workstream("example", flow.PartialLimits{})
		check(inherited.eng, "example", true, flow.SettingSourceDefaults)
		inherited.ok(inherited.eng.SetReleaseSettings(ctx(), "operator", "", "example", flow.PartialReleaseSettings{DeployAutoRunAgain: new(false)}))
		check(inherited.eng, "example", false, flow.SettingSourceWorkstream)
		inherited.ok(inherited.eng.InheritWorkstreamSettings(ctx(), "operator", "", "example", []string{"release.deploy_auto_run_again"}))
		check(inherited.eng, "example", true, flow.SettingSourceDefaults)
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
				return h.eng.SetReleaseSettings(scoped, c[0], "", flow.DefaultWorkstream, flow.PartialReleaseSettings{DeployAutoRunAgain: new(true)})
			}
		}
		refused(h, flow.CodeForbidden, "owner or operator", set("sam"))
		refused(h, flow.CodeForbidden, "a run token cannot manage workstream loops", set("operator", "run"))
		h.ok(set("operator")())
	})
}

func TestPreRecommendDeployLogReplaysUnchanged(t *testing.T) {
	h := newHarness(t, nil)
	got := h.loadPreDeployChoiceLog()
	want, err := os.ReadFile("testdata/pre_deploy_choice_failed.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("old log replayed to a different state:\n%s", got)
	}
	flag := h.deployFailure("I1")
	h.eng.View(func(s *flow.State) {
		rec := s.Items["I1"].Deploy
		if rec.Recommend != "" || rec.RecommendReason != "" || rec.AutoRunAgain != "" {
			t.Fatalf("%+v", rec)
		}
		if view := s.Workstreams[flow.DefaultWorkstream].ReleaseSettings(); view.DeployAutoRunAgain {
			t.Fatal("the setting is on in an old log")
		}
		if strings.Contains(s.Flags[flag].Question, "recommends") {
			t.Fatal(s.Flags[flag].Question)
		}
	})
	h.autoRunAgainOn()
	if !h.flagOpen(flag) {
		t.Fatal("turning the setting on answered an open ask")
	}
	h.ok(h.eng.ResolveFlag(ctx(), "pat", "", flag, "try again"))
	_, res := h.reportDeployRun(recommending(flow.DeployChoiceRunAgain, "the error is transient"))
	if len(acceptedRunAgain(t, res.Events)) != 1 {
		t.Fatal("the first recommendation after an old log was not accepted")
	}
}
