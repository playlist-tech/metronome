package flow

import (
	"testing"
)

type answererFixture struct {
	eng *Engine
}

func newAnswererFixture(t *testing.T, signIn bool) answererFixture {
	t.Helper()
	cfg := DefaultConfig()
	cfg.SignIn = signIn
	cfg.Operators = []string{"op"}
	eng, err := NewEngine(t.Context(), cfg, &holdTestStore{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	eng.state.Workstreams[DefaultWorkstream] = &Workstream{Name: DefaultWorkstream, Owners: []string{"lead"}, Collaborators: []string{"pat", "rel", "sam"}}
	for _, id := range []string{"I1", "I2"} {
		eng.state.Items[id] = &Item{ID: id, Owner: "pat", Workstream: DefaultWorkstream, Status: ItemExecuting, PredictedTier: 2, ConfirmedTier: 2}
	}
	if eng.state.PlannedReleases == nil {
		eng.state.PlannedReleases = map[string]*PlannedRelease{}
	}
	if eng.state.FeatureFlagRuns == nil {
		eng.state.FeatureFlagRuns = map[string]*FeatureFlagRun{}
	}
	return answererFixture{eng: eng}
}

func (x answererFixture) ask(answerer Answerer, owner string) *Flag {
	f := &Flag{ID: "F1", Subject: Subject{Kind: SubjectItem, ID: "I1"}, Ask: AskDecide, Owner: owner, Answerer: answerer}
	x.eng.state.Flags[f.ID] = f
	return f
}

func (x answererFixture) exposureRelease(flagID string) {
	x.eng.state.PlannedReleases["REL1"] = &PlannedRelease{ID: "REL1", Workstream: DefaultWorkstream, Owner: "rel", Status: PlannedReleaseRolling, Phase: RolloutExposure, ExposureFlag: flagID}
}

func (x answererFixture) wantAnswerers(t *testing.T, f *Flag, admitted, refused []string) {
	t.Helper()
	for _, actor := range admitted {
		if err := x.eng.state.checkAnswerer(x.eng.cfg, f, actor); err != nil {
			t.Errorf("%s answering %s: %v, want admitted", actor, f.ID, err)
		}
	}
	for _, actor := range refused {
		if err := x.eng.state.checkAnswerer(x.eng.cfg, f, actor); CodeOf(err) != CodeForbidden {
			t.Errorf("%s answering %s: %v, want forbidden", actor, f.ID, err)
		}
		if len(x.eng.state.PlannedReleases) != 0 {
			continue
		}
		before := len(x.eng.events)
		_, err := x.eng.ResolveFlag(t.Context(), actor, "", f.ID, "go on")
		if CodeOf(err) != CodeForbidden {
			t.Errorf("%s answering %s on the answer route: %v, want forbidden", actor, f.ID, err)
		}
		if len(x.eng.events) != before || f.Closed {
			t.Errorf("%s's refused answer to %s recorded events", actor, f.ID)
		}
	}
}

func TestAskAnswererAdmitsOnlyTheRecordedAnswererAndOperators(t *testing.T) {
	for _, tc := range []struct {
		name              string
		answerer          Answerer
		owner             string
		admitted, refused []string
	}{
		{"any workstream role", AnswererWorkstreamRole, "pat", []string{"sam", "pat", "lead", "op"}, []string{"visitor"}},
		{"item owner", AnswererItemOwner, "pat", []string{"pat", "op"}, []string{"sam", "rel", "lead", "visitor"}},
		{"release owner", AnswererReleaseOwner, "rel", []string{"rel", "lead", "op"}, []string{"sam", "pat", "visitor"}},
		{"workstream owner", AnswererWorkstreamOwner, "pat", []string{"pat", "lead", "op"}, []string{"sam", "rel", "visitor"}},
		{"operator", AnswererOperator, "pat", []string{"op"}, []string{"pat", "sam", "lead"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := newAnswererFixture(t, true)
			f := x.ask(tc.answerer, tc.owner)
			if tc.answerer == AnswererReleaseOwner {
				x.exposureRelease(f.ID)
			}
			x.wantAnswerers(t, f, tc.admitted, tc.refused)
			if tc.answerer == AnswererReleaseOwner {
				return
			}
			for _, actor := range tc.admitted[:1] {
				if _, err := x.eng.ResolveFlag(t.Context(), actor, "", f.ID, "go on"); err != nil {
					t.Fatalf("%s answering on the answer route: %v", actor, err)
				}
				if !x.eng.state.Flags[f.ID].Closed || x.eng.state.Flags[f.ID].AnsweredBy != actor {
					t.Fatalf("flag after %s answered = %+v", actor, x.eng.state.Flags[f.ID])
				}
			}
		})
	}
}

func TestRecordedReleaseOwnerWithoutAWaitingReleaseIsAnsweredOnlyByAnOperator(t *testing.T) {
	x := newAnswererFixture(t, true)
	f := x.ask(AnswererReleaseOwner, "rel")
	x.wantAnswerers(t, f, []string{"op"}, []string{"rel", "pat", "sam"})
}

func TestOpenAskRaisedWithoutAnAnswererKeepsItsKindsAnswerer(t *testing.T) {
	for _, signIn := range []bool{true, false} {
		for _, tc := range []struct {
			name              string
			setup             func(x answererFixture) *Flag
			admitted, refused []string
		}{
			{"release sign-off", func(x answererFixture) *Flag {
				f := x.ask("", "pat")
				f.Ask = AskVerify
				x.eng.state.Items["I1"].ReleaseSignoff = f.ID
				return f
			}, []string{"pat", "op"}, []string{"sam", "lead"}},
			{"feature_flag confirmation", func(x answererFixture) *Flag {
				f := x.ask("", "pat")
				x.eng.state.FeatureFlagRuns["FF1"] = &FeatureFlagRun{ID: "FF1", Workstream: DefaultWorkstream, ItemID: "I1", ConfirmFlag: f.ID}
				return f
			}, []string{"pat", "op"}, []string{"sam", "lead"}},
			{"feature_flag cleanup ask", func(x answererFixture) *Flag {
				f := x.ask("", "pat")
				f.Subject.ID = "I2"
				x.eng.state.FeatureFlagRuns["FF1"] = &FeatureFlagRun{ID: "FF1", Workstream: DefaultWorkstream, ItemID: "I1", Cleanup: &FeatureFlagCleanup{ItemID: "I2", DroppedAsk: f.ID}}
				return f
			}, []string{"pat", "op"}, []string{"sam", "lead"}},
			{"rollout exposure deadline ask", func(x answererFixture) *Flag {
				f := x.ask("", "rel")
				x.exposureRelease(f.ID)
				return f
			}, []string{"rel", "lead", "op"}, []string{"sam", "pat"}},
		} {
			name := tc.name
			if !signIn {
				name += " without sign-in"
			}
			t.Run(name, func(t *testing.T) {
				x := newAnswererFixture(t, signIn)
				f := tc.setup(x)
				if f.Answerer != "" {
					t.Fatalf("fixture records answerer %q", f.Answerer)
				}
				x.wantAnswerers(t, f, tc.admitted, tc.refused)
			})
		}
	}
}

func TestOtherAskRaisedWithoutAnAnswererTakesAnyWorkstreamRole(t *testing.T) {
	x := newAnswererFixture(t, true)
	f := x.ask("", "pat")
	if got := x.eng.state.effectiveAnswerer(f); got != AnswererWorkstreamRole {
		t.Fatalf("effective answerer = %q", got)
	}
	x.wantAnswerers(t, f, []string{"sam", "lead", "pat", "op"}, []string{"visitor"})
}
