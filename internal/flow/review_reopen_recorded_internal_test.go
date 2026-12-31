package flow

import (
	"encoding/json"
	"testing"
	"time"
)

func TestRecordedReviewSettingsWithoutReopenCapUseTheDefault(t *testing.T) {
	s := NewState()
	s.Items["I1"] = &Item{ID: "I1"}
	sl := &Slice{ID: "I1.1", ItemID: "I1", PR: &PR{Repo: "acme/app", Number: 7}, ReworkAt: time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)}
	sl.ReviewOverflowOmitted = 3
	sl.ReviewOverflowPR = &HistoryPR{Repo: "acme/app", Number: 7}
	s.Slices[sl.ID] = sl

	// A claim recorded before the setting existed carries no reopen_cap key.
	var claimed sliceClaimed
	if err := json.Unmarshal([]byte(`{"run_id":"R1","review_settings":{"changes_requested":true,"command":"/metronome fix"}}`), &claimed); err != nil {
		t.Fatal(err)
	}
	if claimed.ReviewSettings == nil || claimed.ReviewSettings.ReopenCap != 0 {
		t.Fatalf("decoded snapshot %+v", claimed.ReviewSettings)
	}
	for name, recorded := range map[string]*ReviewSettings{"pre-upgrade snapshot": claimed.ReviewSettings, "explicit cap": {ReopenCap: 5}} {
		want := DefaultReopenCap
		if recorded.ReopenCap != 0 {
			want = recorded.ReopenCap
		}
		scope, ok := s.sliceHistory(sl, recorded).ReviewScope()
		if !ok || !scope.Live {
			t.Fatalf("%s: no live review scope", name)
		}
		if scope.Settings.ReopenCap != want {
			t.Fatalf("%s: live scope reopen cap %d, want %d", name, scope.Settings.ReopenCap, want)
		}
	}
}
