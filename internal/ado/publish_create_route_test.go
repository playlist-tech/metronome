package ado

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

func createConfigIssue(s publishState, key string) (mirrorIssue, bool) {
	if s.MetronomeHealth == nil {
		return mirrorIssue{}, false
	}
	index := slices.IndexFunc(s.MetronomeHealth.Issues, func(i mirrorIssue) bool { return i.Key == key && i.Code == "create_config" })
	if index < 0 {
		return mirrorIssue{}, false
	}
	return s.MetronomeHealth.Issues[index], true
}

// createHoldOptions gives the create-route 404 hold a floor longer than any
// test run, so a 404 holds the round instead of ending the hold at once.
func createHoldOptions(t *testing.T) PublishOptions {
	o := mirrorOptions(t)
	policy := *o.Retry
	policy.CreateMinAge = time.Hour
	o.Retry = &policy
	return o
}

func TestCreateConfigTerminalReportOverridesCreateHold(t *testing.T) {
	w := sliceWork{Ref: "AB#12", SliceID: "I3.1", Gen: 1}
	for _, order := range []string{"hold-then-terminal", "terminal-then-hold"} {
		t.Run(order, func(t *testing.T) {
			s := publishState{}
			if order == "hold-then-terminal" {
				s.createHoldIssue(w, "create_config", nil)
				s.issue(w, "create_config", nil)
			} else {
				s.issue(w, "create_config", nil)
				s.createHoldIssue(w, "create_config", nil)
			}
			issue, ok := createConfigIssue(s, w.key())
			if !ok || issue.CreateHold || len(s.MetronomeHealth.Issues) != 1 || !s.rejectedCreate(w) {
				t.Fatal(s.MetronomeHealth)
			}
			s.clearCreateHolds("create_config")
			if !s.rejectedCreate(w) {
				t.Fatal("create-hold clearing removed a terminal rejection", s.MetronomeHealth)
			}
			s.clearRejection(w.key(), "create_config")
			if _, ok := createConfigIssue(s, w.key()); ok || s.rejectedCreate(w) {
				t.Fatal(s.MetronomeHealth)
			}
		})
	}
}

func TestCreateConfigTerminalReportOverridesOmittedCreateHold(t *testing.T) {
	w := sliceWork{Ref: "AB#12", SliceID: "I3.1", Gen: 1}
	digest := issueDigest(w.key()) + "/create_config"
	s := publishState{MetronomeHealth: &mirrorHealth{IssuesOverflow: 1, Omitted: map[string]omittedIssue{digest: {CreateHold: true, Ref: w.Ref, Code: "create_config"}}}}
	s.issue(w, "create_config", nil)
	if s.MetronomeHealth.Omitted[digest].CreateHold || !s.rejectedCreate(w) {
		t.Fatal(s.MetronomeHealth)
	}
	s.clearCreateHolds("create_config")
	if _, ok := s.MetronomeHealth.Omitted[digest]; !ok || s.MetronomeHealth.IssuesOverflow != 1 {
		t.Fatal("create-hold clearing removed a terminal rejection", s.MetronomeHealth)
	}
	s.clearRejection(w.key(), "create_config")
	if _, ok := s.MetronomeHealth.Omitted[digest]; ok || s.MetronomeHealth.IssuesOverflow != 0 || s.rejectedCreate(w) {
		t.Fatal(s.MetronomeHealth)
	}
}

func TestCreateHoldMergeUnchangedForOtherCases(t *testing.T) {
	w := sliceWork{Ref: "AB#12", SliceID: "I3.1", Gen: 1}
	s := publishState{}
	s.createHoldIssue(w, "create_config", nil)
	s.createHoldIssue(w, "create_config", nil)
	if issue, _ := createConfigIssue(s, w.key()); !issue.CreateHold || s.rejectedCreate(w) {
		t.Fatal(s.MetronomeHealth)
	}
	s = publishState{}
	s.issue(w, "create_config", nil)
	s.issue(w, "create_config", nil)
	if issue, _ := createConfigIssue(s, w.key()); issue.CreateHold || !s.rejectedCreate(w) {
		t.Fatal(s.MetronomeHealth)
	}
	s = publishState{}
	s.createHoldIssue(w, "create_forbidden", nil)
	s.issue(w, "create_forbidden", nil)
	if len(s.MetronomeHealth.Issues) != 1 || !s.MetronomeHealth.Issues[0].CreateHold {
		t.Fatal(s.MetronomeHealth)
	}
}

