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
	for _, pattern := range []*regexp.Regexp{labelledSeverity, leadingSeverity} {
		for _, match := range pattern.FindAllStringSubmatch(body, -1) {
			highest = max(highest, parseSeverity(match[1]))
		}
	}
	return highest
}

func isBlockingFinding(body string) bool {
	return FindingSeverityOf(body) >= BlockingSeverity
}

func isBotAuthor(author Author) bool {
	return author.Bot || strings.HasSuffix(strings.ToLower(author.Login), "[bot]")
}
