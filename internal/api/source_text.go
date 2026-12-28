package api

import (
	"strings"
	"unicode"
)

// CleanSourceText is the one cleaner for free text that reaches a brief or a
// report as recorded data: planner notes, details, criteria and outcome-link
// reasons. It normalizes CRLF to LF, keeps newlines and tabs, and replaces every
// other control or Unicode format character, such as a bidi override, with
// U+FFFD so the text cannot reorder or hide what is printed around it.
func CleanSourceText(value string) string {
	return strings.Map(func(r rune) rune {
		if r != '\n' && r != '\t' && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r)) {
			return '\uFFFD'
		}
		return r
	}, strings.ReplaceAll(value, "\r\n", "\n"))
}
