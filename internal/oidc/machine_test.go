package oidc_test

import (
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/oidc"
	"github.com/jystringfellow/metronome/internal/oidc/oidctest"
)

func TestParseSubjectPattern(t *testing.T) {
	for _, tc := range []struct {
		pattern string
		valid   bool
		match   []string
		refuse  []string
	}{
		{"repo:acme/app:ref:refs/heads/main", true, []string{"repo:acme/app:ref:refs/heads/main"}, []string{"repo:acme/app:ref:refs/heads/main2", "xrepo:acme/app:ref:refs/heads/main", ""}},
		{"repo:acme/app:*", true, []string{"repo:acme/app:ref:refs/heads/main", "repo:acme/app:"}, []string{"repo:acme/other:ref", "repo:acme/app"}},
		{"system:serviceaccount:*:runner", true, []string{"system:serviceaccount:ci:runner"}, []string{"system:serviceaccount:ci:runner-2"}},
		{"a.b+c(d)", true, []string{"a.b+c(d)"}, []string{"axb+c(d)", "abbc(d)"}},
		{"", false, nil, nil},
		{"   ", false, nil, nil},
		{"*", false, nil, nil},
		{"**", false, nil, nil},
		{"repo acme", false, nil, nil},
		{"repo:\nacme", false, nil, nil},
	} {
		t.Run(tc.pattern, func(t *testing.T) {
			pattern, err := oidc.ParseSubjectPattern(tc.pattern)
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%t: %v", tc.valid, err)
			}
			for _, subject := range tc.match {
				if !pattern.Match(subject) {
					t.Errorf("%q did not match %q", tc.pattern, subject)
				}
			}
			for _, subject := range tc.refuse {
				if pattern.Match(subject) {
					t.Errorf("%q matched %q", tc.pattern, subject)
				}
			}
		})
	}
	if (oidc.SubjectPattern{}).Match("anything") {
		t.Fatal("the zero pattern matched")
	}
}

func TestTrustMachineBearers(t *testing.T) {
	people := oidctest.New(t)
	platform := oidctest.New(t)
	pattern := func(raw string) oidc.SubjectPattern {
		p, err := oidc.ParseSubjectPattern(raw)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	peopleKeys := &oidc.KeySet{Issuer: people.URL}
	trust := oidc.Trust{
		People: oidc.Issuers{people.URL: {Keys: peopleKeys, Audience: "metronome", Mapping: oidc.Mapping{Claim: "preferred_username"}}},
		Machines: []oidc.Machine{
			{Verifier: oidc.Verifier{Keys: &oidc.KeySet{Issuer: platform.URL}, Audience: "runners"}, Subject: pattern("repo:acme/app:*"), Runner: "app-runner"},
			{Verifier: oidc.Verifier{Keys: &oidc.KeySet{Issuer: platform.URL}, Audience: "runners"}, Subject: pattern("repo:acme/*:ref:refs/heads/shared"), Runner: "shared-runner"},
			{Verifier: oidc.Verifier{Keys: peopleKeys, Audience: "service-accounts"}, Subject: pattern("service-account-ci"), Runner: "ci-runner"},
		},
	}
	exp := time.Now().Add(time.Hour).Unix()
	for _, tc := range []struct {
		name, alg string
		claims    map[string]any
		actor     string
		machine   string
		err       string
	}{
		{"machine RS256", "RS256", map[string]any{"iss": platform.URL, "aud": "runners", "exp": exp, "sub": "repo:acme/app:ref:refs/heads/main"}, "app-runner", "app-runner", ""},
		{"machine ES256 audience list", "ES256", map[string]any{"iss": platform.URL, "aud": []string{"other", "runners"}, "exp": exp, "sub": "repo:acme/web:ref:refs/heads/shared"}, "shared-runner", "shared-runner", ""},
		{"ambiguous subject", "RS256", map[string]any{"iss": platform.URL, "aud": "runners", "exp": exp, "sub": "repo:acme/app:ref:refs/heads/shared"}, "", "", "subject matches more than one machine identity"},
		{"machine within skew", "RS256", map[string]any{"iss": platform.URL, "aud": "runners", "exp": time.Now().Add(-30 * time.Second).Unix(), "sub": "repo:acme/app:x"}, "app-runner", "app-runner", ""},
		{"machine not yet valid", "RS256", map[string]any{"iss": platform.URL, "aud": "runners", "exp": exp, "nbf": time.Now().Add(time.Hour).Unix(), "sub": "repo:acme/app:x"}, "", "", "not yet valid"},
		{"machine without expiry", "RS256", map[string]any{"iss": platform.URL, "aud": "runners", "sub": "repo:acme/app:x"}, "", "", "malformed"},
		{"machine actor claim ignored", "RS256", map[string]any{"iss": platform.URL, "aud": "runners", "exp": exp, "sub": "repo:acme/app:x", "preferred_username": "operator"}, "app-runner", "app-runner", ""},
		{"machine from the sign-in issuer", "RS256", map[string]any{"iss": people.URL, "aud": "service-accounts", "exp": exp, "sub": "service-account-ci"}, "ci-runner", "ci-runner", ""},
		{"person from the shared issuer", "RS256", map[string]any{"iss": people.URL, "aud": "metronome", "exp": exp, "sub": "service-account-ci", "preferred_username": "pat"}, "pat", "", ""},
		{"untrusted subject from the shared issuer", "RS256", map[string]any{"iss": people.URL, "aud": "service-accounts", "exp": exp, "sub": "someone-else"}, "", "", "untrusted subject"},
		{"expired person from the shared issuer", "RS256", map[string]any{"iss": people.URL, "aud": "metronome", "exp": time.Now().Add(-2 * time.Minute).Unix(), "sub": "pat-id", "preferred_username": "pat"}, "", "", "expired"},
		{"wrong audience", "RS256", map[string]any{"iss": platform.URL, "aud": "metronome", "exp": exp, "sub": "repo:acme/app:x"}, "", "", "wrong audience"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id, machine, err := trust.AuthenticateBearer(t.Context(), oidctest.Sign(t, tc.alg, map[string]string{"RS256": "first", "ES256": "ec"}[tc.alg], tc.claims))
			if tc.err != "" {
				if err == nil || err.Error() != tc.err || machine != "" || id != (oidc.Identity{}) {
					t.Fatalf("want %q, got %+v %q %v", tc.err, id, machine, err)
				}
				return
			}
			if err != nil || id.Actor != tc.actor || machine != tc.machine || id.Issuer != tc.claims["iss"] || id.Subject != tc.claims["sub"] {
				t.Fatalf("got %+v %q %v", id, machine, err)
			}
		})
	}
	machineToken := oidctest.Sign(t, "RS256", "first", map[string]any{"iss": platform.URL, "aud": "runners", "exp": exp, "sub": "repo:acme/app:x"})
	if _, err := trust.Authenticate(t.Context(), machineToken); err == nil || err.Error() != "wrong issuer" {
		t.Fatalf("board and session sign-in accepted a machine token: %v", err)
	}
	serviceToken := oidctest.Sign(t, "RS256", "first", map[string]any{"iss": people.URL, "aud": "service-accounts", "exp": exp, "sub": "service-account-ci"})
	if _, err := trust.Authenticate(t.Context(), serviceToken); err == nil || err.Error() != "wrong audience" {
		t.Fatalf("board and session sign-in accepted a machine token from the sign-in issuer: %v", err)
	}
}
