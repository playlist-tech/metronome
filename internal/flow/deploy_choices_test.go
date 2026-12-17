package flow_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

var deployFailed = flow.DeployResult{Verdict: flow.VerdictFailed, Summary: "Schema publish failed", Link: "https://example.com/pipelines/7"}

func (h *harness) failedDeploy() string {
	h.t.Helper()
	h.mergedForDeploy(1)
	h.reportDeploy(deployFailed)
	flag := h.deployFailure("I1")
	if flag == "" || !h.eng.IsDeployFailureAsk(flag) {
		h.t.Fatal("the failed deploy raised no failed-deploy ask")
	}
	return flag
}

func (h *harness) deployFailure(id string) (flag string) {
	h.eng.View(func(s *flow.State) { flag = s.ItemView(id).DeployFailure })
	return flag
}

func (h *harness) flagOpen(id string) (open bool) {
	h.eng.View(func(s *flow.State) { open = s.Flags[id] != nil && !s.Flags[id].Closed })
	return open
}

func TestDeployFailureChoices(t *testing.T) {
	for _, choice := range []string{"", flow.DeployChoiceRunAgain} {
		t.Run("run again "+choice, func(t *testing.T) {
			h := newHarness(t, nil)
			flag := h.failedDeploy()
			h.ok(h.eng.ResolveDeployFailure(ctx(), "pat", "", flag, choice, "try again", ""))
			if h.itemStatus("I1") != flow.ItemDeploying || h.flagOpen(flag) || h.deployFailure("I1") != "" {
				t.Fatal(h.item("I1"))
			}
			if status := h.deployStatus("I1"); status.State != flow.StageQueued || status.Line != "Queued again after the owner answered" {
				t.Fatal(status)
			}
			h.ok(h.eng.ClaimDeploy(ctx(), "pat", "", flow.DeployClaimRequest{Runner: "watcher"}))
		})
	}
	t.Run("fix-forward", func(t *testing.T) {
		h := newHarness(t, nil)
		flag := h.failedDeploy()
		h.ok(h.eng.ResolveDeployFailure(ctx(), "pat", "", flag, flow.DeployChoiceFixForward, "patch it", ""))
		if it := h.item("I1"); it.Status != flow.ItemExecuting || h.flagOpen(flag) || it.DeployFailure != "" || !it.AmendPending() {
			t.Fatal(it)
		}
	})
	t.Run("revert", func(t *testing.T) {
		h := newHarness(t, nil)
		flag := h.failedDeploy()
		h.ok(h.eng.ResolveDeployFailure(ctx(), "pat", "", flag, flow.DeployChoiceRevert, "roll back", ""))
		if it := h.item("I1"); it.Status != flow.ItemExecuting || h.flagOpen(flag) || it.DeployFailure != "" || !it.AmendPending() {
			t.Fatal(it)
		}
	})
	t.Run("fix-forward needs text", func(t *testing.T) {
		h := newHarness(t, nil)
		flag := h.failedDeploy()
		before := h.eng.LastSeq()
		_, err := h.eng.ResolveDeployFailure(ctx(), "pat", "", flag, flow.DeployChoiceFixForward, "  ", "")
		wantCode(t, err, flow.CodeInvalid)
		if h.eng.LastSeq() != before || !h.flagOpen(flag) || h.itemStatus("I1") != flow.ItemDeploying {
			t.Fatal("a refused fix-forward changed state", h.item("I1"))
		}
	})
	t.Run("deploy-done", func(t *testing.T) {
		h := newHarness(t, nil)
		flag := h.failedDeploy()
		res := h.ok(h.eng.ResolveDeployFailure(ctx(), "pat", "dd", flag, flow.DeployChoiceDeployDone, "ran the pipeline by hand", ""))
		h.wantDone("I1")
		if status := h.deployStatus("I1"); status.State != flow.StageDone || status.By != "pat" || !strings.HasPrefix(status.Line, "Deployed by hand") {
			t.Fatal(status)
		}
		h.eng.View(func(s *flow.State) {
			if f := s.Flags[flag]; !f.Closed || f.Answer != "deploy-done: ran the pipeline by hand" {
				t.Fatal(f)
			}
		})
		if releaseEventCount(res, flow.EvDeployRecorded) != 1 {
			t.Fatal(res.Events)
		}
		before := h.eng.LastSeq()
		if again := h.ok(h.eng.ResolveDeployFailure(ctx(), "pat", "dd", flag, flow.DeployChoiceDeployDone, "ran the pipeline by hand", "")); !again.Duplicate || h.eng.LastSeq() != before {
			t.Fatal("a retry with the same request ID appended", again)
		}
	})
	t.Run("drop", func(t *testing.T) {
		h := newHarness(t, nil)
		flag := h.failedDeploy()
		h.ok(h.eng.ResolveDeployFailure(ctx(), "pat", "", flag, flow.DeployChoiceDrop, "not needed", ""))
		it := h.item("I1")
		if it.Status != flow.ItemDropped || it.Finish == nil || it.Finish.Reason != "not needed" || h.flagOpen(flag) {
			t.Fatal(it)
		}
	})
	t.Run("the ask names the choices and a plain answer", func(t *testing.T) {
		h := newHarness(t, nil)
		flag := h.failedDeploy()
		h.eng.View(func(s *flow.State) {
			question := s.Flags[flag].Question
			for _, choice := range flow.DeployChoices {
				if !strings.Contains(question, choice) {
					t.Fatal(choice, question)
				}
			}
			if !strings.Contains(question, "a plain answer queues the deploy again") {
				t.Fatal(question)
			}
		})
	})
	t.Run("unknown and release choices are refused", func(t *testing.T) {
		h := newHarness(t, nil)
		flag := h.failedDeploy()
		before := h.eng.LastSeq()
		for _, choice := range []string{"nonsense", flow.ReleaseChoiceReleaseDone} {
			_, err := h.eng.ResolveDeployFailure(ctx(), "pat", "", flag, choice, "x", "")
			wantCode(t, err, flow.CodeInvalid)
		}
		if h.eng.LastSeq() != before || !h.flagOpen(flag) {
			t.Fatal("a refused choice changed state")
		}
	})
}