func TestMirrorCreateRouteHoldThenPreflightRejectionIsTerminal(t *testing.T) {
	m := newMirrorServer(t)
	o := createHoldOptions(t)
	o.RoundID = "one"
	m.hold = 404
	a := mirrorRecord(1, 1, "slice_created")
	key := workFor(a).key()
	s := runMirror(t, m, o, a)
	if issue, ok := createConfigIssue(s, key); !ok || !issue.CreateHold {
		t.Fatal(s.MetronomeHealth)
	}
	m.hold = 0
	o.RoundID = "two"
	az := AZ{Run: func(ctx context.Context, args ...string) ([]byte, error) {
		if slices.Contains(args, "workitemtypes") {
			return nil, newAZExit(1, 404)
		}
		return m.run(ctx, args...)
	}}
	if _, notes, err := publishRound(t, az, o, ""); err != nil {
		t.Fatal(err, notes)
	}
	s = mirrorState(t, o)
	issue, ok := createConfigIssue(s, key)
	if !ok || issue.CreateHold || len(s.Pending) != 0 || !s.rejectedCreate(workFor(a)) {
		t.Fatal(s)
	}
	o.RoundID = "three"
	s = runMirror(t, m, o, mirrorRecord(2, 1, "dropped"))
	if hasMirrorIssue(s, key, "child_missing") || !s.rejectedCreate(workFor(a)) {
		t.Fatal("preflight rejection after a create hold produced child_missing", s.MetronomeHealth)
	}
}

