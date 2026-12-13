package flow

import "testing"

func TestApplyWorkstreamStagesSetNormalisesRuleLabels(t *testing.T) {
	s := NewState()
	s.Workstreams["team"] = &Workstream{Name: "team"}
	stages := []string{"refine", "plan", "execute", "test", "review", "deploy", "release"}
	err := s.applyWorkstreamStagesSet(workstreamStages{Workstream: "team", Stages: stages, Skips: []StageSkipRule{{Stage: "test", Label: "  Docs   ONLY "}}})
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Workstreams["team"].StageSkips; len(got) != 1 || got[0].Label != "docs only" {
		t.Fatalf("replayed rules = %+v", got)
	}
	err = s.applyWorkstreamStagesSet(workstreamStages{Workstream: "team", Stages: stages, Skips: []StageSkipRule{{Stage: "test", Label: "bad\x07label"}}})
	if e, ok := err.(*Error); !ok || e.Code != CodeInvalid {
		t.Fatalf("err = %v", err)
	}
}
