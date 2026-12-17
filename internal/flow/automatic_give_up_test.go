package flow_test

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

func TestAutomaticGiveUpAlwaysProducesAnAcceptedReason(t *testing.T) {
	githubToken := "ghp_" + strings.Repeat("A", 36)
	runToken := flow.RunTokenPrefix + "R1_" + strings.Repeat("a", 43)
	long := strings.Repeat("é", flow.GiveUpReasonLimit)
	cases := map[string]struct {
		text, want string
		check      func(string) bool
	}{
		"plain":          {text: "exit status 3", want: "exit status 3"},
		"multi-line":     {text: "  remote task T1 failed:\n\tout of memory\r\n\a again done ", want: "remote task T1 failed: out of memory again done"},
		"invalid utf-8":  {text: "bad \xff byte", want: "bad byte"},
		"github token":   {text: "remote task T1 failed: push with " + githubToken + " refused", want: "remote task T1 failed: push with [redacted] refused"},
		"run token":      {text: "child printed " + runToken, want: "child printed [redacted]"},
		"empty":          {text: " \n ", want: flow.GiveUpReasonWithheld},
		"still unsafe":   {text: "remote task T1 failed: opaque-example leaked", want: flow.GiveUpReasonWithheld},
		"over-long":      {text: "remote task T1 failed: " + long, check: func(reason string) bool { return strings.HasPrefix(reason, "remote task T1 failed: éé") }},
		"long redaction": {text: strings.Repeat("x", flow.GiveUpReasonLimit-5) + " " + githubToken, check: func(reason string) bool { return !strings.Contains(reason, "ghp_") }},
	}
	safe := func(value string) bool { return !strings.Contains(value, "opaque-example") }
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			giveUp := flow.AutomaticGiveUp(tc.text, safe)
			if giveUp.ActNext != flow.ActNextRunner {
				t.Fatalf("act_next = %q, want runner", giveUp.ActNext)
			}
			if len(giveUp.Reason) > flow.GiveUpReasonLimit || !utf8.ValidString(giveUp.Reason) || strings.ContainsAny(giveUp.Reason, "\n\r\t") {
				t.Fatalf("reason is not one valid line within the limit: %d %q", len(giveUp.Reason), giveUp.Reason)
			}
			if tc.want != "" && giveUp.Reason != tc.want {
				t.Fatalf("reason = %q, want %q", giveUp.Reason, tc.want)
			}
			if tc.check != nil && !tc.check(giveUp.Reason) {
				t.Fatalf("reason = %q", giveUp.Reason)
			}
			h := newHarness(t, func(cfg *flow.Config) { cfg.SafeIdentity = safe })
			h.backlog(1)
			h.approvedItem("I1", 1)
			c := h.claim("laptop")
			h.ok(h.eng.ReleaseRunGivingUp(ctx(), "laptop", "", c.RunID, false, false, giveUp))
			if r := h.run(c.RunID); !r.Closed || r.GiveUpReason != giveUp.Reason || r.ActNext != flow.ActNextRunner {
				t.Fatalf("automatic reason did not close the run: %+v", r)
			}
		})
	}
}

func automaticGiveUpScenario(t *testing.T) (h *harness, drained, expired, remoteExpired string) {
	t.Helper()
	h = newHarness(t, func(cfg *flow.Config) { cfg.Loops = loopTestPolicy{} })
	h.ok(h.eng.SeedOwners(ctx(), "pat", map[string][]string{"default": {"pat"}}))
	h.backlog(1)
	h.approvedItem("I1", 3)
	spec := flow.DefaultDispatcherSpec()
	spec.Name, spec.Command, spec.Runner, spec.Remote = "build", "worker", "runner", true
	added := h.ok(h.eng.AddDispatcher(ctx(), "pat", "", "default", spec))
	ref := flow.DispatcherRef{Workstream: "default", Name: "build", Origin: "stored", Revision: added.Events[0].Seq}
	hosted := flow.WithDispatcher(ctx(), ref)
	drain, _ := flow.ClaimFrom(h.ok(h.eng.Claim(hosted, "runner", "", "runner", "default", "I1.1")))
	h.ok(h.eng.RecordRemoteTask(hosted, "runner", "", drain.RunID, "T1", []string{"status"}))
	h.ok(h.eng.SetDispatcher(ctx(), "pat", "", "default", "build", flow.DispatcherPatch{Runner: new("next")}))
	h.ok(h.eng.CompleteDispatcherCancel(ctx(), "default", "build", []flow.DispatcherCancelOutcome{{RunID: drain.RunID, Task: "T1"}}))
	quiet, _ := flow.ClaimFrom(h.ok(h.eng.Claim(ctx(), "laptop", "", "laptop", "default", "I1.2")))
	next := flow.DispatcherRef{Workstream: "default", Name: "build", Origin: "stored"}
	h.eng.View(func(s *flow.State) { next.Revision = s.Workstreams["default"].Dispatchers["build"].Revision })
	remote, _ := flow.ClaimFrom(h.ok(h.eng.Claim(flow.WithDispatcher(ctx(), next), "next", "", "next", "default", "I1.3")))
	h.ok(h.eng.RecordRemoteTask(flow.WithDispatcher(ctx(), next), "next", "", remote.RunID, "T3", []string{"status"}))
	h.clock.now = quiet.LeaseUntil.Add(time.Second)
	if remote.LeaseUntil.After(quiet.LeaseUntil) {
		h.clock.now = remote.LeaseUntil.Add(time.Second)
	}
	h.ok(h.eng.Tick(ctx()))
	return h, drain.RunID, quiet.RunID, remote.RunID
}