func TestDeployFailureHasNoDefault(t *testing.T) {
	h := newHarness(t, nil)
	flag := h.failedDeploy()
	before := h.eng.LastSeq()
	h.clock.advance(3 * h.cfg.AskTimeout)
	h.ok(h.eng.Tick(ctx()))
	if !h.flagOpen(flag) || h.itemStatus("I1") != flow.ItemDeploying || h.deployFailure("I1") != flag {
		t.Fatal("an unanswered failed-deploy ask changed", h.item("I1"))
	}
	for _, event := range h.eng.EventsAfter(before, 0) {
		if event.Type == flow.EvFlagResolved || event.Type == flow.EvDeployRecorded || event.Type == flow.EvItemDropped || event.Type == flow.EvItemDone {
			t.Fatalf("an unanswered ask produced %s", event.Type)
		}
	}
	_, err := h.eng.ClaimDeploy(ctx(), "pat", "", flow.DeployClaimRequest{Runner: "watcher"})
	wantCode(t, err, flow.CodeNoWork)
	h.ok(h.eng.ResolveFlag(ctx(), "pat", "", flag, "go again"))
	h.ok(h.eng.ClaimDeploy(ctx(), "pat", "", flow.DeployClaimRequest{Runner: "watcher"}))
}

func TestDeployChoicesAreRefusedOnOtherAsks(t *testing.T) {
	choices := []string{flow.DeployChoiceFixForward, flow.DeployChoiceRevert, flow.DeployChoiceDeployDone, flow.DeployChoiceDrop}
	refused := func(t *testing.T, h *harness, flag string) {
		t.Helper()
		if h.eng.IsDeployFailureAsk(flag) {
			t.Fatal("not a failed-deploy ask, but recognised as one")
		}
		before := h.eng.LastSeq()
		for _, choice := range choices {
			_, err := h.eng.ResolveDeployFailure(ctx(), "pat", "", flag, choice, "x", "")
			wantCode(t, err, flow.CodeConflict)
		}
		if h.eng.LastSeq() != before {
			t.Fatal("a refused choice changed state")
		}
	}
	t.Run("needs person", func(t *testing.T) {
		h := newHarness(t, nil)
		h.mergedForDeploy(1)
		h.reportDeploy(flow.DeployResult{Verdict: flow.VerdictNeedsPerson, Ask: "Approve the production window"})
		var flag string
		h.eng.View(func(s *flow.State) {
			for _, f := range s.Flags {
				if !f.Closed && f.Subject.ID == "I1" {
					flag = f.ID
				}
			}
		})
		refused(t, h, flag)
	})
	t.Run("an ask raised after the failure was answered", func(t *testing.T) {
		h := newHarness(t, nil)
		failure := h.failedDeploy()
		h.ok(h.eng.ResolveFlag(ctx(), "pat", "", failure, "try again"))
		res := h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskDecide, "Hold the deploy?", "pat"))
		var raised struct {
			FlagID string `json:"flag_id"`
		}
		json.Unmarshal(res.Events[0].Data, &raised)
		refused(t, h, raised.FlagID)
		if h.eng.RaisedForFailedDeploy(raised.FlagID) {
			t.Fatal("a later ask is taken for the failure ask")
		}
	})
	t.Run("a failed release", func(t *testing.T) {
		h := newHarness(t, nil)
		flag, _ := h.failedRelease("")
		refused(t, h, flag)
		h.ok(h.eng.ResolveReleaseFailure(ctx(), "pat", "", flag, flow.ReleaseChoiceDrop, "not needed"))
	})
	t.Run("the failed-release refusal is unchanged on a failed deploy", func(t *testing.T) {
		h := newHarness(t, nil)
		flag := h.failedDeploy()
		_, err := h.eng.ResolveReleaseFailure(ctx(), "pat", "", flag, flow.ReleaseChoiceReleaseDone, "x")
		wantCode(t, err, flow.CodeConflict)
		_, err = h.eng.ResolveReleaseFailure(ctx(), "pat", "", flag, flow.DeployChoiceDeployDone, "x")
		wantCode(t, err, flow.CodeInvalid)
		_, err = h.eng.ResolveReleaseFailure(ctx(), "pat", "", flag, flow.DeployChoiceRevert, "x")
		wantCode(t, err, flow.CodeInvalid)
		if !h.flagOpen(flag) {
			t.Fatal("the failed-deploy ask closed")
		}
	})
}

