package flow

import (
	"fmt"
	"reflect"
	"testing"
	"time"
)

type blockerState struct {
	*State
}

func newBlockerState() blockerState { return blockerState{NewState()} }

func (b blockerState) item(id, ref, owner string, status ItemStatus, after ...string) *Item {
	it := &Item{ID: id, Ref: ref, Title: "item " + id, Owner: owner, Status: status, Workstream: DefaultWorkstream, After: after}
	b.Items[id] = it
	b.byRef[ref] = id
	return it
}

func (b blockerState) slice(id, itemID string, status SliceStatus, after []string, afterItems ...string) *Slice {
	sl := &Slice{ID: id, ItemID: itemID, Title: "slice " + id, Status: status, Workstream: DefaultWorkstream, After: after, AfterItems: afterItems}
	b.Slices[id] = sl
	it := b.Items[itemID]
	it.Slices = append(it.Slices, id)
	return sl
}

func (b blockerState) blockers() map[string]SliceBlocker {
	out := map[string]SliceBlocker{}
	for _, blocker := range b.SliceBlockers(DefaultWorkstream) {
		out[blocker.SliceID] = blocker
	}
	return out
}

func TestSliceBlockerFollowsSliceChainsToTheFirstNodeNotWaiting(t *testing.T) {
	at := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	s := newBlockerState()
	s.item("I1", "acme/app#1", "pat", ItemExecuting)
	s.slice("I1.1", "I1", SliceRunning, nil)
	s.slice("I1.2", "I1", SliceQueued, []string{"I1.1"})
	s.slice("I1.3", "I1", SliceQueued, []string{"I1.2"})
	s.slice("I1.4", "I1", SliceQueued, nil)
	s.markStages(at)
	s.markMoves(at)
	s.markStages(at.Add(time.Hour))
	s.markMoves(at.Add(time.Hour))

	got := s.blockers()
	if len(got) != 2 {
		t.Fatalf("blockers = %+v, want one each for I1.2 and I1.3", got)
	}
	want := SliceBlocker{SliceID: "I1.3", Kind: BlockerSlice, ID: "I1.1", Ref: "acme/app#1", ItemID: "I1", Title: "slice I1.1",
		Status: "running", Owner: "pat", WaitingFor: "its run to finish", LastMoved: at, Behind: 2, Chain: []string{"I1.2", "I1.1"}, End: BlockerActionable}
	if !reflect.DeepEqual(got["I1.3"], want) {
		t.Fatalf("I1.3 blocker = %+v, want %+v", got["I1.3"], want)
	}
	if b := got["I1.2"]; b.ID != "I1.1" || b.Behind != 2 || !reflect.DeepEqual(b.Chain, []string{"I1.1"}) {
		t.Fatalf("I1.2 blocker = %+v", b)
	}
	if _, ok := s.SliceBlockerOf("I1.4"); ok {
		t.Fatal("a queued slice with no dependency has a blocker")
	}
	if _, ok := s.SliceBlockerOf("I1.1"); ok {
		t.Fatal("a running slice has a blocker")
	}
}

func TestSliceBlockerEndsAtReleasePendingDroppedAndUnclaimedSlices(t *testing.T) {
	at := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	s := newBlockerState()
	it := s.item("I1", "acme/app#1", "", ItemExecuting)
	it.Approver = "sam"
	merged := s.slice("I1.1", "I1", SliceMerged, nil)
	merged.ReleasePending = true
	s.slice("I1.2", "I1", SliceDropped, nil)
	s.slice("I1.3", "I1", SliceMerged, nil)
	s.slice("I1.4", "I1", SliceQueued, nil)
	s.slice("I1.5", "I1", SliceQueued, []string{"I1.3", "I1.1"})
	s.slice("I1.6", "I1", SliceQueued, []string{"I1.2"})
	s.slice("I1.7", "I1", SliceQueued, []string{"I1.3", "I1.4"})
	s.markStages(at)
	s.markMoves(at)

	got := s.blockers()
	if b := got["I1.5"]; b.ID != "I1.1" || b.WaitingFor != "release" || b.Owner != "sam" || b.Status != "merged" || !b.LastMoved.Equal(at) || b.End != BlockerActionable {
		t.Fatalf("release-pending blocker = %+v", b)
	}
	if b := got["I1.6"]; b.ID != "I1.2" || b.WaitingFor != "a person to decide; the prerequisite was dropped" || b.Status != "dropped" {
		t.Fatalf("dropped blocker = %+v", b)
	}
	if b := got["I1.7"]; b.ID != "I1.4" || b.WaitingFor != "a runner to claim it" || !b.LastMoved.Equal(at) || b.Behind != 1 {
		t.Fatalf("unclaimed blocker = %+v", b)
	}
}