func TestAutomaticClosesRecordGiveUpReason(t *testing.T) {
	h, drained, expired, remoteExpired := automaticGiveUpScenario(t)
	want := map[string]struct{ closed, reason string }{
		drained:       {flow.CloseReleased, "dispatcher update pending; remote task T1 cancelled by the registered cancel command"},
		expired:       {flow.CloseLeaseExpired, "lease expired before the run reported"},
		remoteExpired: {flow.CloseLeaseExpired, "lease expired; remote task T3 may still be running on the platform"},
	}
	for range 2 {
		for id, w := range want {
			if r := h.run(id); !r.Closed || r.ClosedReason != w.closed || r.GiveUpReason != w.reason || r.ActNext != flow.ActNextRunner {
				t.Fatalf("run %s: closed %v %q, give-up %q act_next %q; want %s %q runner", id, r.Closed, r.ClosedReason, r.GiveUpReason, r.ActNext, w.closed, w.reason)
			}
		}
		h.eng = h.reload()
	}
}

func TestLeaseExpiryWithheldReasonStillCloses(t *testing.T) {
	h := newHarness(t, func(cfg *flow.Config) {
		cfg.SafeIdentity = func(value string) bool { return !strings.Contains(value, "lease") }
	})
	h.backlog(1)
	h.approvedItem("I1", 1)
	c := h.claim("laptop")
	h.clock.now = c.LeaseUntil.Add(time.Second)
	h.ok(h.eng.Tick(ctx()))
	if r := h.run(c.RunID); !r.Closed || r.ClosedReason != flow.CloseLeaseExpired || r.GiveUpReason != flow.GiveUpReasonWithheld || r.ActNext != flow.ActNextRunner {
		t.Fatalf("unsafe automatic reason must be withheld and the run still closed: %+v", r)
	}
}

func TestAutomaticGiveUpIsInformationOnlyAndOldLogsReplay(t *testing.T) {
	h, drained, expired, remoteExpired := automaticGiveUpScenario(t)
	events, err := h.store.Load(ctx())
	if err != nil {
		t.Fatal(err)
	}
	stripped := 0
	for index, event := range events {
		if event.Type != flow.EvRunClosed {
			continue
		}
		var payload map[string]json.RawMessage
		if err := json.Unmarshal(event.Data, &payload); err != nil {
			t.Fatal(err)
		}
		if _, ok := payload["give_up_reason"]; ok {
			stripped++
		}
		delete(payload, "give_up_reason")
		delete(payload, "act_next")
		if events[index].Data, err = json.Marshal(payload); err != nil {
			t.Fatal(err)
		}
	}
	if stripped != 3 {
		t.Fatalf("stripped %d automatic reasons, want 3", stripped)
	}
	old := &harness{t: t, clock: h.clock, store: store.NewMemory(), cfg: h.cfg}
	if _, err := old.store.Append(ctx(), events); err != nil {
		t.Fatal(err)
	}
	old.eng = old.reload()
	for _, id := range []string{drained, expired, remoteExpired} {
		if r := old.run(id); !r.Closed || r.GiveUpReason != "" || r.ActNext != "" {
			t.Fatalf("an old close of %s replayed with give-up fields: %+v", id, r)
		}
	}
	state := func(h *harness) string {
		var out []byte
		h.eng.View(func(s *flow.State) {
			for _, r := range s.Runs {
				r.GiveUpReason, r.ActNext = "", ""
			}
			out, _ = json.Marshal(s)
		})
		return string(out)
	}
	if a, b := state(old), state(h); a != b {
		t.Fatalf("an automatic reason changed state beyond the give-up fields:\n%s\n%s", a, b)
	}
	for _, id := range []string{"I1.1", "I1.2", "I1.3"} {
		if a, b := old.slice(id), h.slice(id); a.Resume != b.Resume || !a.StalledAt.Equal(b.StalledAt) || a.Status != b.Status {
			t.Fatalf("an automatic reason changed slice %s: %+v vs %+v", id, a, b)
		}
	}
	if !reflect.DeepEqual(old.usage(), h.usage()) || len(old.engFlags()) != len(h.engFlags()) {
		t.Fatalf("an automatic reason changed slots or holds")
	}
}
