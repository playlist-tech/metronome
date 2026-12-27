package ado

import (
	"fmt"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

func TestMirrorCreateNotFoundHoldOutlivesFloorUntilRetryLimitWhenRoundsAreSparse(t *testing.T) {
	m := newMirrorServer(t)
	o := mirrorOptions(t)
	policy := DefaultRetryPolicy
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
	stuck := []flow.Transition{mirrorRecord(1, 1, "slice_created"), mirrorRecord(2, 2, "slice_created")}
	s := round("r0", stuck...)
	origin := now.Unix()
	// Rounds run every 8h, less often than floor/(limit-1) = 6h, so the floor
	// (24h) passes in r3 before the per-round failure count reaches the retry
	// limit (5). The hold ends only when both bounds are reached, so r1..r3
	// stay held, r3 included, and the slices go terminal in r4.
	for n := 1; n <= 3; n++ {
		now = now.Add(8 * time.Hour)
		s = round(fmt.Sprint("r", n))
		if len(s.Pending) != 2 || !s.Round.Hold || s.MetronomeHealth.CreateHoldSince != origin || s.MetronomeHealth.CreateHoldFailures != n+1 {
			t.Fatal("hold ended before both the floor and the retry limit were reached", n, s.MetronomeHealth, s)
		}
	}
	if now.Sub(time.Unix(origin, 0)) < policy.CreateMinAge {
		t.Fatal("r3 must run at or after one floor from the hold's start", now)
	}
	now = now.Add(8 * time.Hour)
	s = round("r4")
	for _, r := range stuck {
		issue, ok := createConfigIssue(s, workFor(r).key())
		if !ok || issue.CreateHold || !s.rejectedCreate(workFor(r)) {
			t.Fatal("hold outlived both the floor and the retry limit", workFor(r).key(), s.MetronomeHealth)
		}
	}
	if len(s.Pending)+len(s.Ambiguous) != 0 || s.Round.Hold || s.Failure != "" || posts["Slice 1"] != 5 || posts["Slice 2"] != 1 {
		t.Fatal("stuck slices must go terminal together at the first round that reaches both bounds", posts, s)
	}
}

func TestMirrorCreateNotFoundRetryLimitAloneDoesNotEndHoldBeforeFloor(t *testing.T) {
	m := newMirrorServer(t)
	o := mirrorOptions(t)
	policy := DefaultRetryPolicy
	policy.Create = 2
	o.Retry = &policy
	now := time.Unix(1700000000, 0)
	o.Now = func() time.Time { return now }
	posts := map[string]int{}
	az := stuckCreateServer(t, m, posts, "Slice 1")
	stuck := mirrorRecord(1, 1, "slice_created")
	o.RoundID = "r0"
	if _, notes, err := publishRound(t, az, o, mirrorInput(stuck)); err != nil {
		t.Fatal(err, notes)
	}
	origin := now
	if s := mirrorState(t, o); len(s.Pending) != 1 || !s.Round.Hold {
		t.Fatal("first 404 must hold the round", s)
	}
	now = now.Add(time.Minute)
	o.RoundID = "r1"
	if _, notes, err := publishRound(t, az, o, ""); err != nil {
		t.Fatal(err, notes)
	}
	s := mirrorState(t, o)
	if issue, ok := createConfigIssue(s, workFor(stuck).key()); !ok || !issue.CreateHold || s.rejectedCreate(workFor(stuck)) || len(s.Pending) != 1 || !s.Round.Hold || s.MetronomeHealth.CreateHoldFailures != 2 || posts["Slice 1"] != 2 {
		t.Fatal("reaching the retry limit alone must not end the hold before the floor", posts, s.MetronomeHealth, s)
	}
	now = origin.Add(policy.CreateMinAge)
	o.RoundID = "r2"
	if _, notes, err := publishRound(t, az, o, ""); err != nil {
		t.Fatal(err, notes)
	}
	s = mirrorState(t, o)
	if issue, ok := createConfigIssue(s, workFor(stuck).key()); !ok || issue.CreateHold || !s.rejectedCreate(workFor(stuck)) || len(s.Pending) != 0 || s.Round.Hold || posts["Slice 1"] != 3 {
		t.Fatal("the hold must end once the floor also passes", posts, s)
	}
}

func TestMirrorDroppedHeldSliceWithTerminalCreateConfigStartsFreshHold(t *testing.T) {
	m := newMirrorServer(t)
	o := createHoldOptions(t)
	now := time.Unix(1700000000, 0)
	o.Now = func() time.Time { return now }
	posts := map[string]int{}
	az := stuckCreateServer(t, m, posts, "Slice 1", "Slice 3")
	round := func(id string, records ...flow.Transition) publishState {
		t.Helper()
		o.RoundID = id
		if _, notes, err := publishRound(t, az, o, mirrorInput(records...)); err != nil {
			t.Fatal(err, notes)
		}
		return mirrorState(t, o)
	}
	held := mirrorRecord(1, 1, "slice_created")
	s := round("r0", held)
	if issue, ok := createConfigIssue(s, workFor(held).key()); !ok || !issue.CreateHold || s.MetronomeHealth.CreateHoldSince != now.Unix() {
		t.Fatal(s.MetronomeHealth)
	}
	rejected := mirrorRecord(9, 9, "slice_created")
	rejected.Ref, rejected.ItemID = "AB#13", "I4"
	s.issue(workFor(rejected), "create_config", nil)
	storeMirrorState(t, o, s)

	now = now.Add(10 * time.Minute)
	round("r1", mirrorRecord(2, 1, "dropped"))
	now = now.Add(10 * time.Minute)
	s = round("r2")
	if issue, ok := createConfigIssue(s, workFor(rejected).key()); !ok || issue.CreateHold {
		t.Fatal("terminal create_config on the unrelated slice must stay terminal", s.MetronomeHealth)
	}
	if _, ok := createConfigIssue(s, workFor(held).key()); ok || len(s.Pending) != 0 {
		t.Fatal("dropped held slice still held", s)
	}
	if h := s.MetronomeHealth; h.CreateHoldSince != 0 || h.CreateHoldFailures != 0 || h.CreateHoldRound != "" {
		t.Fatal("a terminal create_config must not keep the hold window", h)
	}

	now = now.Add(10 * time.Minute)
	fresh := mirrorRecord(3, 3, "slice_created")
	s = round("r3", fresh)
	if issue, ok := createConfigIssue(s, workFor(fresh).key()); !ok || !issue.CreateHold || s.rejectedCreate(workFor(fresh)) || !s.Round.Hold || len(s.Pending) != 1 {
		t.Fatal("a later 404 must hold the round", posts, s)
	}
	if h := s.MetronomeHealth; h.CreateHoldSince != now.Unix() || h.CreateHoldFailures != 1 {
		t.Fatal("a later 404 must start a fresh hold window", h)
	}
}