func signedInFailedDeploy(t *testing.T) (*harness, string) {
	t.Helper()
	h := newHarness(t, nil)
	flag := h.failedDeploy()
	h.ok(h.eng.AddCollaborator(ctx(), "operator", "", flow.DefaultWorkstream, "sam"))
	h.cfg.SignIn = true
	h.eng = h.reload()
	return h, flag
}

func TestDeployFailureChoiceAuthority(t *testing.T) {
	choices := []string{flow.DeployChoiceRevert, flow.DeployChoiceDeployDone, flow.DeployChoiceDrop}
	for _, actor := range []string{"pat", "approver", "operator"} {
		for _, choice := range choices {
			t.Run(actor+" "+choice, func(t *testing.T) {
				h, flag := signedInFailedDeploy(t)
				if actor == "pat" {
					h.ok(h.eng.AddCollaborator(ctx(), "operator", "", flow.DefaultWorkstream, "pat"))
				}
				h.ok(h.eng.ResolveDeployFailure(ctx(), actor, "", flag, choice, "decided", ""))
				if h.flagOpen(flag) || h.itemStatus("I1") == flow.ItemDeploying {
					t.Fatal(h.item("I1"))
				}
			})
		}
	}
	t.Run("collaborators, strangers and unroled owners are refused", func(t *testing.T) {
		h, flag := signedInFailedDeploy(t)
		before := h.eng.LastSeq()
		for _, actor := range []string{"sam", "stranger", "pat"} {
			for _, choice := range append(choices, flow.DeployChoiceFixForward) {
				_, err := h.eng.ResolveDeployFailure(ctx(), actor, "", flag, choice, "x", "")
				wantCode(t, err, flow.CodeForbidden)
			}
			for _, choice := range []string{flow.DeployChoiceFixForward, flow.DeployChoiceRevert} {
				_, err := h.eng.FixDeploy(ctx(), actor, "", "I1", choice, "x")
				wantCode(t, err, flow.CodeForbidden)
			}
		}
		if h.eng.LastSeq() != before || !h.flagOpen(flag) {
			t.Fatal("a refused choice changed state")
		}
	})
	t.Run("run tokens are refused", func(t *testing.T) {
		h := newHarness(t, nil)
		h.mergedForDeploy(1)
		claim := h.ok(h.eng.ClaimDeploy(ctx(), "pat", "", flow.DeployClaimRequest{Runner: "watcher"}))
		run, _, _ := flow.DeployClaimFrom(claim)
		grant, err := h.eng.RunGrant(claim.RunToken)
		if err != nil {
			t.Fatal(err)
		}
		scoped := flow.WithRunGrant(ctx(), grant)
		h.ok(h.eng.ReportDeploy(scoped, "pat", "", run.RunID, deployFailed, false))
		flag := h.deployFailure("I1")
		before := h.eng.LastSeq()
		for _, choice := range append(choices, "", flow.DeployChoiceRunAgain, flow.DeployChoiceFixForward) {
			_, err := h.eng.ResolveDeployFailure(scoped, "pat", "", flag, choice, "x", "")
			wantCode(t, err, flow.CodeForbidden)
		}
		for _, choice := range []string{flow.DeployChoiceFixForward, flow.DeployChoiceRevert} {
			_, err := h.eng.FixDeploy(scoped, "pat", "", "I1", choice, "x")
			wantCode(t, err, flow.CodeForbidden)
		}
		if h.eng.LastSeq() != before || !h.flagOpen(flag) {
			t.Fatal("a run token changed state")
		}
	})
	for _, choice := range []string{"", flow.DeployChoiceRunAgain} {
		t.Run("an unroled addressee can still run again "+choice, func(t *testing.T) {
			h, flag := signedInFailedDeploy(t)
			for _, refused := range []string{flow.DeployChoiceDeployDone, flow.DeployChoiceRevert} {
				_, err := h.eng.ResolveDeployFailure(ctx(), "pat", "", flag, refused, "x", "")
				wantCode(t, err, flow.CodeForbidden)
			}
			h.ok(h.eng.ResolveDeployFailure(ctx(), "pat", "", flag, choice, "try again", ""))
			if h.flagOpen(flag) || h.itemStatus("I1") != flow.ItemDeploying {
				t.Fatal(h.item("I1"))
			}
		})
	}
}

