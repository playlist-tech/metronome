package flow_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

type notifyTestPolicy struct{ loopTestPolicy }

func (notifyTestPolicy) ValidateNotifier(command, _ string) error {
	if command != "chat" && command != "pager" {
		return errors.New("notifier " + command + " is not registered")
	}
	return nil
}

var (
	chatOnNew  = flow.NotifyTarget{Notifier: "chat", Destination: "#checkout", On: []flow.NotifyTrigger{flow.NotifyNewCluster}}
	chatOnBoth = flow.NotifyTarget{Notifier: "chat", Destination: "#checkout", On: []flow.NotifyTrigger{flow.NotifyNewCluster, flow.NotifyEscalation}}
)

func notifyHarness(t *testing.T, watch flow.WatchSpec) *harness {
	t.Helper()
	h := newHarness(t, func(cfg *flow.Config) { cfg.Loops = notifyTestPolicy{} })
	h.ok(h.eng.AddSource(ctx(), "operator", "", "default", flow.SourceSpec{Name: "checkout-watch", Command: "watch", Watch: &watch}))
	return h
}

func notices(t *testing.T, result flow.Result) []flow.WatchNotice {
	t.Helper()
	var out []flow.WatchNotice
	for _, ev := range result.Events {
		if ev.Type != flow.EvWatchNotified {
			continue
		}
		var n flow.WatchNotice
		if err := json.Unmarshal(ev.Data, &n); err != nil {
			t.Fatal(err)
		}
		out = append(out, n)
	}
	return out
}

func tiered(f flow.Finding, tier int) flow.Finding {
	f.Tier = &tier
	return f
}

func TestWatcherNotifiesOncePerClusterWithinTheWindow(t *testing.T) {
	h := notifyHarness(t, flow.WatchSpec{Component: "checkout", DedupeKey: "fingerprint", Window: "1h", Owner: "pat",
		Notify: []flow.NotifyTarget{{Notifier: "chat", Destination: "#checkout"}}})
	result := h.findings(tiered(finding("E1", "timeouts rose"), 2), finding("E1", "timeouts still high"), finding("E2", "error rate rose"))
	wantEventTypes(t, result, flow.EvItemAdded, flow.EvFindingRecorded, flow.EvWatchNotified, flow.EvFindingRecorded, flow.EvItemAdded, flow.EvFindingRecorded, flow.EvWatchNotified)
	got := notices(t, result)
	want := flow.WatchNotice{Workstream: "default", Source: "checkout-watch", Component: "checkout", Key: "E1", ItemID: "I1", Trigger: flow.NotifyNewCluster,
		Title: "timeouts rose", Tier: 2, Targets: []flow.NotifyTarget{chatOnNew}}
	if !reflect.DeepEqual(got[0], want) || got[1].ItemID != "I2" || got[1].Key != "E2" || got[1].Tier != 1 {
		t.Fatalf("notices = %+v", got)
	}

	h.clock.advance(50 * time.Minute)
	wantEventTypes(t, h.findings(finding("E1", "timeouts again")), flow.EvFindingRecorded)

	h.clock.advance(61 * time.Minute)
	result = h.findings(finding("E1", "timeouts after a quiet hour"))
	wantEventTypes(t, result, flow.EvItemAdded, flow.EvFindingRecorded, flow.EvWatchNotified)
	if n := notices(t, result); n[0].ItemID != "I3" {
		t.Fatalf("notice after the window = %+v", n)
	}
}

func TestWatcherNotifiesOnTierEscalationOnlyWhenATargetAsks(t *testing.T) {
	h := notifyHarness(t, flow.WatchSpec{Component: "checkout", DedupeKey: "fingerprint", Owner: "pat", Notify: []flow.NotifyTarget{
		{Notifier: "chat", Destination: "#checkout"},
		{Notifier: "pager", Destination: "team-oncall", On: []flow.NotifyTrigger{flow.NotifyEscalation}},
	}})
	opened := notices(t, h.findings(tiered(finding("E1", "timeouts rose"), 1)))
	if len(opened) != 1 || len(opened[0].Targets) != 1 || opened[0].Targets[0].Notifier != "chat" {
		t.Fatalf("new cluster notices = %+v", opened)
	}
	result := h.findings(tiered(finding("E1", "same tier"), 1), tiered(finding("E1", "checkout down"), 3), tiered(finding("E1", "partly recovered"), 2))
	wantEventTypes(t, result, flow.EvFindingRecorded, flow.EvFindingRecorded, flow.EvWatchNotified, flow.EvFindingRecorded)
	escalated := notices(t, result)
	if escalated[0].Trigger != flow.NotifyEscalation || escalated[0].Tier != 3 || escalated[0].ItemID != "I1" || escalated[0].Title != "checkout down" ||
		len(escalated[0].Targets) != 1 || escalated[0].Targets[0].Notifier != "pager" {
		t.Fatalf("escalation notice = %+v", escalated)
	}
}

