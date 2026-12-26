package oidc

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// SubjectPattern matches a token subject exactly, with each * matching any run of characters.
type SubjectPattern struct {
	re *regexp.Regexp
}

func ParseSubjectPattern(pattern string) (SubjectPattern, error) {
	if strings.TrimSpace(pattern) == "" {
		return SubjectPattern{}, errors.New("subject pattern must not be blank")
	}
	if len(pattern) > 256 || !utf8.ValidString(pattern) || strings.ContainsFunc(pattern, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return SubjectPattern{}, errors.New("subject pattern must be at most 256 bytes of UTF-8 without spaces or control characters")
	}
	if strings.Trim(pattern, "*") == "" {
		return SubjectPattern{}, errors.New("subject pattern must contain more than wildcards")
	}
	parts := strings.Split(pattern, "*")
	for i, part := range parts {
		parts[i] = regexp.QuoteMeta(part)
	}
	return SubjectPattern{re: regexp.MustCompile(`\A` + strings.Join(parts, ".*") + `\z`)}, nil
}

func (p SubjectPattern) Match(subject string) bool {
	return p.re != nil && subject != "" && p.re.MatchString(subject)
}

type Machine struct {
	Verifier Verifier
	Subject  SubjectPattern
	Runner   string
}

type Trust struct {
	People   Issuers
	Machines []Machine
}

func (t Trust) Authenticate(ctx context.Context, raw string) (Identity, error) {
	return t.People.Authenticate(ctx, raw)
}

func (t Trust) AuthenticateBearer(ctx context.Context, raw string) (Identity, string, error) {
	parts, claims, err := parse(raw)
	if err != nil {
		return Identity{}, "", err
	}
	issuer := claims.text("iss")
	var matched *Machine
	var refusal error
	for i := range t.Machines {
		m := &t.Machines[i]
		if m.Verifier.Keys == nil || m.Verifier.Keys.Issuer != issuer {
			continue
		}
		if _, err := m.Verifier.verify(ctx, parts, claims); err != nil {
			if errors.Is(err, ErrUnavailable) {
				return Identity{}, "", err
			}
			if refusal == nil {
				refusal = err
			}
			continue
		}
		if !m.Subject.Match(claims.text("sub")) {
			if refusal == nil {
				refusal = errors.New("untrusted subject")
			}
			continue
		}
		if matched != nil {
			return Identity{}, "", errors.New("subject matches more than one machine identity")
		}
		matched = m
	}
	if matched != nil {
		return Identity{Actor: matched.Runner, Issuer: issuer, Subject: claims.text("sub")}, matched.Runner, nil
	}
	if v, ok := t.People[issuer]; ok {
		verified, err := v.verify(ctx, parts, claims)
		if err != nil && refusal != nil && !errors.Is(err, ErrUnavailable) && !names(claims, v.Audience) {
			return Identity{}, "", refusal
		}
		if err != nil {
			return Identity{}, "", err
		}
		identity, err := v.Mapping.Identity(verified)
		return identity, "", err
	}
	if refusal != nil {
		return Identity{}, "", refusal
	}
	return Identity{}, "", errors.New("wrong issuer")
}

func names(claims Claims, audience string) bool {
	var list []string
	return claims.text("aud") == audience || json.Unmarshal(claims["aud"], &list) == nil && slices.Contains(list, audience)
}
