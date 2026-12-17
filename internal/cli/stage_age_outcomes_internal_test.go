package cli

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/instance"
	"github.com/jystringfellow/metronome/internal/store"
	"github.com/jystringfellow/metronome/internal/supervise"
)

type stageAgeFixture struct {
	t      *testing.T
	a      *app
	deps   *flowHealthDeps
	mem    *store.Memory
	config flow.Config
	loop   supervise.Loop
	now    time.Time
}

// newStageAgeFixture builds a workstream with one Backlog card past its 4h stage-age threshold, notifying the named
// notifiers: chat always succeeds and broken always fails.
func newStageAgeFixture(t *testing.T, openItem bool, ready int, notifiers ...string) *stageAgeFixture {
	t.Helper()
	f := &stageAgeFixture{t: t, mem: store.NewMemory(), now: time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)}
	a, deps := flowHealthHarness(t, nil)
	f.a, f.deps = a, deps
	f.config = flow.DefaultConfig()
	f.config.Operators, f.config.Loops = []string{"operator"}, deps.registry
	a.now = func() time.Time { return f.now }
	eng, err := flow.NewEngine(t.Context(), f.config, f.mem, a.now)
	if err != nil {
		t.Fatal(err)
	}
	deps.eng = eng
	f.setTargets(notifiers...)
	ctx := t.Context()
	if _, err := eng.SetWorkstreamFlowHealth(ctx, "operator", "", "default", flow.PartialFlowHealth{StageAge: flow.PartialStageAgeCheck{
		PartialFlowHealthCheck: flow.PartialFlowHealthCheck{Enabled: new(true), OpenItem: new(openItem)}, Thresholds: flow.PartialStageAgeThresholds{Backlog: new("4h")},
	}}); err != nil {
		t.Fatal(err)
	}
	if ready > 0 {
		f.setReady(ready)
	}
	if _, err := eng.SyncBacklog(ctx, "test", "", "", []flow.BacklogItem{{Ref: "acme/app#7", Title: "Export", Owner: "pat"}}); err != nil {
		t.Fatal(err)
	}
	f.startLoop()
	f.now = f.now.Add(9 * time.Hour)
	return f
}

func (f *stageAgeFixture) startLoop() {
	f.a.flowHealth = f.deps
	loops := f.a.instanceLoops(instance.Config{Actor: "example", Workstreams: []instance.Workstream{{Name: "default"}}})
	f.deps.health.Unregister(loops[0].Name)
	f.deps.health.Register(loops)
	f.loop = loops[0]
}

func (f *stageAgeFixture) restart() {
	f.t.Helper()
	eng, err := flow.NewEngine(f.t.Context(), f.config, f.mem, f.a.now)
	if err != nil {
		f.t.Fatal(err)
	}
	f.deps.eng = eng
	f.startLoop()
}

func (f *stageAgeFixture) setTargets(notifiers ...string) {
	f.t.Helper()
	var targets []flow.NotifyTarget
	for _, notifier := range notifiers {
		targets = append(targets, flow.NotifyTarget{Notifier: notifier, Destination: "#" + notifier})
	}
	if _, err := f.deps.eng.SetWorkstreamNotify(f.t.Context(), "operator", "", "default", targets); err != nil {
		f.t.Fatal(err)
	}
}

func (f *stageAgeFixture) setReady(n int) {
	f.t.Helper()
	if _, err := f.deps.eng.SetWorkstreamLimits(f.t.Context(), "operator", "", "default", flow.PartialLimits{Ready: new(n)}); err != nil {
		f.t.Fatal(err)
	}
}

func (f *stageAgeFixture) mute() {
	f.t.Helper()
	var itemID, findingID string
	f.deps.eng.View(func(s *flow.State) {
		for id, it := range s.Items {
			if it.Source == flow.FlowHealthSource && it.Watch != nil && len(it.Watch.Findings) > 0 {
				itemID, findingID = id, it.Watch.Findings[0].ID
			}
		}
	})
	if itemID == "" {
		f.t.Fatal("no flow-health item to mute")
	}
	if _, err := f.deps.eng.ReactToFinding(f.t.Context(), "operator", "", itemID, findingID, flow.ReactionMute); err != nil {
		f.t.Fatal(err)
	}
}

