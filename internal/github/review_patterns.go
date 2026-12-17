package github

import (
	"cmp"
	"slices"
	"strings"
	"unicode"

	"github.com/jystringfellow/metronome/internal/flow"
)

func IsCICommand(settings flow.ReviewSettings, body string) bool {
	body = strings.TrimSpace(body)
	if body == "" || strings.ContainsAny(body, "\r\n") {
		return false
	}
	for _, prefix := range settings.CICommandPrefixes {
		if body == prefix || strings.HasPrefix(body, prefix+" ") {
			return true
		}
	}
	return false
}

// IsNoFindings matches configured patterns as case-insensitive literal phrases; whatever text remains
// around them must be all-clear vocabulary carrying a zero, or nothing at all, for the body to count.
func IsNoFindings(settings flow.ReviewSettings, body string) bool {
	if strings.TrimSpace(body) == "" || FindingSeverityOf(body) != SeverityNone {
		return false
	}
	if isAllClear(body) {
		return true
	}
	patterns := make([]string, len(settings.NoFindingsPatterns))
	for i, pattern := range settings.NoFindingsPatterns {
		patterns[i] = strings.ToLower(pattern)
	}
	slices.SortStableFunc(patterns, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	rest, matched := strings.ToLower(body), false
	for _, pattern := range patterns {
		if strings.Contains(rest, pattern) {
			rest, matched = strings.ReplaceAll(rest, pattern, " "), true
		}
	}
	clear, sawZero := clearVocabulary(rest)
	leftover := strings.FieldsFunc(rest, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) })
	return matched && clear && (sawZero || len(leftover) == 0)
}
