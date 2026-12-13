package github

import (
	"regexp"
	"strings"
)

type FindingSeverity int

const (
	SeverityNone FindingSeverity = iota
	SeverityLow
	SeverityMedium
	SeverityHigh
	SeverityCritical
)

const BlockingSeverity = SeverityMedium

var (
	labelledSeverity = regexp.MustCompile(`(?i)\bseverity\b[^\pL\n]{0,6}(critical|high|medium|low)\b`)
	leadingSeverity  = regexp.MustCompile(`(?m)^[^\pL\n]{0,8}(CRITICAL|HIGH|MEDIUM|LOW)\b`)
	// The rest of a summary row such as "| HIGH | 0 |" or "- MEDIUM: none found".
	zeroCountRest = regexp.MustCompile(`(?i)^(?:[^\pL\pN\n]*(?:0|none|no)(?:\s+(?:found|findings?|issues?))*)+[^\pL\pN\n]*$`)
)

func parseSeverity(word string) FindingSeverity {
	switch strings.ToLower(word) {
	case "critical":
		return SeverityCritical
	case "high":
		return SeverityHigh
	case "medium":
		return SeverityMedium
	case "low":
		return SeverityLow
	}
	return SeverityNone
}

func FindingSeverityOf(body string) FindingSeverity {
	highest := SeverityNone
	for _, match := range labelledSeverity.FindAllStringSubmatch(body, -1) {
		highest = max(highest, parseSeverity(match[1]))
	}
	for _, match := range leadingSeverity.FindAllStringSubmatchIndex(body, -1) {
		rest := body[match[1]:]
		if end := strings.IndexByte(rest, '\n'); end >= 0 {
			rest = rest[:end]
		}
		if zeroCountRest.MatchString(rest) {
			continue
		}
		highest = max(highest, parseSeverity(body[match[2]:match[3]]))
	}
	return highest
}

func isBlockingFinding(body string) bool {
	return FindingSeverityOf(body) >= BlockingSeverity
}

func isBotAuthor(author Author) bool {
	return author.Bot || strings.HasSuffix(strings.ToLower(author.Login), "[bot]")
}