func (h *harness) loadPreDeployChoiceLog() []byte {
	h.t.Helper()
	raw, err := os.ReadFile("testdata/pre_deploy_choice_failed.jsonl")
	if err != nil {
		h.t.Fatal(err)
	}
	var events []flow.Event
	state := flow.NewState()
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	for scanner.Scan() {
		var event flow.Event
		if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
			h.t.Fatal(err)
		}
		if strings.Contains(string(event.Data), "deploy-done") || strings.Contains(string(event.Data), "--choice") {
			h.t.Fatalf("fixture is not a pre-change log: %s", event.Data)
		}
		if err := state.Apply(event); err != nil {
			h.t.Fatal(err)
		}
		events = append(events, event)
	}
	h.store = store.NewMemory()
	if _, err := h.store.Append(ctx(), events); err != nil {
		h.t.Fatal(err)
	}
	h.eng = h.reload()
	got, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		h.t.Fatal(err)
	}
	return append(got, '\n')
}

func TestPreDeployChoiceLogReplaysUnchanged(t *testing.T) {
	const flag = "F2"
	load := func(t *testing.T) *harness {
		h := newHarness(t, nil)
		got := h.loadPreDeployChoiceLog()
		want, err := os.ReadFile("testdata/pre_deploy_choice_failed.golden.json")
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Fatalf("old log replayed to a different state:\n%s", got)
		}
		if h.itemStatus("I1") != flow.ItemDeploying || !h.flagOpen(flag) || h.deployFailure("I1") != flag {
			t.Fatalf("replayed state: %+v", h.item("I1"))
		}
		h.eng.View(func(s *flow.State) {
			if q := s.Flags[flag].Question; !strings.HasSuffix(q, "Answer to queue the deploy again.") {
				t.Fatalf("the old ask's question changed: %q", q)
			}
		})
		return h
	}
	t.Run("plain answer, as before", func(t *testing.T) {
		h := load(t)
		h.ok(h.eng.ResolveFlag(ctx(), "pat", "", flag, "try again"))
		h.ok(h.eng.ClaimDeploy(ctx(), "pat", "", flow.DeployClaimRequest{Runner: "watcher"}))
	})
	t.Run("board answer by owner, as before", func(t *testing.T) {
		h := load(t)
		h.ok(h.eng.ResolveFlagAsOwner(ctx(), "pat", "", flag, "try again", "pat"))
		h.ok(h.eng.ClaimDeploy(ctx(), "pat", "", flow.DeployClaimRequest{Runner: "watcher"}))
	})
	t.Run("deploy recorded by hand, as before", func(t *testing.T) {
		h := load(t)
		h.ok(h.eng.RecordDeploy(ctx(), "pat", "", "I1", "", ""))
		h.wantDone("I1")
	})
	for _, choice := range []string{flow.DeployChoiceRunAgain, flow.DeployChoiceDeployDone, flow.DeployChoiceDrop} {
		t.Run("the "+choice+" choice works on an old ask", func(t *testing.T) {
			h := load(t)
			h.ok(h.eng.ResolveDeployFailure(ctx(), "pat", "", flag, choice, "decided", ""))
			want := map[string]flow.ItemStatus{flow.DeployChoiceRunAgain: flow.ItemDeploying, flow.DeployChoiceDeployDone: flow.ItemDone, flow.DeployChoiceDrop: flow.ItemDropped}[choice]
			if h.itemStatus("I1") != want || h.flagOpen(flag) {
				t.Fatal(h.item("I1"))
			}
		})
	}
	t.Run("the replayed log stays stable across a reload", func(t *testing.T) {
		h := load(t)
		before, _ := json.Marshal([]flow.Item{h.item("I1")})
		h.eng = h.reload()
		after, _ := json.Marshal([]flow.Item{h.item("I1")})
		if !reflect.DeepEqual(before, after) {
			t.Fatal(string(before), string(after))
		}
	})
	t.Run("a choice adds no new event type", func(t *testing.T) {
		h := load(t)
		before := h.eng.LastSeq()
		h.ok(h.eng.ResolveDeployFailure(ctx(), "pat", "", flag, flow.DeployChoiceDeployDone, "decided", ""))
		for _, event := range h.eng.EventsAfter(before, 0) {
			if !slices.Contains([]string{flow.EvFlagResolved, flow.EvDeployRecorded, flow.EvItemDone}, event.Type) {
				t.Fatalf("unexpected event %s", event.Type)
			}
		}
	})
}