func (f *stageAgeFixture) count(kind string) (n int) {
	for _, e := range f.deps.eng.EventsAfter(0, 100000) {
		if e.Type == kind {
			n++
		}
	}
	return n
}

func (f *stageAgeFixture) opened() (n int) {
	f.deps.eng.View(func(s *flow.State) {
		for _, it := range s.Items {
			if it.Source == flow.FlowHealthSource {
				n++
			}
		}
	})
	return n
}

// stageAgeStep runs one round after its action and the wait, then checks the round's outcome. Sent and failed count
// notifier attempts in that round alone.
type stageAgeStep struct {
	do                     func(*stageAgeFixture)
	after                  time.Duration
	sent, failed           int
	notices, opened, drops int
	outage, quiet          bool
}

type stageAgeOutcome struct {
	sent, failed, notices, opened, drops int
	outage, quiet                        bool
}

func (s stageAgeStep) outcome() stageAgeOutcome {
	return stageAgeOutcome{sent: s.sent, failed: s.failed, notices: s.notices, opened: s.opened, drops: s.drops, outage: s.outage, quiet: s.quiet}
}

func TestStageAgeEveryWayARoundCanEndForAFinding(t *testing.T) {
	setReadyRoom := func(f *stageAgeFixture) { f.setReady(5) }
	useChat := func(f *stageAgeFixture) { f.setTargets("chat") }
	for _, tc := range []struct {
		name     string
		openItem bool
		ready    int
		targets  []string
		steps    []stageAgeStep
	}{
		{name: "delivered", targets: []string{"chat"}, steps: []stageAgeStep{
			{sent: 1, notices: 1},
			{after: time.Hour, notices: 1, quiet: true},
			{after: flow.DefaultWatchWindow, notices: 1, quiet: true},
		}},
		{name: "failed then delivered once a notifier works", targets: []string{"broken"}, steps: []stageAgeStep{
			{failed: 1, notices: 1, outage: true},
			{after: time.Minute, notices: 1, outage: true, quiet: true},
			{do: useChat, after: time.Minute, sent: 1, notices: 2},
			{after: time.Hour, notices: 2, quiet: true},
		}},
		{name: "no targets sends nothing, then notifies once targets exist", steps: []stageAgeStep{
			{quiet: true},
			{after: time.Minute, quiet: true},
			{do: useChat, after: time.Minute, sent: 1, notices: 1},
			{after: time.Minute, notices: 1, quiet: true},
		}},
		{name: "open item delivered", openItem: true, targets: []string{"chat"}, steps: []stageAgeStep{
			{sent: 1, notices: 1, opened: 1},
			{after: time.Hour, notices: 1, opened: 1, quiet: true},
		}},
		{name: "open item with a failing notifier keeps the item and retries only the notice", openItem: true, targets: []string{"broken"}, steps: []stageAgeStep{
			{failed: 1, notices: 1, opened: 1, outage: true},
			{do: useChat, after: 2 * time.Minute, sent: 1, notices: 2, opened: 1},
			{after: time.Hour, notices: 2, opened: 1, quiet: true},
		}},
		{name: "open item muted sends no notice and shows no outage", openItem: true, targets: []string{"broken"}, steps: []stageAgeStep{
			{failed: 1, notices: 1, opened: 1, outage: true},
			{do: (*stageAgeFixture).mute, after: 2 * time.Minute, notices: 1, opened: 1, quiet: true},
			{do: useChat, after: time.Minute, notices: 1, opened: 1, quiet: true},
		}},
		{name: "open item with no targets opens its item once", openItem: true, steps: []stageAgeStep{
			{opened: 1},
			{after: time.Minute, opened: 1, quiet: true},
		}},
		{name: "Ready full and every notifier failing: item opens once Ready has room, notice once a notifier works", openItem: true, ready: 1, targets: []string{"broken"}, steps: []stageAgeStep{
			{failed: 1, notices: 1, drops: 1, outage: true},
			{after: 2 * time.Minute, failed: 1, notices: 2, drops: 1, outage: true},
			{do: setReadyRoom, after: 4 * time.Minute, failed: 1, notices: 3, drops: 1, opened: 1, outage: true},
			{do: useChat, after: 8 * time.Minute, sent: 1, notices: 4, drops: 1, opened: 1},
			{after: time.Hour, notices: 4, drops: 1, opened: 1, quiet: true},
		}},
		{name: "Ready full and every notifier failing: item opens as soon as Ready has room, not when the notice retries", openItem: true, ready: 1, targets: []string{"broken"}, steps: []stageAgeStep{
			{failed: 1, notices: 1, drops: 1, outage: true},
			{do: setReadyRoom, after: time.Minute, notices: 1, drops: 1, opened: 1, outage: true},
			{after: time.Minute, failed: 1, notices: 2, drops: 1, opened: 1, outage: true},
			{do: useChat, after: 4 * time.Minute, sent: 1, notices: 3, drops: 1, opened: 1},
			{after: time.Hour, notices: 3, drops: 1, opened: 1, quiet: true},
		}},
		{name: "Ready full with a working notifier: notice once, item later without a second notice", openItem: true, ready: 1, targets: []string{"chat"}, steps: []stageAgeStep{
			{sent: 1, notices: 1, drops: 1},
			{after: time.Minute, notices: 1, drops: 1, quiet: true},
			{do: setReadyRoom, after: time.Minute, notices: 1, drops: 1, opened: 1},
			{after: time.Hour, notices: 1, drops: 1, opened: 1, quiet: true},
		}},
		{name: "restart before delivery notifies again", targets: []string{"broken"}, steps: []stageAgeStep{
			{failed: 1, notices: 1, outage: true},
			{do: func(f *stageAgeFixture) { f.setTargets("chat"); f.restart() }, after: time.Minute, sent: 1, notices: 2},
			{after: time.Hour, notices: 2, quiet: true},
		}},
		{name: "restart with the item opened and the notice undelivered sends only the notice", openItem: true, targets: []string{"broken"}, steps: []stageAgeStep{
			{failed: 1, notices: 1, opened: 1, outage: true},
			{do: func(f *stageAgeFixture) { f.setTargets("chat"); f.restart() }, after: time.Minute, sent: 1, notices: 2, opened: 1},
			{do: (*stageAgeFixture).restart, after: time.Hour, notices: 2, opened: 1, quiet: true},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newStageAgeFixture(t, tc.openItem, tc.ready, tc.targets...)
			for i, step := range tc.steps {
				if step.do != nil {
					step.do(f)
				}
				f.now = f.now.Add(step.after)
				seq := f.deps.eng.LastSeq()
				sentBefore, failedBefore := f.notified()
				status := runFlowHealthLoop(t, f.a, f.deps, f.loop)
				sent, failed := f.notified()
				sent, failed = sent-sentBefore, failed-failedBefore
				outage := len(status.Gaps) == 1 && status.Gaps[0].Kind == flowHealthRetryGap && status.Gaps[0].Target == "stage_age.I1"
				waiting := strings.HasSuffix(status.Summary, ", 1 undelivered notices waiting to retry")
				got := stageAgeOutcome{
					sent: sent, failed: failed, notices: f.count(flow.EvWatchNotified), drops: f.count(flow.EvFindingsDropped), opened: f.opened(),
					outage: outage && waiting, quiet: f.deps.eng.LastSeq() == seq,
				}
				want := step.outcome()
				if got != want || (!outage && (len(status.Gaps) != 0 || waiting)) || status.State != "healthy" {
					t.Fatalf("step %d: got %+v, want %+v; status %+v", i+1, got, want, status)
				}
				if outage {
					_, at, _ := strings.Cut(status.Gaps[0].Reason, "next try at ")
					if next, err := time.Parse(time.RFC3339, at); err != nil || !next.After(f.now) {
						t.Fatalf("step %d: gap %q does not name a future try", i+1, status.Gaps[0].Reason)
					}
				}
			}
		})
	}
}

