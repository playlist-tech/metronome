package flow

import (
	"strings"
	"testing"
)

func TestFlagViewCarriesTheEffectiveAnswerer(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(x answererFixture) *Flag
		want  Answerer
	}{
		{"recorded operator", func(x answererFixture) *Flag { return x.ask(AnswererOperator, "pat") }, AnswererOperator},
		{"older release sign-off", func(x answererFixture) *Flag {
			f := x.ask("", "pat")
			f.Ask = AskVerify
			x.eng.state.Items["I1"].ReleaseSignoff = f.ID
			return f
		}, AnswererItemOwner},
		{"older rollout exposure deadline ask", func(x answererFixture) *Flag {
			f := x.ask("", "rel")
			x.exposureRelease(f.ID)
			return f
		}, AnswererReleaseOwner},
		{"open ask", func(x answererFixture) *Flag { return x.ask("", "pat") }, AnswererWorkstreamRole},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := newAnswererFixture(t, true)
			f := tc.setup(x)
			recorded := f.Answerer
			if got := x.eng.state.FlagView(f).Answerer; got != tc.want {
				t.Fatalf("view answerer = %q, want %q", got, tc.want)
			}
			if f.Answerer != recorded {
				t.Fatalf("FlagView changed the recorded answerer to %q", f.Answerer)
			}
		})
	}
}

func TestAnswererLabels(t *testing.T) {
	for answerer, want := range map[Answerer]string{
		AnswererWorkstreamRole: "any workstream role",
		AnswererItemOwner:      "the item owner",
		AnswererReleaseOwner:   "the release owner",
		AnswererOperator:       "an operator",
	} {
		if got := answerer.Label(); got != want {
			t.Errorf("%q label = %q, want %q", answerer, got, want)
		}
	}
}

func TestFlagViewHasNoAnswererForAsksTheAnswerRouteRefuses(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(f *Flag)
	}{
		{"merge", func(f *Flag) { f.Ask = AskMerge }},
		{"review", func(f *Flag) { f.Ask = AskReview }},
		{"reply", func(f *Flag) { f.Ask = AskReply }},
		{"auto-merge hold", func(f *Flag) { f.Ask = AskAutoMergeHold }},
		{"item plan approval", func(f *Flag) { f.Ask = AskApprove }},
		{"remote termination hold", func(f *Flag) { f.Ask = AskVerify; f.UnconfirmedRemote = &UnconfirmedRemoteHold{RunID: "R1"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := newAnswererFixture(t, true)
			f := x.ask("", "pat")
			tc.setup(f)
			view := x.eng.state.FlagView(f)
			if view.Answerer != AnswererNone || view.Answerer.Label() == AnswererWorkstreamRole.Label() || view.Answerer.Label() != "" {
				t.Fatalf("view answerer = %q (label %q), want none and no label", view.Answerer, view.Answerer.Label())
			}
		})
	}
	x := newAnswererFixture(t, true)
	f := x.ask("", "pat")
	f.Ask, f.Subject = AskApprove, Subject{Kind: SubjectSlice, ID: "S1"}
	if got := x.eng.state.FlagView(f).Answerer; got != AnswererWorkstreamRole {
		t.Fatalf("slice approval view answerer = %q, want any workstream role", got)
	}
}

func TestAnswerRefusalNamesWhoMayAnswerOnlyWhenTheAnswererGoverns(t *testing.T) {
	x := newAnswererFixture(t, true)
	f := x.ask(AnswererItemOwner, "pat")
	err := x.eng.state.checkAnswerer(x.eng.cfg, f, "sam")
	if CodeOf(err) != CodeForbidden || !strings.Contains(err.Error(), "(who may answer: the item owner)") {
		t.Fatalf("answerer refusal = %v, want forbidden naming the item owner", err)
	}
	hold := x.ask("", "pat")
	hold.Ask, hold.UnconfirmedRemote = AskVerify, &UnconfirmedRemoteHold{RunID: "R1"}
	err = x.eng.state.checkAnswerer(x.eng.cfg, hold, "visitor")
	if CodeOf(err) != CodeForbidden || strings.Contains(err.Error(), "who may answer") {
		t.Fatalf("remote hold refusal = %v, want forbidden without a who-may-answer note", err)
	}
	err = x.eng.state.checkRemoteHoldResolver(x.eng.cfg, hold, "sam")
	if CodeOf(err) != CodeForbidden || strings.Contains(err.Error(), "who may answer") || !strings.Contains(err.Error(), "remote termination verification") {
		t.Fatalf("remote hold resolver refusal = %v, want the remote hold rule without a who-may-answer note", err)
	}
}
