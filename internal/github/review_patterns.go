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

const ciCommandReason = "CI command: it asks CI to run again, not for a change, so it does not start rework"
const noFindingsReason = "no-findings summary from a trusted bot: it reports nothing to fix, so it does not start rework"

// ignoredConversation reads the no-findings rule only for bot authors and only once the workstream lists
// a no-findings pattern, so empty lists leave every comment counted as before.
func ignoredConversation(comment Comment, settings flow.ReviewSettings) string {
	if matched, _ := commandBody(comment.Body, settings.Command); matched {
		return ""
	}
	if IsCICommand(settings, comment.Body) {
		return ciCommandReason
	}
	if len(settings.NoFindingsPatterns) > 0 && isBotAuthor(comment.Author) && IsNoFindings(settings, comment.Body) {
		return noFindingsReason
	}
	return ""
}

// ignoredReview reports why a trusted bot's no-findings review is not feedback. The
// review still counts while the bot has a comment in an open thread. A thread the
// poller resolved stays answered unless a counted comment pushed back after the
// poller's latest reply, and a thread past the reopen cap never un-ignores the review.
func ignoredReview(review ReviewBody, settings flow.ReviewSettings, sl flow.Slice, owner string, activity *Activity, canWrite func(string) (bool, error)) (string, error) {
	if review.State == ReviewChangesRequested {
		return "", nil
	}
	if matched, _ := commandBody(review.Body, settings.Command); matched || len(settings.NoFindingsPatterns) == 0 || !isBotAuthor(review.Author) || !IsNoFindings(settings, review.Body) {
		return "", nil
	}
	author := flow.NormalizeBotLogin(review.Author.Login)
	for _, thread := range activity.Threads {
		if !slices.ContainsFunc(thread.Comments, func(c Comment) bool { return flow.NormalizeBotLogin(c.Author.Login) == author }) {
			continue
		}
		if !thread.Resolved {
			return "", nil
		}
		if !reopenEligible(thread, settings, activity.Viewer) || reopenCapped(sl, settings, thread, activity.Viewer) {
			// A capped thread goes to the owner; its pushback must not start rework through the review body.
			continue
		}
		pushback, err := reopenPushback(thread, sl, settings, owner, activity, canWrite)
		if err != nil {
			return "", err
		}
		if pushback != nil {
			return "", nil
		}
	}
	return noFindingsReason, nil
}
