package github

import (
	"regexp"
	"strings"
	"unicode"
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
	severityWord     = regexp.MustCompile(`\b(CRITICAL|HIGH|MEDIUM|LOW)\b`)
	// The count cell after a label in rows such as "| HIGH | 0 |", "- MEDIUM: none found", "issues: none" or
	// "0 (none)". The \b after the count keeps prose such as "0-day" from reading as a zero.
	zeroCount = regexp.MustCompile(`(?i)^(?:(?:issues?|findings?)\s*:?\s*)?(?:0|none|no|zero)\b(?:[\s(]+(?:none|found|findings?|issues?)\)?)*[^\pL\pN]*$`)
	// Further labels joined to a leading one, as in "CRITICAL/HIGH issues: none", share its count.
	joinedLabels = regexp.MustCompile(`^(?:\s*[/&,]\s*(?:CRITICAL|HIGH|MEDIUM|LOW)\b)+`)
	nonZeroCount = regexp.MustCompile(`^0*[1-9][0-9]*[^\pL\pN]*$`)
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
	for _, match := range labelledSeverity.FindAllStringSubmatchIndex(body, -1) {
		if zeroCount.MatchString(countAfter(restOfLine(body, match[1]))) {
			continue
		}
		highest = max(highest, parseSeverity(body[match[2]:match[3]]))
	}
	for _, match := range leadingSeverity.FindAllStringSubmatchIndex(body, -1) {
		rest := restOfLine(body, match[1])
		count := countAfter(joinedLabels.ReplaceAllString(rest, ""))
		// A bare heading such as "### CRITICAL" takes its count from the next non-blank line, so a
		// "None" under it is an all-clear while finding text under it is still a finding.
		if count == "" {
			count = countAfter(nextNonBlankLine(body, match[1]))
		}
		if !zeroCount.MatchString(count) {
			highest = max(highest, parseSeverity(body[match[2]:match[3]]))
		}
		// Further labels on the line count only as tally entries such as "HIGH: 0, MEDIUM: 2".
		for _, next := range severityWord.FindAllStringSubmatchIndex(rest, -1) {
			if nonZeroCount.MatchString(countAfter(rest[next[1]:])) {
				highest = max(highest, parseSeverity(rest[next[2]:next[3]]))
			}
		}
	}
	return highest
}

func restOfLine(body string, from int) string {
	rest := body[from:]
	if end := strings.IndexByte(rest, '\n'); end >= 0 {
		rest = rest[:end]
	}
	return rest
}

func nextNonBlankLine(body string, from int) string {
	rest := body[from:]
	end := strings.IndexByte(rest, '\n')
	if end < 0 {
		return ""
	}
	for _, line := range strings.Split(rest[end+1:], "\n") {
		if strings.TrimSpace(line) != "" {
			return line
		}
	}
	return ""
}

// countAfter returns the token following a severity label, up to the next label, comma or pipe.
func countAfter(rest string) string {
	if loc := severityWord.FindStringIndex(rest); loc != nil {
		rest = rest[:loc[0]]
	}
	rest = strings.TrimLeftFunc(rest, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) })
	if end := strings.IndexAny(rest, ",|"); end >= 0 {
		rest = rest[:end]
	}
	return strings.TrimSpace(rest)
}

func isBlockingFinding(body string) bool {
	return FindingSeverityOf(body) >= BlockingSeverity
}

func isBotAuthor(author Author) bool {
	return author.Bot || strings.HasSuffix(strings.ToLower(author.Login), "[bot]")
}