func TestWatcherNotificationsFollowTheRateLimit(t *testing.T) {
	h := notifyHarness(t, flow.WatchSpec{Component: "checkout", DedupeKey: "fingerprint", Window: "1h", RateLimit: 2, Owner: "pat",
		Notify: []flow.NotifyTarget{{Notifier: "chat", Destination: "#checkout"}}})
	h.ok(h.eng.SetWorkstreamLimits(ctx(), "operator", "", "default", flow.PartialLimits{Ready: intp(0)}))
	result := h.findings(finding("E1", "one"), finding("E2", "two"), finding("E3", "three"), finding("E1", "one again"))
	wantEventTypes(t, result, flow.EvFindingsDropped, flow.EvWatchNotified, flow.EvFindingsDropped, flow.EvWatchNotified, flow.EvFindingsDropped, flow.EvFindingsDropped)
	wantNote(t, result, "1 notifications from watcher checkout-watch held back by its rate limit")

	h.eng = h.reload()
	wantEventTypes(t, h.findings(finding("E4", "four")), flow.EvFindingsDropped)
	h.clock.advance(61 * time.Minute)
	wantEventTypes(t, h.findings(finding("E4", "four after the window")), flow.EvFindingsDropped, flow.EvWatchNotified)
}

func TestWatcherFindingDroppedWhileBacklogIsFullStillNotifies(t *testing.T) {
	h := notifyHarness(t, flow.WatchSpec{Component: "checkout", DedupeKey: "fingerprint", Window: "1h", Owner: "pat",
		Notify: []flow.NotifyTarget{{Notifier: "chat", Destination: "#checkout"}}})
	h.ok(h.eng.SetWorkstreamLimits(ctx(), "operator", "", "default", flow.PartialLimits{Ready: intp(0)}))
	result := h.findings(tiered(finding("E1", "timeouts rose"), 2), finding("E1", "timeouts still high"))
	wantEventTypes(t, result, flow.EvFindingsDropped, flow.EvWatchNotified, flow.EvFindingsDropped)
	n := notices(t, result)
	if n[0].ItemID != "" || n[0].Component != "checkout" || n[0].Title != "timeouts rose" || n[0].Tier != 2 || n[0].Trigger != flow.NotifyNewCluster {
		t.Fatalf("Backlog-full notice = %+v", n[0])
	}
}

func TestMutingAFindingStopsItsClusterNotifications(t *testing.T) {
	h := notifyHarness(t, flow.WatchSpec{Component: "checkout", DedupeKey: "fingerprint", Owner: "pat", Notify: []flow.NotifyTarget{chatOnBoth}})
	h.findings(tiered(finding("E1", "timeouts rose"), 1))
	h.ok(h.eng.ReactToFinding(ctx(), "pat", "", "I1", "I1.F1", flow.ReactionMute))
	wantEventTypes(t, h.findings(tiered(finding("E1", "checkout down"), 3)), flow.EvFindingRecorded)
	wantEventTypes(t, h.findings(finding("E2", "another cluster")), flow.EvItemAdded, flow.EvFindingRecorded, flow.EvWatchNotified)

	h.ok(h.eng.ReactToFinding(ctx(), "pat", "", "I2", "I2.F1", flow.ReactionMute))
	h.ok(h.eng.ReactToFinding(ctx(), "pat", "", "I2", "I2.F1", flow.ReactionUseful))
	wantEventTypes(t, h.findings(tiered(finding("E2", "another cluster worse"), 2)), flow.EvFindingRecorded, flow.EvWatchNotified)
}

