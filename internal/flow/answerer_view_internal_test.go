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
		{"remote termination hold", func(x answererFixture) *Flag {
			f := x.ask("", "pat")
			f.Ask, f.UnconfirmedRemote = AskVerify, &UnconfirmedRemoteHold{RunID: "R1"}
			return f
		}, AnswererRemoteHoldResolver},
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
		AnswererWorkstreamRole:     "any workstream role",
		AnswererItemOwner:          "the item owner",
		AnswererReleaseOwner:       "the release owner",
		AnswererOperator:           "an operator",
		AnswererWorkstreamOwner:    "the addressed workstream owner, a workstream owner or the item owner",
		AnswererRemoteHoldResolver: "the ask owner, the item owner or a workstream owner",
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
		{"promotion", func(f *Flag) { f.Ask = AskPromotion }},
		{"item plan approval", func(f *Flag) { f.Ask = AskApprove }},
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
	const holdNote = "(who may answer: the ask owner, the item owner or a workstream owner)"
	for _, check := range []func(Config, *Flag, string) error{x.eng.state.checkAnswerer, x.eng.state.checkRemoteHoldResolver} {
		err = check(x.eng.cfg, hold, "sam")
		if CodeOf(err) != CodeForbidden || !strings.Contains(err.Error(), "remote termination verification") || !strings.HasSuffix(err.Error(), holdNote) {
			t.Fatalf("remote hold refusal = %v, want the remote hold rule naming its resolvers", err)
		}
	}
	x.wantAnswerers(t, hold, []string{"pat", "lead", "op"}, []string{"sam", "rel", "visitor"})
	hold.Owner = "rel"
	x.wantAnswerers(t, hold, []string{"rel", "pat", "lead", "op"}, []string{"sam", "visitor"})
}