func TestMirrorPersistentCreateNotFoundCannotWedgeRound(t *testing.T) {
	m := newMirrorServer(t)
	o := mirrorOptions(t)
	policy := *o.Retry
	policy.Create, policy.CreateMinAge = 10, time.Hour
	o.Retry = &policy
	now := time.Unix(1700000000, 0)
	o.Now = func() time.Time { return now }
	stuckPosts := 0
	az := AZ{Run: func(ctx context.Context, args ...string) ([]byte, error) {
		if index := slices.Index(args, "--in-file"); index >= 0 && slices.Contains(args, "POST") {
			data, err := os.ReadFile(args[index+1])
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(data), `"Slice 1"`) {
				stuckPosts++
				return nil, newAZExit(1, 404)
			}
		}
		return m.run(ctx, args...)
	}}
	round := func(id string, records string) publishState {
		t.Helper()
		o.RoundID = id
		if _, notes, err := publishRound(t, az, o, records); err != nil {
			t.Fatal(err, notes)
		}
		return mirrorState(t, o)
	}
	stuck, other := mirrorRecord(1, 1, "slice_created"), mirrorRecord(2, 2, "slice_created")
	other.Ref, other.ItemID = "AB#13", "I4"
	key := workFor(stuck).key()
	s := round("r0", mirrorInput(stuck, other))
	origin := now.Unix()
	for n := 1; n <= 4; n++ {
		if issue, ok := createConfigIssue(s, key); !ok || !issue.CreateHold || s.Pending[key].ID != 0 || !s.Round.Hold {
			t.Fatal(n, s)
		}
		// The bound belongs to the round hold: it is anchored where the hold began, not on the slice.
		if h := s.MetronomeHealth; h.CreateHoldSince != origin || h.CreateHoldFailures != n || s.Pending[key].Since != 0 || s.Pending[key].Failures != 0 {
			t.Fatal(n, h.CreateHoldSince, h.CreateHoldFailures, s.Pending[key])
		}
		now = now.Add(time.Minute)
		s = round(fmt.Sprint("r", n), "")
	}
	if stuckPosts != 5 {
		t.Fatal("held create was not replayed once per round", stuckPosts)
	}
	now = time.Unix(origin, 0).Add(time.Hour - time.Second)
	s = round("r4b", "")
	if issue, ok := createConfigIssue(s, key); !ok || !issue.CreateHold || stuckPosts != 6 || !s.Round.Hold {
		t.Fatal("hold ended before one floor from its start", stuckPosts, s)
	}
	// The floor alone does not end the hold: the per-round failure count must
	// also reach the retry limit (10), so rounds r5..r7 (counts 7..9) stay held.
	now = time.Unix(origin, 0).Add(time.Hour)
	for n := 5; n <= 7; n++ {
		s = round(fmt.Sprint("r", n), "")
		if issue, ok := createConfigIssue(s, key); !ok || !issue.CreateHold || s.rejectedCreate(workFor(stuck)) || !s.Round.Hold || s.MetronomeHealth.CreateHoldFailures != n+2 || stuckPosts != n+2 {
			t.Fatal("hold ended at the floor below the retry limit", n, stuckPosts, s.MetronomeHealth)
		}
		now = now.Add(time.Minute)
	}
	// Both bounds are reached in r8: the hold ends and the stuck slice goes terminal.
	s = round("r8", "")
	issue, ok := createConfigIssue(s, key)
	if stuckPosts != 10 || !ok || issue.CreateHold || !s.rejectedCreate(workFor(stuck)) || s.Round.Hold || s.Failure != "" {
		t.Fatal(stuckPosts, s)
	}
	if _, pending := s.Pending[key]; pending || len(s.Pending)+len(s.Ambiguous) != 0 || s.Slices[workFor(other).key()].ID == 0 {
		t.Fatal("stuck create still blocks other creates", s)
	}
	later := mirrorRecord(3, 3, "slice_created")
	later.Ref, later.ItemID = "AB#13", "I4"
	s = round("r9", mirrorInput(later))
	if stuckPosts != 10 || len(s.Pending) != 0 || s.Slices[workFor(later).key()].ID == 0 || !s.rejectedCreate(workFor(stuck)) {
		t.Fatal(stuckPosts, s)
	}
}

func TestCreateConfigTerminalOverridesScopeCreateHold(t *testing.T) {
	first, second := workFor(mirrorRecord(1, 1, "slice_created")), workFor(mirrorRecord(1, 2, "slice_created"))
	scope := "scope:" + issueDigest(first.Ref+"/0") + "/create_config"
	for _, order := range []string{"hold-then-terminal", "terminal-then-hold", "hold-then-hold"} {
		t.Run(order, func(t *testing.T) {
			o := mirrorOptions(t)
			s := mirrorState(t, o)
			s.initMirror(o)
			for i := 0; i < mirrorIssueCap+256; i++ {
				s.issue(workFor(mirrorRecord(1, i+10, "slice_created")), "create_failed", nil)
			}
			switch order {
			case "hold-then-terminal":
				s.createHoldIssue(first, "create_config", nil)
				s.issue(second, "create_config", nil)
			case "terminal-then-hold":
				s.issue(first, "create_config", nil)
				s.createHoldIssue(second, "create_config", nil)
			default:
				s.createHoldIssue(first, "create_config", nil)
				s.createHoldIssue(second, "create_config", nil)
			}
			entry, ok := s.MetronomeHealth.Omitted[scope]
			if !ok || entry.Count != 2 || entry.CreateHold != (order == "hold-then-hold") {
				t.Fatal(order, entry, ok)
			}
		})
	}
}

