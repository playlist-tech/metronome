package flow

import (
	"encoding/json"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jystringfellow/metronome/internal/githubapp"
)

const (
	ActNextRunner   = "runner"
	ActNextOwner    = "owner"
	ActNextOperator = "operator"

	GiveUpReasonLimit = 500
)

var ActNextValues = []string{ActNextRunner, ActNextOwner, ActNextOperator}

type GiveUp struct {
	Reason  string
	ActNext string
}

func (g GiveUp) normalise(safe func(string) bool) (GiveUp, error) {
	if !utf8.ValidString(g.Reason) {
		return GiveUp{}, fail(CodeInvalid, "give-up reason must be one UTF-8 line of at most %d bytes without control characters or credentials", GiveUpReasonLimit)
	}
	reason := strings.TrimSpace(g.Reason)
	if len(reason) > GiveUpReasonLimit || strings.ContainsFunc(reason, func(char rune) bool {
		return unicode.IsControl(char) || char == '\u2028' || char == '\u2029'
	}) || HoldsRunToken(reason) || githubapp.Redact(reason) != reason || reason != "" && safe != nil && !safe(reason) {
		return GiveUp{}, fail(CodeInvalid, "give-up reason must be one UTF-8 line of at most %d bytes without control characters or credentials", GiveUpReasonLimit)
	}
	actNext := g.ActNext
	if actNext == "" {
		actNext = ActNextRunner
	}
	if !slices.Contains(ActNextValues, actNext) {
		return GiveUp{}, fail(CodeInvalid, "act_next must be one of %s", strings.Join(ActNextValues, ", "))
	}
	return GiveUp{Reason: reason, ActNext: actNext}, nil
}

func redactGiveUpReason(reason string) string {
	return RedactRunTokens(githubapp.Redact(reason))
}

const GiveUpReasonWithheld = "reason withheld: it contained a credential"

func AutomaticGiveUp(text string, safe func(string) bool) GiveUp {
	text = strings.Map(func(char rune) rune {
		if unicode.IsControl(char) || char == '\u2028' || char == '\u2029' {
			return ' '
		}
		return char
	}, strings.ToValidUTF8(text, ""))
	reason := strings.Join(strings.Fields(redactGiveUpReason(text)), " ")
	if len(reason) > GiveUpReasonLimit {
		reason = strings.TrimSpace(strings.ToValidUTF8(reason[:GiveUpReasonLimit], ""))
	}
	giveUp, err := GiveUp{Reason: reason, ActNext: ActNextRunner}.normalise(safe)
	if err != nil || giveUp.Reason == "" {
		return GiveUp{Reason: GiveUpReasonWithheld, ActNext: ActNextRunner}
	}
	return giveUp
}

func DisplayGiveUpReason(reason string) string {
	reason = strings.Map(func(char rune) rune {
		if unicode.IsControl(char) || char == '\u2028' || char == '\u2029' {
			return ' '
		}
		return char
	}, strings.ToValidUTF8(reason, ""))
	return strings.Join(strings.Fields(redactGiveUpReason(reason)), " ")
}

func (s *State) giveUpOf(runID string) (reason, actNext string) {
	if r := s.Runs[runID]; r != nil && r.Closed {
		return DisplayGiveUpReason(r.GiveUpReason), r.ActNext
	}
	return "", ""
}

func (r Run) MarshalJSON() ([]byte, error) {
	type plain Run
	shown := plain(r)
	shown.GiveUpReason = DisplayGiveUpReason(shown.GiveUpReason)
	shown.InvalidPlan = DisplayGiveUpReason(shown.InvalidPlan)
	return json.Marshal(shown)
}
