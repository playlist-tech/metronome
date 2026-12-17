package github

import (
	"strings"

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
// around them must be all-clear vocabulary for the body to count.
func IsNoFindings(settings flow.ReviewSettings, body string) bool {
	if strings.TrimSpace(body) == "" || FindingSeverityOf(body) != SeverityNone {
		return false
	}
	if isAllClear(body) {
		return true
	}
	rest, matched := strings.ToLower(body), false
	for _, pattern := range settings.NoFindingsPatterns {
		pattern = strings.ToLower(pattern)
		if strings.Contains(rest, pattern) {
			rest, matched = strings.ReplaceAll(rest, pattern, " "), true
		}
	}
	clear, _ := clearVocabulary(rest)
	return matched && clear
}
