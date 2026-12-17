package flow_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

var releaseWaiting = flow.ReleaseReport{Outcome: flow.ReleaseOutcomeWaiting, Summary: "Waiting at the production approval gate", Link: "https://example.com/pipelines/42/approvals", Wake: &flow.WakeCondition{After: "30m"}}
var releaseNeedsPerson = flow.ReleaseReport{Outcome: flow.ReleaseOutcomeNeedsPerson, Ask: "Approve the production gate", Link: "https://example.com/pipelines/42/approvals"}

func TestReleaseReportValidatesWaitingAndNeedsPerson(t *testing.T) {
	now := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	valid := map[string]flow.ReleaseReport{
		"waiting after":           releaseWaiting,
		"waiting at":              {Outcome: flow.ReleaseOutcomeWaiting, Wake: &flow.WakeCondition{At: now.Add(time.Hour)}},
		"waiting at the minimum":  {Outcome: flow.ReleaseOutcomeWaiting, Wake: &flow.WakeCondition{After: "1m"}},
		"waiting at the maximum":  {Outcome: flow.ReleaseOutcomeWaiting, Wake: &flow.WakeCondition{After: "720h"}},
		"needs person":            releaseNeedsPerson,
		"needs person, no link":   {Outcome: flow.ReleaseOutcomeNeedsPerson, Ask: "Approve the gate"},
		"released, unchanged":     released,
		"failed, unchanged":       releaseFailed,
		"waiting with a summary":  {Outcome: flow.ReleaseOutcomeWaiting, Summary: "Canary", Wake: &flow.WakeCondition{After: "2h"}},
		"needs person, a summary": {Outcome: flow.ReleaseOutcomeNeedsPerson, Summary: "Paused", Ask: "Approve"},
	}
	for name, report := range valid {
		if err := report.ValidateAt(now); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	invalid := map[string]flow.ReleaseReport{
		"waiting, no wake":             {Outcome: flow.ReleaseOutcomeWaiting},
		"waiting, both at and after":   {Outcome: flow.ReleaseOutcomeWaiting, Wake: &flow.WakeCondition{At: now.Add(time.Hour), After: "1h"}},
		"waiting, empty wake":          {Outcome: flow.ReleaseOutcomeWaiting, Wake: &flow.WakeCondition{}},
		"waiting, under a minute":      {Outcome: flow.ReleaseOutcomeWaiting, Wake: &flow.WakeCondition{After: "59s"}},
		"waiting, over 30 days":        {Outcome: flow.ReleaseOutcomeWaiting, Wake: &flow.WakeCondition{After: "721h"}},
		"waiting, bad duration":        {Outcome: flow.ReleaseOutcomeWaiting, Wake: &flow.WakeCondition{After: "soon"}},
		"waiting, at in the past":      {Outcome: flow.ReleaseOutcomeWaiting, Wake: &flow.WakeCondition{At: now.Add(-time.Hour)}},
		"waiting, at too far":          {Outcome: flow.ReleaseOutcomeWaiting, Wake: &flow.WakeCondition{At: now.Add(31 * 24 * time.Hour)}},
		"waiting, with an ask":         {Outcome: flow.ReleaseOutcomeWaiting, Ask: "Approve", Wake: &flow.WakeCondition{After: "1h"}},
		"needs person, no ask":         {Outcome: flow.ReleaseOutcomeNeedsPerson},
		"needs person, blank ask":      {Outcome: flow.ReleaseOutcomeNeedsPerson, Ask: "  "},
		"needs person, with a wake":    {Outcome: flow.ReleaseOutcomeNeedsPerson, Ask: "Approve", Wake: &flow.WakeCondition{After: "1h"}},
		"needs person, multiline ask":  {Outcome: flow.ReleaseOutcomeNeedsPerson, Ask: "Approve\nnow"},
		"needs person, long ask":       {Outcome: flow.ReleaseOutcomeNeedsPerson, Ask: strings.Repeat("a", 501)},
		"link, relative":               {Outcome: flow.ReleaseOutcomeNeedsPerson, Ask: "Approve", Link: "/pipelines/42"},
		"link, credentials":            {Outcome: flow.ReleaseOutcomeNeedsPerson, Ask: "Approve", Link: "https://user:secret@example.com/pipelines/42"},
		"link, not HTTP":               {Outcome: flow.ReleaseOutcomeWaiting, Link: "ftp://example.com/42", Wake: &flow.WakeCondition{After: "1h"}},
		"link, too long":               {Outcome: flow.ReleaseOutcomeWaiting, Link: "https://example.com/" + strings.Repeat("a", 500), Wake: &flow.WakeCondition{After: "1h"}},
		"released, with a wake":        {Outcome: "released", Summary: "ok", Evidence: "https://example.com/d/1", Wake: &flow.WakeCondition{After: "1h"}},
		"released, with an ask":        {Outcome: "released", Summary: "ok", Evidence: "https://example.com/d/1", Ask: "Approve"},
		"released, with a link":        {Outcome: "released", Summary: "ok", Evidence: "https://example.com/d/1", Link: "https://example.com/p/1"},
		"failed, with a link":          {Outcome: "failed", Reason: "broken", Link: "https://example.com/p/1"},
		"unknown outcome":              {Outcome: "paused"},
		"needs person, token in ask":   {Outcome: flow.ReleaseOutcomeNeedsPerson, Ask: "use " + flow.RunTokenPrefix + "R1_" + strings.Repeat("a", 43)},
		"waiting, token in link query": {Outcome: flow.ReleaseOutcomeWaiting, Link: "https://example.com/p?t=" + flow.RunTokenPrefix + "R1_" + strings.Repeat("a", 43), Wake: &flow.WakeCondition{After: "1h"}},
	}
	for name, report := range invalid {
		if err := report.ValidateAt(now); flow.CodeOf(err) != flow.CodeInvalid {
			t.Errorf("%s: got %v, want invalid", name, err)
		}
	}
	if err := (flow.ReleaseReport{Outcome: flow.ReleaseOutcomeWaiting, Wake: &flow.WakeCondition{At: now.Add(-time.Hour)}}).Validate(); err != nil {
		t.Fatalf("Validate without a clock checks only the shape: %v", err)
	}
}

func (h *harness) wantNotFailedOrSignedOff(id string) {
	h.t.Helper()
	it := h.item(id)
	if it.ReleaseFailure != "" || it.ReleaseSignoff != "" || it.ReleaseVerified || it.ReleaseStalls != 0 || it.Status != flow.ItemReleasing || it.Finish != nil {
		h.t.Fatalf("item %s looks failed, signed off or finished: %+v", id, it)
	}
	h.eng.View(func(s *flow.State) {
		for _, flag := range s.Flags {
			if flag.Subject.ID == id && (strings.Contains(flag.Question, "failed") || strings.Contains(flag.Question, strings.Join(flow.ReleaseChoices, ", ")) || flag.Ask == flow.AskVerify) {
				h.t.Fatalf("item %s got a failed-release or sign-off ask: %+v", id, flag)
			}
		}
	})
}

func TestReleaseWaitingFreesSlotAndWakes(t *testing.T) {
	h := newHarness(t, func(c *flow.Config) { c.Limits.Release = 1 })
	h.backlog(2)
	h.approvedItem("I1", 1)
	h.approvedItem("I2", 1)
	first, second := h.claimAndApprove(), h.claimAndApprove()
	h.ok(h.eng.PRMerged(ctx(), "github", "", first, ""))
	h.ok(h.eng.PRMerged(ctx(), "github", "", second, ""))
	if h.itemStatus("I2") != flow.ItemAwaitingRelease {
		t.Fatalf("I2 is %s, want awaiting release", h.itemStatus("I2"))
	}
	run := h.claimRelease("runner", "I1")
	reported := h.clock.Now()
	res := h.ok(h.eng.ReportRelease(ctx(), "runner", "", run.RunID, releaseWaiting))
	if releaseEventCount(res, flow.EvFlagRaised) != 0 || releaseEventCount(res, flow.EvReleaseDone) != 0 || releaseEventCount(res, flow.EvReleaseSlotFreed) != 1 {
		t.Fatalf("waiting report events: %+v", res.Events)
	}
	h.wantNotFailedOrSignedOff("I1")
	it := h.item("I1")
	wake := reported.Add(30 * time.Minute).UTC()
	if it.HoldsRelease || it.ReleaseRunID != "" || !it.ReleaseWake.Equal(wake) || it.LastRelease.Outcome != flow.ReleaseOutcomeWaiting {
		t.Fatalf("waiting item: %+v", it)
	}
	if h.itemStatus("I2") != flow.ItemReleasing || !h.item("I2").HoldsRelease {
		t.Fatal("the freed release slot did not go to the next waiting item")
	}
	var view flow.Item
	h.eng.View(func(s *flow.State) { view = s.ItemView("I1") })
	if w := view.ReleaseWait; w == nil || w.Kind != flow.ReleaseWaitWaiting || !w.WakeAt.Equal(wake) || w.Link != releaseWaiting.Link || !strings.Contains(w.Text, releaseWaiting.Summary) {
		t.Fatalf("release wait = %+v", view.ReleaseWait)
	}
	_, err := h.eng.ClaimRelease(ctx(), "runner", "", flow.ReleaseClaimRequest{Runner: "release-runner", Item: "I1"})
	wantCode(t, err, flow.CodeConflict)
	if !strings.Contains(err.Error(), "waits to release until") {
		t.Fatal(err)
	}
	h.clock.advance(29 * time.Minute)
	_, err = h.eng.ClaimRelease(ctx(), "runner", "", flow.ReleaseClaimRequest{Runner: "release-runner", Item: "I1"})
	wantCode(t, err, flow.CodeConflict)
	h.clock.advance(2 * time.Minute)
	_, err = h.eng.ClaimRelease(ctx(), "runner", "", flow.ReleaseClaimRequest{Runner: "release-runner", Item: "I1"})
	wantCode(t, err, flow.CodeConflict)
	if !strings.Contains(err.Error(), "waits for a free release slot") {
		t.Fatal(err)
	}
	h.eng.View(func(s *flow.State) { view = s.ItemView("I1") })
	if w := view.ReleaseWait; w == nil || w.Kind != flow.ReleaseWaitWaiting || !strings.Contains(w.Text, "waiting for a free Release slot") || !strings.Contains(w.Text, releaseWaiting.Summary) {
		t.Fatalf("woken release wait without a free slot = %+v", view.ReleaseWait)
	}
	h.ok(h.eng.ReleaseDone(ctx(), "pat", "", "I2"))
	h.eng = h.reload()
	if it := h.item("I1"); !it.HoldsRelease || it.Status != flow.ItemReleasing || it.SliceReleaseSlot || h.usage().Release != 1 {
		t.Fatalf("finishing I2 did not hand the freed slot to the woken I1: %+v, %+v", it, h.usage())
	}
	h.eng.View(func(s *flow.State) { view = s.ItemView("I1") })
	if w := view.ReleaseWait; w == nil || w.Kind != flow.ReleaseWaitWaiting || strings.Contains(w.Text, "free Release slot") {
		t.Fatalf("release wait of a woken release holding a slot = %+v", view.ReleaseWait)
	}
	claim := h.claimRelease("runner", "")
	if claim.ItemID != "I1" {
		t.Fatalf("claimed %s, want the woken I1", claim.ItemID)
	}
	it = h.item("I1")
	if !it.HoldsRelease || !it.ReleaseWake.IsZero() || it.ReleaseRunID != claim.RunID {
		t.Fatalf("woken claim: %+v", it)
	}
	h.ok(h.eng.ReportRelease(ctx(), "runner", "", claim.RunID, released))
	if h.item("I1").ReleaseSignoff == "" {
		t.Fatal("a released report after waiting did not raise the sign-off ask")
	}
}

func (h *harness) mergedReleases(n int) {
	h.t.Helper()
	h.backlog(n)
	for i := 1; i <= n; i++ {
		h.approvedItem(fmt.Sprintf("I%d", i), 1)
		h.ok(h.eng.PRMerged(ctx(), "github", "", h.claimAndApprove(), ""))
	}
}

func (h *harness) reportWaitingAt(itemID string, at time.Time) {
	h.t.Helper()
	run := h.claimRelease("runner", itemID)
	h.ok(h.eng.ReportRelease(ctx(), "runner", "", run.RunID, flow.ReleaseReport{Outcome: flow.ReleaseOutcomeWaiting, Wake: &flow.WakeCondition{At: at}}))
}

func (h *harness) wantReleaseHolders(limit int, holders ...string) {
	h.t.Helper()
	held := map[string]bool{}
	for _, id := range holders {
		held[id] = true
	}
	h.eng.View(func(s *flow.State) {
		for id, it := range s.Items {
			if it.HoldsRelease != held[id] {
				h.t.Fatalf("item %s holds a Release slot = %v, want holders %v", id, it.HoldsRelease, holders)
			}
		}
	})
	if u := h.usage().Release; u != len(holders) || u > limit {
		h.t.Fatalf("Release usage = %d, want %d within limit %d", u, len(holders), limit)
	}
}

func TestReleaseWokenReleasesTakeFreedSlotsInWakeOrderBeforeUnstartedItems(t *testing.T) {
	h := newHarness(t, func(c *flow.Config) { c.Limits.Release, c.Limits.PerApprover = 3, 10 })
	h.mergedReleases(7)
	h.wantReleaseHolders(3, "I1", "I2", "I3")
	base := h.clock.Now()
	h.reportWaitingAt("I1", base.Add(2*time.Hour))
	h.reportWaitingAt("I3", base.Add(time.Hour))
	h.reportWaitingAt("I2", base.Add(time.Hour))
	h.wantReleaseHolders(3, "I4", "I5", "I6")
	h.clock.advance(2*time.Hour + time.Second)
	h.ok(h.eng.Tick(ctx()))
	h.wantReleaseHolders(3, "I4", "I5", "I6")
	h.ok(h.eng.ReleaseDone(ctx(), "pat", "", "I4"))
	h.wantReleaseHolders(3, "I2", "I5", "I6")
	h.ok(h.eng.ReleaseDone(ctx(), "pat", "", "I5"))
	h.wantReleaseHolders(3, "I2", "I3", "I6")
	h.ok(h.eng.ReleaseDone(ctx(), "pat", "", "I6"))
	h.wantReleaseHolders(3, "I1", "I2", "I3")
	if h.itemStatus("I7") != flow.ItemAwaitingRelease {
		t.Fatalf("I7 is %s, want it still awaiting release behind the woken releases", h.itemStatus("I7"))
	}
	h.ok(h.eng.ReleaseDone(ctx(), "pat", "", "I1"))
	h.wantReleaseHolders(3, "I2", "I3", "I7")
	for _, id := range []string{"I2", "I3"} {
		if it := h.item(id); it.Status != flow.ItemReleasing || it.SliceReleaseSlot {
			t.Fatalf("woken %s took its slot as a slice-gate hold: %+v", id, it)
		}
	}
	claim := h.claimRelease("runner", "")
	if claim.ItemID != "I2" {
		t.Fatalf("claimed %s, want the woken I2", claim.ItemID)
	}
	h.wantReleaseHolders(3, "I2", "I3", "I7")
}

func TestReleaseWokenReleasesNeverExceedTheReleaseLimit(t *testing.T) {
	h := newHarness(t, func(c *flow.Config) { c.Limits.Release = 1 })
	h.mergedReleases(3)
	h.wantReleaseHolders(1, "I1")
	wake := h.clock.Now().Add(30 * time.Minute)
	h.reportWaitingAt("I1", wake)
	h.wantReleaseHolders(1, "I2")
	h.reportWaitingAt("I2", wake)
	h.wantReleaseHolders(1, "I3")
	h.clock.advance(10 * time.Minute)
	h.ok(h.eng.ReleaseDone(ctx(), "pat", "", "I3"))
	h.wantReleaseHolders(1)
	h.ok(h.eng.Tick(ctx()))
	h.wantReleaseHolders(1)
	h.clock.advance(20*time.Minute + time.Second)
	h.ok(h.eng.Tick(ctx()))
	h.wantReleaseHolders(1, "I1")
	h.ok(h.eng.Tick(ctx()))
	h.wantReleaseHolders(1, "I1")
	var view flow.Item
	h.eng.View(func(s *flow.State) { view = s.ItemView("I2") })
	if w := view.ReleaseWait; w == nil || w.Kind != flow.ReleaseWaitWaiting || !strings.Contains(w.Text, "waiting for a free Release slot") {
		t.Fatalf("release wait of a woken release with no free slot = %+v", view.ReleaseWait)
	}
	_, err := h.eng.ClaimRelease(ctx(), "runner", "", flow.ReleaseClaimRequest{Runner: "release-runner", Item: "I2"})
	wantCode(t, err, flow.CodeConflict)
	h.ok(h.eng.ReleaseDone(ctx(), "pat", "", "I1"))
	h.wantReleaseHolders(1, "I2")
}

func TestReleaseWaitingWithAbsoluteWakeAndReplay(t *testing.T) {
	h := newHarness(t, nil)
	h.readyRelease(2)
	run := h.claimRelease("runner", "I1")
	at := h.clock.Now().Add(3 * time.Hour).UTC()
	report := flow.ReleaseReport{Outcome: flow.ReleaseOutcomeWaiting, Wake: &flow.WakeCondition{At: at}}
	_, err := h.eng.ReportRelease(ctx(), "runner", "", run.RunID, flow.ReleaseReport{Outcome: flow.ReleaseOutcomeWaiting, Wake: &flow.WakeCondition{At: h.clock.Now().Add(-time.Minute)}})
	wantCode(t, err, flow.CodeInvalid)
	h.ok(h.eng.ReportRelease(ctx(), "runner", "", run.RunID, report))
	before := h.item("I1")
	h.eng = h.reload()
	after := h.item("I1")
	if !after.ReleaseWake.Equal(at) || after.HoldsRelease || after.ReleaseWake != before.ReleaseWake {
		t.Fatalf("waiting release did not replay: %+v", after)
	}
	_, err = h.eng.ClaimRelease(ctx(), "runner", "", flow.ReleaseClaimRequest{Runner: "release-runner"})
	wantCode(t, err, flow.CodeNoWork)
	h.clock.advance(3*time.Hour + time.Second)
	h.claimRelease("runner", "")
	history := h.releaseHistory()
	if len(history.Attempts) != 1 || history.Attempts[0].Outcome != flow.ReleaseOutcomeWaiting || history.Attempts[0].Wake == nil {
		t.Fatalf("history = %+v", history)
	}
}

func TestReleaseWaitingCanStillFinishByHand(t *testing.T) {
	h := newHarness(t, nil)
	h.readyRelease(2)
	run := h.claimRelease("runner", "I1")
	h.ok(h.eng.ReportRelease(ctx(), "runner", "", run.RunID, releaseWaiting))
	wait := h.releaseWaitRef()
	if wait.Kind != flow.ReleaseWaitWaiting {
		t.Fatal(wait)
	}
	h.ok(h.eng.ReleaseDoneIf(ctx(), "pat", "", "I1", &wait))
	h.wantDone("I1")
	if !h.item("I1").ReleaseWake.IsZero() {
		t.Fatal("a finished item kept its release wake")
	}
}

func TestReleaseNeedsPersonRaisesOneAskThatIsNotAFailure(t *testing.T) {
	h := newHarness(t, nil)
	h.readyRelease(2)
	run := h.claimRelease("runner", "I1")
	res := h.ok(h.eng.ReportRelease(ctx(), "runner", "", run.RunID, releaseNeedsPerson))
	if releaseEventCount(res, flow.EvFlagRaised) != 1 || releaseEventCount(res, flow.EvReleaseDone) != 0 || releaseEventCount(res, flow.EvReleaseSlotFreed) != 0 {
		t.Fatalf("needs_person events: %+v", res.Events)
	}
	h.wantNotFailedOrSignedOff("I1")
	it := h.item("I1")
	if !it.HoldsRelease || it.ReleaseRunID != "" || !it.ReleaseWake.IsZero() {
		t.Fatalf("needs_person item: %+v", it)
	}
	var ask *flow.Flag
	h.eng.View(func(s *flow.State) {
		for _, flag := range s.Flags {
			if !flag.Closed && flag.Subject.ID == "I1" {
				copy := *flag
				ask = &copy
			}
		}
	})
	if ask == nil || ask.Ask != flow.AskDecide || ask.Owner != "pat" || !strings.Contains(ask.Question, releaseNeedsPerson.Ask) || !strings.Contains(ask.Question, releaseNeedsPerson.Link) {
		t.Fatalf("needs_person ask = %+v", ask)
	}
	_, err := h.eng.ResolveReleaseFailure(ctx(), "pat", "", ask.ID, flow.ReleaseChoiceFixForward, "fix it")
	if err == nil {
		t.Fatal("a needs_person ask offered the failed-release choices")
	}
	_, err = h.eng.ClaimRelease(ctx(), "runner", "", flow.ReleaseClaimRequest{Runner: "release-runner", Item: "I1"})
	wantCode(t, err, flow.CodeConflict)

	events, err := h.store.Load(ctx())
	if err != nil {
		t.Fatal(err)
	}
	claimed := json.RawMessage(fmt.Sprintf(`{"workstream":"default","run_id":"R90","item_id":"I1","runner_id":"release-runner","lease_until":%q}`, h.clock.Now().Add(time.Hour).Format(time.RFC3339)))
	events = append(events, flow.Event{ID: "second-claim", Type: flow.EvReleaseClaimed, Actor: "runner", At: h.clock.Now(), Data: claimed})
	h.store = store.NewMemory()
	if _, err := h.store.Append(ctx(), events); err != nil {
		t.Fatal(err)
	}
	h.eng = h.reload()
	res = h.ok(h.eng.ReportRelease(ctx(), "runner", "", "R90", releaseNeedsPerson))
	if releaseEventCount(res, flow.EvFlagRaised) != 0 {
		t.Fatalf("a second needs_person report raised another ask: %+v", res.Events)
	}
	h.wantNotFailedOrSignedOff("I1")

	h.ok(h.eng.ResolveFlag(ctx(), "pat", "", ask.ID, "approved the gate"))
	run = h.claimRelease("runner", "")
	h.ok(h.eng.ReportRelease(ctx(), "runner", "", run.RunID, released))
	if h.item("I1").ReleaseSignoff == "" {
		t.Fatal("a released report after a person answered did not raise the sign-off ask")
	}
}

func TestReleaseNeedsPersonWaitsBehindAnOpenAsk(t *testing.T) {
	h := newHarness(t, nil)
	h.readyRelease(2)
	run := h.claimRelease("runner", "I1")
	h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskDecide, "Hold the release?", "pat"))
	res := h.ok(h.eng.ReportRelease(ctx(), "runner", "", run.RunID, releaseNeedsPerson))
	if releaseEventCount(res, flow.EvFlagRaised) != 0 {
		t.Fatalf("needs_person raised a second ask while one is open: %+v", res.Events)
	}
	h.wantNotFailedOrSignedOff("I1")
}