func TestSliceBlockerFollowsItemAndMixedChains(t *testing.T) {
	at := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	s := newBlockerState()
	s.item("I4", "acme/app#4", "lee", ItemReady)
	s.markStages(at)
	s.markMoves(at)
	s.item("I3", "acme/app#3", "kim", ItemReady, "acme/app#4")
	s.item("I5", "acme/app#5", "pat", ItemExecuting)
	s.slice("I5.1", "I5", SliceQueued, nil, "acme/app#3")
	s.slice("I5.2", "I5", SliceQueued, []string{"I5.1"})
	s.item("I6", "acme/app#6", "pat", ItemExecuting, "acme/app#4")
	s.slice("I6.1", "I6", SliceQueued, nil)
	s.item("I7", "acme/app#7", "pat", ItemExecuting)
	s.slice("I7.1", "I7", SliceQueued, nil, "acme/app#8")
	s.markStages(at.Add(time.Hour))
	s.markMoves(at.Add(time.Hour))

	got := s.blockers()
	want := SliceBlocker{SliceID: "I5.2", Kind: BlockerItem, ID: "I4", Ref: "acme/app#4", ItemID: "I4", Title: "item I4", Status: "ready",
		Owner: "lee", WaitingFor: "someone to start it", LastMoved: at, Behind: 3, Chain: []string{"I5.1", "I3", "I4"}, End: BlockerActionable}
	if !reflect.DeepEqual(got["I5.2"], want) {
		t.Fatalf("mixed blocker = %+v, want %+v", got["I5.2"], want)
	}
	if b := got["I5.1"]; b.ID != "I4" || !reflect.DeepEqual(b.Chain, []string{"I3", "I4"}) {
		t.Fatalf("item chain blocker = %+v", b)
	}
	if b := got["I6.1"]; b.ID != "I4" || b.Behind != 3 || !reflect.DeepEqual(b.Chain, []string{"I4"}) {
		t.Fatalf("parent item blocker = %+v", b)
	}
	if _, ok := got["I7.1"]; ok {
		t.Fatalf("a dependency Metronome does not hold is not waited on, so it is not a blocker: %+v", got["I7.1"])
	}
}

func TestSliceBlockerReportsItemClaimedInTheSource(t *testing.T) {
	s := newBlockerState()
	claimed := s.item("I2", "acme/app#2", "kim", ItemShelved)
	claimed.ClaimedBy = "other-instance"
	s.item("I1", "acme/app#1", "pat", ItemExecuting)
	s.slice("I1.1", "I1", SliceQueued, nil, "acme/app#2")
	b, ok := s.SliceBlockerOf("I1.1")
	if !ok || b.ID != "I2" || b.WaitingFor != "its claim by other-instance in the source to end" || b.Owner != "kim" {
		t.Fatalf("blocker = %+v, %v", b, ok)
	}
}

func TestSliceBlockerTerminatesOnCyclesAndMissingNodes(t *testing.T) {
	s := newBlockerState()
	s.item("I1", "acme/app#1", "pat", ItemExecuting)
	s.slice("I1.1", "I1", SliceQueued, []string{"I1.2"})
	s.slice("I1.2", "I1", SliceQueued, []string{"I1.1"})
	s.slice("I1.3", "I1", SliceQueued, []string{"I1.9"})
	s.item("I2", "acme/app#2", "pat", ItemReady, "acme/app#3")
	s.item("I3", "acme/app#3", "pat", ItemReady, "acme/app#2")
	s.item("I4", "acme/app#4", "pat", ItemExecuting)
	s.slice("I4.1", "I4", SliceQueued, nil, "acme/app#2")

	got := s.blockers()
	if b := got["I1.1"]; b.End != BlockerCycle || b.ID != "I1.1" || b.Kind != BlockerSlice || !reflect.DeepEqual(b.Chain, []string{"I1.2", "I1.1"}) || b.Owner != "" {
		t.Fatalf("slice cycle = %+v", b)
	}
	if b := got["I1.3"]; b.End != BlockerMissing || b.ID != "I1.9" || b.Kind != BlockerSlice || b.Behind != 1 {
		t.Fatalf("missing slice = %+v", b)
	}
	if b := got["I4.1"]; b.End != BlockerCycle || b.ID != "I2" || b.Kind != BlockerItem || !reflect.DeepEqual(b.Chain, []string{"I2", "I3", "I2"}) {
		t.Fatalf("item cycle = %+v", b)
	}
	delete(s.Items, "I3")
	if b, ok := s.SliceBlockerOf("I4.1"); !ok || b.ID != "I2" || b.End != BlockerActionable {
		t.Fatalf("a dependency on an item that left Metronome is not waited on: %+v", b)
	}
}

func TestSliceBlockerWordingAndOrder(t *testing.T) {
	s := newBlockerState()
	s.item("I2", "acme/app#2", "pat", ItemExecuting)
	s.item("I10", "acme/app#10", "pat", ItemExecuting)
	held := s.slice("I2.1", "I2", SliceQueued, nil)
	s.Flags["F4"] = &Flag{ID: "F4", Ask: AskAnswer, Owner: "kim", Subject: Subject{Kind: SubjectSlice, ID: "I2.1"}}
	amended := s.slice("I2.2", "I2", SliceQueued, nil)
	amended.AmendHold = true
	for i := 3; i <= 10; i++ {
		sl := s.slice(fmt.Sprintf("I2.%d", i), "I2", SliceQueued, []string{"I2.1"})
		sl.Seq = i
	}
	held.Seq = 1
	amended.Seq = 2
	s.slice("I10.1", "I10", SliceQueued, []string{"I2.2"}).Seq = 1
	got := s.SliceBlockers(DefaultWorkstream)
	var order []string
	for _, b := range got {
		order = append(order, b.SliceID)
	}
	if want := []string{"I2.3", "I2.4", "I2.5", "I2.6", "I2.7", "I2.8", "I2.9", "I2.10", "I10.1"}; !reflect.DeepEqual(order, want) {
		t.Fatalf("order = %v, want %v", order, want)
	}
	if got[0].WaitingFor != "its hold to clear (held: F4 waiting on kim)" || got[8].WaitingFor != "a plan amend" {
		t.Fatalf("wording = %q, %q", got[0].WaitingFor, got[8].WaitingFor)
	}
}