// stuckCreateServer answers 404 to every create POST whose body names one of the
// stuck slice titles and delegates the rest to the mirror server.
func stuckCreateServer(t *testing.T, m *mirrorServer, posts map[string]int, stuck ...string) AZ {
	t.Helper()
	return AZ{Run: func(ctx context.Context, args ...string) ([]byte, error) {
		if index := slices.Index(args, "--in-file"); index >= 0 && slices.Contains(args, "POST") {
			data, err := os.ReadFile(args[index+1])
			if err != nil {
				t.Fatal(err)
			}
			for _, title := range stuck {
				if strings.Contains(string(data), `"`+title+`"`) {
					posts[title]++
					return nil, newAZExit(1, 404)
				}
			}
		}
		return m.run(ctx, args...)
	}}
}

func TestMirrorCreateNotFoundBoundIsOneFloorForTheWholeRound(t *testing.T) {
	m := newMirrorServer(t)
	o := mirrorOptions(t)
	policy := *o.Retry
	// The retry limit is reached in r4, before the floor, so the hold must still
	// wait for the floor: it ends only once both bounds are reached in r5.
	policy.Create, policy.CreateMinAge = 5, time.Hour
	o.Retry = &policy
	now := time.Unix(1700000000, 0)
	o.Now = func() time.Time { return now }
	posts := map[string]int{}
	az := stuckCreateServer(t, m, posts, "Slice 1", "Slice 2", "Slice 3")
	round := func(id string, records ...flow.Transition) publishState {
		t.Helper()
		o.RoundID = id
		if _, notes, err := publishRound(t, az, o, mirrorInput(records...)); err != nil {
			t.Fatal(err, notes)
		}
		return mirrorState(t, o)
	}
	stuck := []flow.Transition{mirrorRecord(1, 1, "slice_created"), mirrorRecord(2, 2, "slice_created"), mirrorRecord(3, 3, "slice_created")}
	s := round("r0", stuck...)
	origin := now.Unix()
	// Each round the first stuck slice is tried and holds the rest, spaced so the
	// slices' own first failures would all fall at different times.
	for n := 1; n <= 3; n++ {
		now = now.Add(10 * time.Minute)
		s = round(fmt.Sprint("r", n))
	}
	if issue, ok := createConfigIssue(s, workFor(stuck[0]).key()); !ok || !issue.CreateHold || len(s.Pending) != 3 {
		t.Fatal("stuck slices not held before the floor", s)
	}
	if !s.Round.Hold || posts["Slice 1"] != 4 || posts["Slice 2"] != 0 || posts["Slice 3"] != 0 {
		t.Fatal("held round must only retry its first slice", posts, s.Round)
	}
	now = time.Unix(origin, 0).Add(time.Hour - time.Second)
	s = round("r4")
	if len(s.Pending) != 3 || !s.Round.Hold || s.MetronomeHealth.CreateHoldSince != origin || s.MetronomeHealth.CreateHoldFailures != 5 {
		t.Fatal("hold ended at the retry limit before one floor from its start", s.MetronomeHealth, s)
	}
	now = time.Unix(origin, 0).Add(time.Hour)
	s = round("r5")
	for _, r := range stuck {
		issue, ok := createConfigIssue(s, workFor(r).key())
		if !ok || issue.CreateHold || !s.rejectedCreate(workFor(r)) {
			t.Fatal("stuck slice did not go terminal with the others", workFor(r).key(), s)
		}
	}
	if len(s.Pending)+len(s.Ambiguous) != 0 || s.Round.Hold || s.Failure != "" || posts["Slice 1"] != 6 || posts["Slice 2"] != 1 || posts["Slice 3"] != 1 {
		t.Fatal("all stuck slices must end in the same round, once each", posts, s)
	}
	fourth := mirrorRecord(4, 4, "slice_created")
	s = round("r6", fourth)
	if s.Slices[workFor(fourth).key()].ID == 0 || len(s.Pending) != 0 || s.Round.Hold || posts["Slice 1"] != 6 || posts["Slice 2"] != 1 || posts["Slice 3"] != 1 {
		t.Fatal("a slice whose create route works was not created", posts, s)
	}
	if h := s.MetronomeHealth; h.CreateHoldSince != 0 || h.CreateHoldFailures != 0 {
		t.Fatal("successful create must clear the round hold origin", h)
	}
}

