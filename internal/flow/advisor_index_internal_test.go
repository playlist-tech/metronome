package flow

import (
	"encoding/json"
	"testing"
)

// A read or command reuses each workstream's advisor index, and an applied event drops it, so a read that follows a
// change builds it again from the changed state.
func TestAdvisorIndexIsReusedOnlyWhileHeld(t *testing.T) {
	cfg := DefaultConfig()
	eng, err := NewEngine(t.Context(), cfg, &holdTestStore{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	s := eng.state
	if s.sharedAdvisorIndex(DefaultWorkstream) == s.sharedAdvisorIndex(DefaultWorkstream) {
		t.Fatal("an index was reused outside a read or command")
	}
	var first, second *advisorIndex
	eng.View(func(s *State) {
		first, second = s.sharedAdvisorIndex(DefaultWorkstream), s.sharedAdvisorIndex(DefaultWorkstream)
	})
	if first == nil || first != second || s.sharedAdvisorIndex(DefaultWorkstream) == first {
		t.Fatalf("a read did not reuse its index or kept it afterwards: %p %p", first, second)
	}
	release := s.holdRead(s.lastEvent.At)
	defer release()
	held := s.sharedAdvisorIndex(DefaultWorkstream)
	data, _ := json.Marshal(skillFetchFailed{Pin: SkillPin{Digest: "sha256:example"}})
	if err := s.Apply(Event{ID: "e1", Type: EvSkillFetchFailed, Data: data}); err != nil {
		t.Fatal(err)
	}
	if s.sharedAdvisorIndex(DefaultWorkstream) == held {
		t.Fatal("an index survived an applied event")
	}
}