func (f *stageAgeFixture) notified() (sent, failed int) {
	for _, status := range f.deps.health.Snapshot().Loops {
		if status.Name == f.loop.Name && status.Notices != nil {
			return status.Notices.Sent, status.Notices.Failed
		}
	}
	return 0, 0
}

func TestFlowHealthDueRetryThatSendsNoNoticeLeavesNoStaleOutage(t *testing.T) {
	noOutage := func(t *testing.T, status supervise.LoopStatus) {
		t.Helper()
		if len(status.Gaps) != 0 || strings.Contains(status.Summary, "waiting to retry") {
			t.Fatalf("stale outage: gaps %+v summary %q", status.Gaps, status.Summary)
		}
	}
	for _, tc := range []struct {
		name     string
		openItem bool
		stop     func(*stageAgeFixture)
	}{
		{name: "targets removed", stop: func(f *stageAgeFixture) { f.setTargets() }},
		{name: "finding muted", openItem: true, stop: (*stageAgeFixture).mute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newStageAgeFixture(t, tc.openItem, 0, "broken")
			if status := runFlowHealthLoop(t, f.a, f.deps, f.loop); len(status.Gaps) != 1 {
				t.Fatalf("no outage after a failed notice: %+v", status)
			}
			tc.stop(f)
			f.now = f.now.Add(2 * time.Minute)
			seq := f.deps.eng.LastSeq()
			noOutage(t, runFlowHealthLoop(t, f.a, f.deps, f.loop))
			f.now = f.now.Add(time.Hour)
			noOutage(t, runFlowHealthLoop(t, f.a, f.deps, f.loop))
			if f.deps.eng.LastSeq() != seq {
				t.Fatalf("a round that sent nothing wrote events: %d -> %d", seq, f.deps.eng.LastSeq())
			}
		})
	}
	t.Run("rate limited", func(t *testing.T) {
		now := time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)
		finding := flow.FlowFinding{Check: flow.FlowCheckStageAge, Key: "I1", Since: now}
		retries := noticeRetries{}
		retries.failed(flow.FlowCheckStageAge, "stage_age.I1", now, "notifier broken", now)
		now = now.Add(flowHealthRetryFirst)
		due := retries.due(flow.FlowCheckStageAge, []flow.FlowFinding{finding}, now)
		if len(due) != 1 {
			t.Fatalf("due = %+v", due)
		}
		// A rate-limited notice reaches the loop as a round with no notice for the finding.
		if hold := retries.settle(flow.FlowCheckStageAge, map[string]flow.FlowFinding{"stage_age.I1": finding}, nil, nil, now); len(hold) != 0 || len(retries) != 0 || len(retries.gaps()) != 0 {
			t.Fatalf("hold %+v retries %+v", hold, retries)
		}
	})
}