func TestNewWatchersCopyTheWorkstreamNotifiersUnlessTurnedOff(t *testing.T) {
	h := newHarness(t, func(cfg *flow.Config) { cfg.Loops = notifyTestPolicy{} })
	watch := flow.WatchSpec{Component: "checkout", DedupeKey: "fingerprint", Owner: "pat"}
	h.ok(h.eng.AddSource(ctx(), "operator", "", "default", flow.SourceSpec{Name: "early", Command: "watch", Watch: &watch}))
	wantEventTypes(t, h.ok(h.eng.SetWorkstreamNotify(ctx(), "operator", "", "default", []flow.NotifyTarget{{Notifier: "chat", Destination: "#checkout"}})), flow.EvWorkstreamNotifySet)
	wantEventTypes(t, h.ok(h.eng.SetWorkstreamNotify(ctx(), "operator", "", "default", []flow.NotifyTarget{chatOnNew})))
	h.ok(h.eng.AddSource(ctx(), "operator", "", "default", flow.SourceSpec{Name: "later", Command: "watch", Watch: &watch}))
	off := watch
	off.NotifyOff = true
	h.ok(h.eng.AddSource(ctx(), "operator", "", "default", flow.SourceSpec{Name: "quiet", Command: "watch", Watch: &off}))
	h.ok(h.eng.AddSource(ctx(), "operator", "", "default", flow.SourceSpec{Name: "tracker", Command: "backlog"}))
	h.ok(h.eng.SetSource(ctx(), "operator", "", "default", "tracker", flow.SourcePatch{Watch: &flow.WatchPatch{Component: watchStr("billing"), DedupeKey: watchStr("fingerprint"), Owner: watchStr("pat")}}))

	targets := func(name string) []flow.NotifyTarget {
		var out []flow.NotifyTarget
		h.eng.View(func(s *flow.State) { out = s.Workstreams["default"].Sources[name].Watch.Notify })
		return out
	}
	for name, want := range map[string][]flow.NotifyTarget{"early": nil, "later": {chatOnNew}, "quiet": nil, "tracker": {chatOnNew}} {
		if got := targets(name); !reflect.DeepEqual(got, want) {
			t.Errorf("%s targets = %+v, want %+v", name, got, want)
		}
	}
	record := func(source string) flow.Result {
		return h.ok(h.eng.RecordFindings(ctx(), "operator", "", "default", source, []flow.Finding{finding("E1", "timeouts rose")}))
	}
	wantEventTypes(t, record("early"), flow.EvItemAdded, flow.EvFindingRecorded)
	wantEventTypes(t, record("later"), flow.EvItemAdded, flow.EvFindingRecorded, flow.EvWatchNotified)
	wantEventTypes(t, record("quiet"), flow.EvItemAdded, flow.EvFindingRecorded)

	h.ok(h.eng.SetSource(ctx(), "operator", "", "default", "later", flow.SourcePatch{Watch: &flow.WatchPatch{NotifyOff: new(true)}}))
	if got := targets("later"); got != nil {
		t.Fatalf("targets after turning notifications off = %+v", got)
	}
	h.clock.advance(25 * time.Hour)
	wantEventTypes(t, record("later"), flow.EvItemAdded, flow.EvFindingRecorded)

	var views []flow.WorkstreamView
	h.reload().View(func(s *flow.State) { views = s.WorkstreamViews() })
	if len(views) == 0 || !reflect.DeepEqual(views[0].Notify, []flow.NotifyTarget{chatOnNew}) {
		t.Fatalf("replayed workstream notify = %+v", views)
	}
}

func TestNotificationTargetsAreValidated(t *testing.T) {
	h := newHarness(t, func(cfg *flow.Config) { cfg.Loops = notifyTestPolicy{} })
	for _, targets := range [][]flow.NotifyTarget{
		{{Notifier: "unknown", Destination: "#checkout"}},
		{{Notifier: "chat", Destination: ""}},
		{{Notifier: "chat", Destination: "two\nlines"}},
		{{Notifier: "chat", Destination: "#checkout", On: []flow.NotifyTrigger{"always"}}},
		{{Notifier: "chat", Destination: "#checkout"}, {Notifier: "chat", Destination: "#checkout", On: []flow.NotifyTrigger{flow.NotifyEscalation}}},
	} {
		_, err := h.eng.SetWorkstreamNotify(ctx(), "operator", "", "default", targets)
		wantCode(t, err, flow.CodeInvalid)
		watch := flow.WatchSpec{Component: "checkout", DedupeKey: "fingerprint", Owner: "pat", Notify: targets}
		_, err = h.eng.AddSource(ctx(), "operator", "", "default", flow.SourceSpec{Name: "bad", Command: "watch", Watch: &watch})
		wantCode(t, err, flow.CodeInvalid)
	}
	both := flow.WatchSpec{Component: "checkout", DedupeKey: "fingerprint", Owner: "pat", NotifyOff: true, Notify: []flow.NotifyTarget{chatOnNew}}
	_, err := h.eng.AddSource(ctx(), "operator", "", "default", flow.SourceSpec{Name: "bad", Command: "watch", Watch: &both})
	wantCode(t, err, flow.CodeInvalid)

	unregistered := newHarness(t, func(cfg *flow.Config) { cfg.Loops = loopTestPolicy{} })
	_, err = unregistered.eng.SetWorkstreamNotify(ctx(), "operator", "", "default", []flow.NotifyTarget{chatOnNew})
	wantCode(t, err, flow.CodeInvalid)
}

