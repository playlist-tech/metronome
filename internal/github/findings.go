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
	// A labelled severity that names a reporting threshold rather than a finding, as in "Minimum
	// severity: medium" or "Severity threshold" settings text: the word before the label says so.
	thresholdPrefix = regexp.MustCompile(`(?i)\b(?:minimum|min|lowest|cutoff|threshold)\W{0,3}$`)
	// A level followed by "or above", "and higher", "+" is a threshold range, as in "severity: high or
	// above", not a finding at that level.
	thresholdSuffix = regexp.MustCompile(`(?i)^\s*(?:\+|(?:(?:and|or|&)\s+)?(?:above|higher|up|greater)\b)`)
	// Further labels joined to a leading one, as in "CRITICAL/HIGH issues: none" or "CRITICAL and HIGH
	// issues: none", share its count.
	joinedLabels = regexp.MustCompile(`^(?:\s*(?:[/&,]|\band\b|\bor\b)\s*(?:CRITICAL|HIGH|MEDIUM|LOW)\b)+`)
	// A tally count may carry a noun, as in "HIGH: 2 issues", but must lead with the number so later
	// labels in prose, as in "LOW: the HIGH bit is not masked", stay unread.
	nonZeroCount = regexp.MustCompile(`^0*[1-9][0-9]*(?:[^\pL\pN]|$)`)
	// A count directly before the leading label, as in "0 CRITICAL, 3 HIGH", marks a count-first tally.
	countFirstPrefix = regexp.MustCompile(`[0-9]+[\s*_]+$`)
	// The last number since the previous label is the count, so "0 CRITICAL issues, 1 HIGH" gives HIGH 1.
	precedingCount = regexp.MustCompile(`([0-9]+)[^0-9]*$`)
	// A leading severity word that qualifies what follows, as in "HIGH CONFIDENCE: no issues found",
	// "MEDIUM risk overall" or "HIGH-level overview", is prose rather than a finding label.
	severityQualifies = regexp.MustCompile(`^(?:-\pL|[\s*_]+(?i:confidence|risk|level|levels|priority|impact|likelihood|probability|certainty|overall)\b)`)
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
		rest := restOfLine(body, match[1])
		if thresholdSuffix.MatchString(rest) || thresholdPrefix.MatchString(body[lineStart(body, match[0]):match[0]]) {
			continue
		}
		count := countAfter(rest)
		// A label with nothing after it, as in "Severity: HIGH" over "None", takes its count from the
		// next non-blank line, as a bare leading heading does.
		if count == "" {
			count = countAfter(nextNonBlankLine(body, match[1]))
		}
		if isAllClear(count) {
			continue
		}
		highest = max(highest, parseSeverity(body[match[2]:match[3]]))
	}
	for _, match := range leadingSeverity.FindAllStringSubmatchIndex(body, -1) {
		if countFirstPrefix.MatchString(body[match[0]:match[2]]) {
			highest = max(highest, countFirstSeverity(restOfLine(body, match[0])))
			continue
		}
		rest := restOfLine(body, match[1])
		if !severityQualifies.MatchString(rest) {
			count := countAfter(joinedLabels.ReplaceAllString(rest, ""))
			// A bare heading such as "### CRITICAL" takes its count from the next non-blank line, so a
			// "None" under it is an all-clear while finding text under it is still a finding.
			if count == "" {
				count = countAfter(nextNonBlankLine(body, match[1]))
			}
			if !isAllClear(count) {
				highest = max(highest, parseSeverity(body[match[2]:match[3]]))
			}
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

// countFirstSeverity reads a tally such as "0 CRITICAL, 0 HIGH, 3 LOW", where each label's count is
// the number before it; a label counts only when that number is non-zero.
func countFirstSeverity(line string) FindingSeverity {
	highest := SeverityNone
	from := 0
	for _, label := range severityWord.FindAllStringSubmatchIndex(line, -1) {
		if count := precedingCount.FindStringSubmatch(line[from:label[0]]); count != nil && strings.Trim(count[1], "0") != "" {
			highest = max(highest, parseSeverity(line[label[2]:label[3]]))
		}
		from = label[1]
	}
	return highest
}

func lineStart(body string, at int) int {
	return strings.LastIndexByte(body[:at], '\n') + 1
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

// clearWords may accompany a zero in an all-clear report such as "MEDIUM and above: none" or
// "No high-severity issues found."; any other word makes the text finding content.
var clearWords = map[string]bool{
	"none": true, "no": true, "zero": true, "nil": true,
	"found": true, "finding": true, "findings": true, "issue": true, "issues": true,
	"problem": true, "problems": true, "detected": true, "identified": true, "reported": true,
	"severity": true, "critical": true, "high": true, "medium": true, "low": true,
	"and": true, "or": true, "above": true, "higher": true,
	// Ordinary clean-summary wording around a zero, as in "none. Nothing to report", "0 - looks good"
	// or "0 (all resolved)". Words that tend to open a finding description stay out.
	"nothing": true, "looks": true, "good": true, "resolved": true, "clean": true, "all": true,
	"clear": true, "cleared": true, "report": true, "reports": true, "to": true, "outstanding": true,
	"remaining": true, "pending": true, "new": true, "review": true, "reviewed": true, "ok": true,
	"okay": true, "addressed": true,
}

var zeroWords = map[string]bool{"none": true, "no": true, "zero": true, "nil": true, "nothing": true}

// isAllClear reports whether the text after a severity label says that severity has no findings: it
// must carry a zero ("0", "none", "no", "zero") and nothing but all-clear vocabulary, so a positive
// count, a path, a code span or a description keeps the label a finding.
func isAllClear(text string) bool {
	clear, sawZero := clearVocabulary(text)
	return clear && sawZero
}

// clearVocabulary reports whether text holds only all-clear vocabulary and whether it carries a zero.
func clearVocabulary(text string) (clear, sawZero bool) {
	tokens := strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) })
	for _, token := range tokens {
		switch {
		case strings.Trim(token, "0") == "":
			sawZero = true
		case zeroWords[token]:
			sawZero = true
		case !clearWords[token]:
			return false, false
		}
	}
	return true, sawZero
}

func isBlockingFinding(body string) bool {
	return FindingSeverityOf(body) >= BlockingSeverity
}

func isBotAuthor(author Author) bool {
	return author.Bot || strings.HasSuffix(strings.ToLower(author.Login), "[bot]")
}