func TestStageAgeRetriedNoticeNamesTheItemItIsAbout(t *testing.T) {
	for _, tc := range []struct {
		name  string
		ready int
	}{
		{name: "item opened with the first notice"},
		{name: "item opened while the notice was in back-off", ready: 1},
	} {
		t.Run(tc.name, func(t *testing.T) { retriedNoticeNamesItsItem(t, tc.ready) })
	}
}

func retriedNoticeNamesItsItem(t *testing.T, ready int) {
	f := newStageAgeFixture(t, true, ready, "broken")
	runFlowHealthLoop(t, f.a, f.deps, f.loop)
	if ready > 0 {
		f.setReady(5)
		f.now = f.now.Add(time.Minute)
		runFlowHealthLoop(t, f.a, f.deps, f.loop)
	}
	var itemID string
	f.deps.eng.View(func(s *flow.State) {
		for id, it := range s.Items {
			if it.Source == flow.FlowHealthSource {
				itemID = id
			}
		}
	})
	if itemID == "" {
		t.Fatal("no item opened")
	}
	// Past the clustering window, the item can no longer be found by its finding, only by its hold.
	f.setTargets("chat")
	f.now = f.now.Add(flow.DefaultWatchWindow + time.Hour)
	runFlowHealthLoop(t, f.a, f.deps, f.loop)
	var last flow.WatchNotice
	for _, e := range f.deps.eng.EventsAfter(0, 100000) {
		if e.Type == flow.EvWatchNotified {
			last = flow.WatchNotice{}
			if err := json.Unmarshal(e.Data, &last); err != nil {
				t.Fatal(err)
			}
		}
	}
	if sent, _ := f.notified(); sent != 1 || last.ItemID != itemID || last.Subject == "" {
		t.Fatalf("sent %d; retried notice %+v, want item_id %s and a subject item", sent, last, itemID)
	}
}