func TestDeployFailureChoiceStaleOwnerPin(t *testing.T) {
	reassigned := func(t *testing.T) (*harness, string) {
		t.Helper()
		h := newHarness(t, nil)
		flag := h.failedDeploy()
		h.ok(h.eng.SetOwner(ctx(), "pat", "", "I1", "grace"))
		h.eng.View(func(s *flow.State) {
			if owner := s.Flags[flag].Owner; owner != "grace" {
				t.Fatalf("the failed-deploy ask did not move with the item: owner %q", owner)
			}
		})
		return h, flag
	}
	want := map[string]flow.ItemStatus{flow.DeployChoiceRunAgain: flow.ItemDeploying, flow.DeployChoiceDeployDone: flow.ItemDone, flow.DeployChoiceDrop: flow.ItemDropped}
	for _, choice := range []string{flow.DeployChoiceRunAgain, flow.DeployChoiceDeployDone, flow.DeployChoiceDrop} {
		t.Run("a stale owner pin is refused for "+choice, func(t *testing.T) {
			h, flag := reassigned(t)
			before := h.eng.LastSeq()
			_, err := h.eng.ResolveDeployFailure(ctx(), "operator", "stale", flag, choice, "decided", "pat")
			wantCode(t, err, flow.CodeConflict)
			if h.eng.LastSeq() != before || !h.flagOpen(flag) || h.itemStatus("I1") != flow.ItemDeploying {
				t.Fatal("a stale confirmation changed state", h.item("I1"))
			}
			if h.eng.Seen("stale") {
				t.Fatal("a refused confirmation consumed its request ID")
			}
		})
		t.Run("the current owner pin still resolves "+choice, func(t *testing.T) {
			h, flag := reassigned(t)
			h.ok(h.eng.ResolveDeployFailure(ctx(), "operator", "", flag, choice, "decided", "grace"))
			if h.itemStatus("I1") != want[choice] || h.flagOpen(flag) {
				t.Fatal(h.item("I1"))
			}
		})
		t.Run("no owner pin resolves as before "+choice, func(t *testing.T) {
			h, flag := reassigned(t)
			h.ok(h.eng.ResolveDeployFailure(ctx(), "operator", "", flag, choice, "decided", ""))
			if h.itemStatus("I1") != want[choice] || h.flagOpen(flag) {
				t.Fatal(h.item("I1"))
			}
		})
	}
	t.Run("a committed choice replays with the pin it was confirmed under", func(t *testing.T) {
		h, flag := reassigned(t)
		h.ok(h.eng.ResolveDeployFailure(ctx(), "operator", "dd", flag, flow.DeployChoiceDeployDone, "decided", "grace"))
		before := h.eng.LastSeq()
		if again := h.ok(h.eng.ResolveDeployFailure(ctx(), "operator", "dd", flag, flow.DeployChoiceDeployDone, "decided", "grace")); !again.Duplicate || h.eng.LastSeq() != before {
			t.Fatal("a retry with the same request ID appended", again)
		}
		_, err := h.eng.ResolveDeployFailure(ctx(), "operator", "dd", flag, flow.DeployChoiceDeployDone, "decided", "pat")
		wantCode(t, err, flow.CodeConflict)
	})
}