func TestMirrorCreateNotFoundAfterTerminalStartsFreshHold(t *testing.T) {
	m := newMirrorServer(t)
	o := mirrorOptions(t)
	policy := *o.Retry
	// A retry limit of two with rounds one floor apart makes each hold reach both
	// bounds in its second round.
	policy.Create, policy.CreateMinAge = 2, time.Hour
	o.Retry = &policy
	now := time.Unix(1700000000, 0)
	o.Now = func() time.Time { return now }
	posts := map[string]int{}
	az := stuckCreateServer(t, m, posts, "Slice 1", "Slice 2")
	round := func(id string, records ...flow.Transition) publishState {
		t.Helper()
		o.RoundID = id
		if _, notes, err := publishRound(t, az, o, mirrorInput(records...)); err != nil {
			t.Fatal(err, notes)
		}
		return mirrorState(t, o)
	}
	first, second := mirrorRecord(1, 1, "slice_created"), mirrorRecord(2, 2, "slice_created")
	round("r0", first)
	now = now.Add(time.Hour)
	s := round("r1")
	if issue, ok := createConfigIssue(s, workFor(first).key()); !ok || issue.CreateHold || s.Round.Hold {
		t.Fatal(s)
	}
	s = round("r2", second)
	issue, ok := createConfigIssue(s, workFor(second).key())
	if !ok || !issue.CreateHold || s.rejectedCreate(workFor(second)) || !s.Round.Hold || len(s.Pending) != 1 || posts["Slice 2"] != 1 {
		t.Fatal("a terminal create_config on another slice must not age a new slice's first 404", posts, s)
	}
	if h := s.MetronomeHealth; h.CreateHoldSince != now.Unix() || h.CreateHoldFailures != 1 {
		t.Fatal("a new create-route hold must start a fresh window", h)
	}
	now = now.Add(time.Hour)
	s = round("r3")
	if issue, ok := createConfigIssue(s, workFor(second).key()); !ok || issue.CreateHold || !s.rejectedCreate(workFor(second)) || s.Round.Hold || len(s.Pending) != 0 {
		t.Fatal("the fresh hold must end once its own floor passes and its own failure count reaches the limit", posts, s)
	}
}

func TestClearStaleCreateHoldIgnoresTerminalCreateConfig(t *testing.T) {
	held := func() *mirrorHealth {
		return &mirrorHealth{CreateHoldSince: 1700000000, CreateHoldFailures: 2, CreateHoldRound: "r1"}
	}
	other := sliceWork{Ref: "AB#7", SliceID: "I9.1", Gen: 1}
	digest := issueDigest(other.key()) + "/create_config"
	for _, tc := range []struct {
		name string
		h    *mirrorHealth
		keep bool
	}{
		{"terminal issue", &mirrorHealth{Issues: []mirrorIssue{{Key: other.key(), Code: "create_config", Ref: other.Ref}}}, false},
		{"terminal omitted", &mirrorHealth{Omitted: map[string]omittedIssue{digest: {Ref: other.Ref, Code: "create_config"}}}, false},
		{"held issue", &mirrorHealth{Issues: []mirrorIssue{{Key: other.key(), Code: "create_config", Ref: other.Ref, CreateHold: true}}}, true},
		{"held omitted", &mirrorHealth{Omitted: map[string]omittedIssue{digest: {Ref: other.Ref, Code: "create_config", CreateHold: true}}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := held()
			h.Issues, h.Omitted = tc.h.Issues, tc.h.Omitted
			s := publishState{MetronomeHealth: h}
			s.clearStaleCreateHold()
			if tc.keep {
				if h.CreateHoldSince != 1700000000 || h.CreateHoldFailures != 2 || h.CreateHoldRound != "r1" {
					t.Fatal("a held create_config issue must keep the hold window", h)
				}
				return
			}
			if h.CreateHoldSince != 0 || h.CreateHoldFailures != 0 || h.CreateHoldRound != "" {
				t.Fatal("a terminal create_config issue must not keep the hold window", h)
			}
		})
	}
}