func TestFlowHealthFindingsTheCapHeldBackKeepTheirBackOff(t *testing.T) {
	f := newStageAgeFixture(t, false, 0, "broken")
	f.setReady(2 * flow.MaxFlowFindingsPerBatch)
	items := []flow.BacklogItem{{Ref: "acme/app#7", Title: "Export", Owner: "pat"}}
	for i := range flow.MaxFlowFindingsPerBatch {
		items = append(items, flow.BacklogItem{Ref: fmt.Sprintf("acme/app#%d", 100+i), Title: "Card", Owner: "pat"})
	}
	if _, err := f.deps.eng.SyncBacklog(t.Context(), "test", "", "", items); err != nil {
		t.Fatal(err)
	}
	f.now = f.now.Add(5 * time.Hour)
	all := len(items)
	round := func(gaps int) map[string]supervise.LoopGap {
		t.Helper()
		status := runFlowHealthLoop(t, f.a, f.deps, f.loop)
		byTarget := map[string]supervise.LoopGap{}
		for _, gap := range status.Gaps {
			if gap.Kind == flowHealthRetryGap {
				byTarget[gap.Target] = gap
			}
		}
		// Loop health lists at most 100 gaps; the summary counts every waiting notice.
		if len(byTarget) != min(gaps, 100) || !strings.Contains(status.Summary, fmt.Sprintf(", %d undelivered notices waiting to retry", gaps)) {
			t.Fatalf("want %d outage gaps waiting; got %d gaps, summary %q", gaps, len(byTarget), status.Summary)
		}
		return byTarget
	}
	failedIn := func(gaps int) int {
		t.Helper()
		_, before := f.notified()
		round(gaps)
		_, after := f.notified()
		return after - before
	}

	tried := round(all - 1)
	var newest string
	for _, finding := range stageAgeFindings(flowHealthInput{workstream: "default", eng: f.deps.eng, now: f.now}) {
		if key := flow.FlowCheckStageAge + "." + finding.Key; tried[key].Target == "" {
			newest = key
		}
	}
	if newest == "" {
		t.Fatal("no finding was held back by the cap")
	}
	f.now = f.now.Add(time.Minute)
	if n := failedIn(all); n != 1 {
		t.Fatalf("round retrying only %s failed %d notices", newest, n)
	}
	// Every finding is due again; the cap holds the newest back while its notice is still undelivered.
	f.now = f.now.Add(time.Hour)
	if n := failedIn(all); n != flow.MaxFlowFindingsPerBatch {
		t.Fatalf("round with every finding due failed %d notices", n)
	}
	f.now = f.now.Add(time.Minute)
	if n := failedIn(all); n != 1 {
		t.Fatalf("round retrying the held-back %s failed %d notices", newest, n)
	}
	// Its back-off doubled to 4m; a back-off restarted at 2m would make it due again now.
	f.now = f.now.Add(flowHealthRetryFirst)
	if n := failedIn(all); n != 0 {
		t.Fatalf("held-back finding's back-off restarted instead of doubling: %d notices failed", n)
	}
}

func TestFlowHealthFindingThatCannotBeRecordedKeepsItsBackOff(t *testing.T) {
	f := newStageAgeFixture(t, false, 0, "broken")
	firing := stageAgeFindings(flowHealthInput{workstream: "default", eng: f.deps.eng, now: f.now})
	if len(firing) != 1 {
		t.Fatalf("firing = %+v", firing)
	}
	for i := range firing {
		firing[i].Check = flow.FlowCheckStageAge
	}
	bad := flow.FlowFinding{Check: flow.FlowCheckStageAge, Key: " ", Summary: "bad", Tier: 1, Since: f.now.Add(-time.Hour)}
	retries := noticeRetries{}
	retries.failed(flow.FlowCheckStageAge, "stage_age.", bad.Since, "notifier broken", f.now.Add(-flowHealthRetryFirst))
	before := retries["stage_age."]
	findings := append([]flow.FlowFinding{bad}, firing...)
	if _, err := f.a.notifyHeldCheck(t.Context(), f.deps, "default", flow.FlowCheckStageAge, findings, findings, retries, f.now); err == nil {
		t.Fatal("recording a blank key did not fail")
	}
	if got, ok := retries["stage_age."]; !ok || got != before {
		t.Fatalf("skipped finding's back-off = %+v (kept %v), want %+v", got, ok, before)
	}
	if _, ok := retries["stage_age.I1"]; !ok {
		t.Fatalf("recorded finding's failed notice has no back-off: %+v", retries)
	}
}
