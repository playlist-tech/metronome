package flow

import "testing"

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