func TestSliceReleaseRefusesWaitingAndNeedsPerson(t *testing.T) {
	h := gatedHarness(t, 0, gateChain(true, false))
	h.approveNext("I1.1", 11)
	h.ok(h.eng.PRMerged(ctx(), "github", "", "I1.1", "pat"))
	run, scoped := h.claimSliceRelease("")
	if run.SliceID != "I1.1" {
		t.Fatal(run)
	}
	for _, report := range []flow.ReleaseReport{releaseWaiting, releaseNeedsPerson} {
		_, err := h.eng.ReportRelease(scoped, "pat", "", run.RunID, report)
		wantCode(t, err, flow.CodeInvalid)
	}
	h.ok(h.eng.ReportRelease(scoped, "pat", "", run.RunID, released))
}

func TestPreReleaseOutcomesLogReplaysUnchanged(t *testing.T) {
	raw, err := os.ReadFile("testdata/pre_release_outcomes.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	var events []flow.Event
	state := flow.NewState()
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	for scanner.Scan() {
		var event flow.Event
		if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
			t.Fatal(err)
		}
		if event.Type == flow.EvReleaseReported {
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(event.Data, &fields); err != nil {
				t.Fatal(err)
			}
			for _, key := range []string{"wake_at", "wake", "ask", "link"} {
				if _, ok := fields[key]; ok {
					t.Fatalf("fixture release_reported is not the old shape: %s", event.Data)
				}
			}
		}
		if err := state.Apply(event); err != nil {
			t.Fatal(err)
		}
		events = append(events, event)
	}
	got, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("testdata/pre_release_outcomes.golden.json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(append(got, '\n'), want) {
		t.Fatalf("old log replayed to a different state:\n%s", got)
	}
	h := newHarness(t, nil)
	h.store = store.NewMemory()
	if _, err := h.store.Append(ctx(), events); err != nil {
		t.Fatal(err)
	}
	h.eng = h.reload()
	it := h.item("I1")
	if it.Status != flow.ItemReleasing || !it.HoldsRelease || it.ReleaseSignoff == "" || !it.ReleaseWake.IsZero() || it.LastRelease.Outcome != "released" {
		t.Fatalf("replayed item: %+v", it)
	}
	history := h.releaseHistory()
	if len(history.Attempts) != 2 || history.Attempts[0].Outcome != "failed" || history.Attempts[1].Outcome != "released" {
		t.Fatalf("replayed history: %+v", history)
	}
	h.ok(h.eng.ResolveFlag(ctx(), "pat", "", it.ReleaseSignoff, flow.SignoffAnswer))
	h.wantDone("I1")
}