type staleNotifyPolicy struct {
	loopTestPolicy
	patterns map[string]string
}

func (p staleNotifyPolicy) ValidateNotifier(command, destination string) error {
	pattern, ok := p.patterns[command]
	if !ok {
		return errors.New("notifier " + command + " is not registered")
	}
	if pattern != "" && !regexp.MustCompile(`^(?:`+pattern+`)$`).MatchString(destination) {
		return errors.New("notifier " + command + " does not accept destination " + destination)
	}
	return nil
}

func TestStaleNotificationTargetsAreRevalidatedOnlyWhenChanged(t *testing.T) {
	chatOncall := flow.NotifyTarget{Notifier: "chat", Destination: "#checkout-oncall", On: []flow.NotifyTrigger{flow.NotifyNewCluster}}
	pagerOncall := flow.NotifyTarget{Notifier: "pager", Destination: "team-oncall", On: []flow.NotifyTrigger{flow.NotifyNewCluster}}
	for name, tc := range map[string]struct {
		stale   func(map[string]string)
		skipped flow.NotifyTarget
		kept    flow.NotifyTarget
	}{
		"tightened destination pattern": {stale: func(p map[string]string) { p["chat"] = "#checkout" }, skipped: chatOncall, kept: pagerOncall},
		"removed notifier":              {stale: func(p map[string]string) { delete(p, "pager") }, skipped: pagerOncall, kept: chatOncall},
	} {
		t.Run(name, func(t *testing.T) {
			policy := staleNotifyPolicy{patterns: map[string]string{"chat": "#checkout(-[a-z]+)?", "pager": ""}}
			h := newHarness(t, func(cfg *flow.Config) { cfg.Loops = policy })
			h.ok(h.eng.SetWorkstreamNotify(ctx(), "operator", "", "default", []flow.NotifyTarget{chatOncall, pagerOncall}))
			watch := flow.WatchSpec{Component: "checkout", DedupeKey: "fingerprint", Owner: "pat"}
			h.ok(h.eng.AddSource(ctx(), "operator", "", "default", flow.SourceSpec{Name: "checkout-watch", Command: "watch", Watch: &watch}))
			tc.stale(policy.patterns)

			source := func(name string) flow.StoredSource {
				var out flow.StoredSource
				h.eng.View(func(s *flow.State) { out = *s.Workstreams["default"].Sources[name] })
				return out
			}
			h.ok(h.eng.SetSource(ctx(), "operator", "", "default", "checkout-watch", flow.SourcePatch{Every: watchStr("10m")}))
			rate := 3
			h.ok(h.eng.SetSource(ctx(), "operator", "", "default", "checkout-watch", flow.SourcePatch{Watch: &flow.WatchPatch{RateLimit: &rate}}))
			edited := source("checkout-watch")
			if edited.Every != "10m" || edited.Watch.RateLimit != 3 || !reflect.DeepEqual(edited.Watch.Notify, []flow.NotifyTarget{chatOncall, pagerOncall}) {
				t.Fatalf("edited watcher = every %s, watch %+v", edited.Every, edited.Watch)
			}

			_, err := h.eng.SetSource(ctx(), "operator", "", "default", "checkout-watch", flow.SourcePatch{Watch: &flow.WatchPatch{Notify: &[]flow.NotifyTarget{tc.skipped}}})
			wantCode(t, err, flow.CodeInvalid)

			added := h.ok(h.eng.AddSource(ctx(), "operator", "", "default", flow.SourceSpec{Name: "billing-watch", Command: "watch", Watch: &watch}))
			if got := source("billing-watch").Watch.Notify; !reflect.DeepEqual(got, []flow.NotifyTarget{tc.kept}) {
				t.Fatalf("new watcher targets = %+v, want only %+v", got, tc.kept)
			}
			named := tc.skipped.Notifier + "=" + tc.skipped.Destination
			if len(added.Notes) != 1 || !strings.Contains(added.Notes[0], "billing-watch") || !strings.Contains(added.Notes[0], named) {
				t.Fatalf("add notes = %q, want one naming %s", added.Notes, named)
			}
			if strings.Contains(added.Notes[0], tc.kept.Notifier+"="+tc.kept.Destination) {
				t.Fatalf("add notes named a still-valid default: %q", added.Notes)
			}
		})
	}
}
