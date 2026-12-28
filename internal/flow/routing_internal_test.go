package flow

import (
	"fmt"
	"slices"
	"testing"
)

// blockedChainState is a workstream with the chain C1 <- C2 <- C3 and unrelated items, half of which wait on each
// other.
func blockedChainState(unrelated int) (*State, *Item) {
	b := newBlockerState()
	subject := b.item("C1", "CHAIN-1", "pat", ItemReady)
	b.item("C2", "CHAIN-2", "pat", ItemReady, "CHAIN-1")
	b.item("C3", "CHAIN-3", "pat", ItemReady, "CHAIN-2")
	for i := range unrelated {
		var after []string
		if i%2 == 1 {
			after = []string{fmt.Sprintf("OTHER-%d", i-1)}
		}
		b.item(fmt.Sprintf("U%d", i), fmt.Sprintf("OTHER-%d", i), "pat", ItemReady, after...)
	}
	return b.State, subject
}

func TestBlockedByCostDoesNotGrowWithUnrelatedItems(t *testing.T) {
	var allocs []float64
	for _, unrelated := range []int{10, 2000} {
		s, subject := blockedChainState(unrelated)
		if got := s.blockedBy(subject); !slices.Equal(got, []string{"C1", "C2", "C3"}) {
			t.Fatalf("blocked = %v, want the chain only", got)
		}
		allocs = append(allocs, testing.AllocsPerRun(50, func() { s.blockedBy(subject) }))
	}
	if allocs[0] != allocs[1] {
		t.Fatalf("allocations per closure = %v with 10 and 2000 unrelated items, want the same", allocs)
	}
}

func TestBlockedByFollowsADependentAddedAfterTheIndexWasBuilt(t *testing.T) {
	s, subject := blockedChainState(4)
	s.blockedBy(subject)
	s.Items["C4"] = &Item{ID: "C4", Ref: "CHAIN-4", Status: ItemReady, Workstream: DefaultWorkstream}
	s.byRef["CHAIN-4"] = "C4"
	s.indexAfter("C4", nil, []string{"CHAIN-3"})
	s.Items["C4"].After = []string{"CHAIN-3"}
	s.indexAfter("C2", s.Items["C2"].After, nil)
	s.Items["C2"].After = nil
	if got := s.blockedBy(subject); !slices.Equal(got, []string{"C1"}) {
		t.Fatalf("blocked = %v after C2 stopped waiting on C1", got)
	}
	s.indexAfter("C2", nil, []string{"CHAIN-1"})
	s.Items["C2"].After = []string{"CHAIN-1"}
	if got := s.blockedBy(subject); !slices.Equal(got, []string{"C1", "C2", "C3", "C4"}) {
		t.Fatalf("blocked = %v, want the chain with the new dependent", got)
	}
}

func BenchmarkBlockedBy(b *testing.B) {
	for _, unrelated := range []int{10, 10000} {
		s, subject := blockedChainState(unrelated)
		s.blockedBy(subject)
		b.Run(fmt.Sprintf("unrelated=%d", unrelated), func(b *testing.B) {
			for b.Loop() {
				s.blockedBy(subject)
			}
		})
	}
}
