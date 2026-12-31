package github

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

type verdictBlocker struct {
	Severity string
	Path     string
	Line     int
	EndLine  int
	Text     string
}

type verdictFeedback struct {
	Review    ReviewBody
	Unmatched []verdictBlocker
}

var (
	verdictLinePattern     = regexp.MustCompile(`(?i)^[\s>#*_-]*verdict[\s*_]*:`)
	blockersHeadingPattern = regexp.MustCompile(`(?i)^[\s>#*_]*blockers?[\s*_]*:?[\s*_]*$`)
	blockerItemPattern     = regexp.MustCompile(`^\s*(?:[-*+]|\d+[.)])\s+(.*)$`)
	severityPattern        = regexp.MustCompile(`(?i)^(?:[*_]*[\[(]\s*(low|medium|high|critical)\s*[\])][*_]*|[*_]*(low|medium|high|critical)[*_]*\s*(?:[:\x{2013}\x{2014}]|-\s)[*_]*)[\s:-]*`)
	markdownHeadingPattern = regexp.MustCompile(`^\s{0,3}(?:#{1,6}(?:\s|$)|\*\*[^*]+\*\*:?\s*$)`)
	locationPattern        = regexp.MustCompile("^`?([^\\s:`]+):(\\d+)(?:-(\\d+))?`?[\\s:\\x{2013}\\x{2014}-]*")
)

func severityRank(severity string) int {
	switch severity {
	case "LOW":
		return 1
	case "MEDIUM":
		return 2
	case "HIGH":
		return 3
	case "CRITICAL":
		return 4
	}
	return 0
}

func (b verdictBlocker) startsRework() bool {
	return severityRank(b.Severity) >= severityRank("MEDIUM")
}

func (b verdictBlocker) location() string {
	if b.Path == "" || b.Line == 0 {
		return ""
	}
	return b.Path + ":" + strconv.Itoa(b.Line)
}

func parseVerdictBlockers(body string) ([]verdictBlocker, bool) {
	var items []string
	var isVerdict, inBlockers, inItem, blank bool
	itemIndent := -1
	for _, line := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
		indent := len(line) - len(strings.TrimLeft(line, " \t"))
		switch {
		case verdictLinePattern.MatchString(line):
			isVerdict, inBlockers = true, false
		case blockersHeadingPattern.MatchString(line):
			inBlockers, inItem, blank, itemIndent = true, false, false, -1
		case !inBlockers:
		case strings.TrimSpace(line) == "":
			blank = true
		default:
			match := blockerItemPattern.FindStringSubmatch(line)
			switch {
			case match != nil && (itemIndent < 0 || indent <= itemIndent):
				items = append(items, match[1])
				itemIndent, inItem = indent, true
			case match != nil, blank && indent > itemIndent && itemIndent >= 0:
				inItem = false
			case blank || itemIndent < 0 || markdownHeadingPattern.MatchString(line):
				inBlockers = false
			case inItem:
				items[len(items)-1] += " " + strings.TrimSpace(line)
			}
			blank = false
		}
	}
	var blockers []verdictBlocker
	for _, item := range items {
		if blocker, ok := parseVerdictBlocker(item); ok {
			blockers = append(blockers, blocker)
		}
	}
	return blockers, isVerdict
}

func parseVerdictBlocker(item string) (verdictBlocker, bool) {
	blocker := verdictBlocker{Severity: "MEDIUM"}
	item = strings.TrimSpace(item)
	if isPlaceholderItem(item) {
		return verdictBlocker{}, false
	}
	if match := severityPattern.FindStringSubmatch(item); match != nil {
		blocker.Severity = strings.ToUpper(match[1] + match[2])
		item = item[len(match[0]):]
	}
	if match := locationPattern.FindStringSubmatch(item); match != nil {
		if line, err := strconv.Atoi(match[2]); err == nil && line > 0 {
			blocker.Path, blocker.Line, blocker.EndLine = match[1], line, line
			if end, err := strconv.Atoi(match[3]); err == nil && end > line {
				blocker.EndLine = end
			}
			item = item[len(match[0]):]
		}
	}
	blocker.Text = strings.TrimSpace(item)
	if blocker.Path == "" && isPlaceholderItem(blocker.Text) {
		return verdictBlocker{}, false
	}
	return blocker, blocker.Text != "" || blocker.Path != ""
}

var placeholderPathPattern = regexp.MustCompile(`\S+\.[A-Za-z0-9]+:\d+`)

// placeholderLeads are the words an "empty list" phrasing may start with.
var placeholderLeads = map[string]bool{"no": true, "none": true, "nothing": true, "n/a": true, "na": true, "nil": true}

// placeholderWords is the whole vocabulary of an "empty list" phrasing. A phrase
// using any other word ("No rate limiting on the login endpoint") describes a
// finding, not an empty list.
var placeholderWords = map[string]bool{
	"none": true, "no": true, "n/a": true, "na": true, "nothing": true, "not": true, "nil": true,
	"blocker": true, "blockers": true, "blocking": true, "issue": true, "issues": true,
	"finding": true, "findings": true, "concern": true, "concerns": true,
	"problem": true, "problems": true, "found": true, "identified": true, "noted": true,
	"reported": true, "to": true, "report": true, "here": true, "applicable": true, "any": true,
}

// isPlaceholderItem reports whether a blockers-list item means "nothing to fix"
// rather than naming a finding. It matches a bare none/n/a/na/nothing, or a short
// empty-list phrase ("No blockers found", "None identified", "Nothing to report")
// made only of words from placeholderWords. Anything naming a file, a code span
// or a severity label, or using any other word, is treated as a real blocker.
func isPlaceholderItem(text string) bool {
	raw := text
	text = strings.ToLower(strings.Trim(text, " \t*_`()[]<>.!,;:-~\u2013\u2014"))
	switch text {
	case "none", "n/a", "na", "nothing":
		return true
	}
	words := strings.Fields(text)
	if len(words) == 0 || !placeholderLeads[words[0]] {
		return false
	}
	for _, word := range words {
		if !placeholderWords[strings.Trim(word, ".!,;:*_()")] {
			return false
		}
	}
	return !strings.Contains(raw, "`") && !placeholderPathPattern.MatchString(raw) && !severityPattern.MatchString(strings.TrimSpace(raw))
}

func normalizeFindingText(text string) string {
	text = strings.Map(func(r rune) rune {
		if r == '`' || r == '*' || r == '_' {
			return -1
		}
		return r
	}, strings.ToLower(text))
	return strings.Join(strings.Fields(text), " ")
}

func (b verdictBlocker) coversLine(line int) bool {
	return line > 0 && line >= b.Line && line <= max(b.Line, b.EndLine)
}

func blockerOnThread(blocker verdictBlocker, threads []Thread, covers func(Thread) bool) bool {
	var text string
	if blocker.Path == "" || blocker.Line == 0 {
		text = normalizeFindingText(blocker.Text)
		if text == "" {
			return false
		}
	}
	for _, thread := range threads {
		if !covers(thread) {
			continue
		}
		if text == "" {
			if thread.Path == blocker.Path && (blocker.coversLine(thread.Line) || blocker.coversLine(thread.OriginalLine)) {
				return true
			}
			continue
		}
		for _, comment := range thread.Comments {
			if strings.Contains(normalizeFindingText(comment.Body), text) {
				return true
			}
		}
	}
	return false
}

// countedThreads returns the threads carrying a comment Metronome acts on, resolved ones included.
func countedThreads(activity *Activity, settings flow.ReviewSettings, sl flow.Slice, canWrite func(string) (bool, error)) ([]Thread, error) {
	var threads []Thread
	for _, thread := range activity.Threads {
		for _, comment := range thread.Comments {
			ok, err := Counted(comment, settings, sl, activity, canWrite)
			if err != nil {
				return nil, err
			}
			if ok {
				threads = append(threads, thread)
				break
			}
		}
	}
	return threads, nil
}

var noCodeChangePattern = regexp.MustCompile("^" + strings.Replace(regexp.QuoteMeta(noCodeChangeReply), "%s", `\S+`, 1))

// answeredSince reports whether Metronome answered the thread with no code change after the given time.
func answeredSince(thread Thread, activity *Activity, sl flow.Slice, since time.Time) bool {
	return slices.ContainsFunc(thread.Comments, func(comment Comment) bool {
		ours := slices.Contains(sl.ReviewReplies, comment.ID) || (isViewer(comment.Author, activity.Viewer) && strings.Contains(comment.Body, replyMarker))
		return ours && comment.CreatedAt.After(since) && noCodeChangePattern.MatchString(comment.Body)
	})
}

// owner is the item owner: a thread's settled state is decided with the same later-comment rules
// as review entry (threadPushback and the reopen cap), so a verdict blocker is never dropped on a
// thread review entry treats as settled.
func verdictFeedbacks(activity *Activity, settings flow.ReviewSettings, sl flow.Slice, owner, head string, canWrite func(string) (bool, error)) (map[string]verdictFeedback, error) {
	result := map[string]verdictFeedback{}
	if activity == nil || head == "" {
		return result, nil
	}
	latest := map[string]ReviewBody{}
	for _, review := range activity.ReviewBodies {
		if review.CommitSHA != head || !(review.State == ReviewApproved || review.State == ReviewChangesRequested || review.State == ReviewCommented) {
			continue
		}
		reviewer, required := settings.RequiredAIReviewerFor(review.Author.Login)
		if !required || !review.Author.Bot {
			continue
		}
		if _, isVerdict := parseVerdictBlockers(review.Body); !isVerdict {
			continue
		}
		if current, seen := latest[reviewer]; !seen || review.CreatedAt.After(current.CreatedAt) || (review.CreatedAt.Equal(current.CreatedAt) && review.ID > current.ID) {
			latest[reviewer] = review
		}
	}
	if len(latest) == 0 {
		return result, nil
	}
	// Only threads Metronome acts on may cover a blocker, or an untrusted comment could suppress it.
	threads, err := countedThreads(activity, settings, sl, canWrite)
	if err != nil {
		return nil, err
	}
	// A thread answered and left open stands where it would be had it been resolved.
	settled := map[string]bool{}
	for _, thread := range threads {
		answered, err := answeredOpen(thread, sl.ReviewAnswered, settings, activity.Viewer, func(comment Comment) (bool, error) {
			if thread.Resolved {
				// Same later-comment rule as collectReviewEntries: only pushback that would reopen
				// the thread on GitHub unsettles a reopen-eligible resolved thread.
				return threadPushback(comment, settings, sl, owner, activity, canWrite)
			}
			return Counted(comment, settings, sl, activity, canWrite)
		})
		if err != nil {
			return nil, err
		}
		settled[thread.ID] = settledResolved(thread, settings, activity.Viewer) || answered || reopenCapped(sl, settings, thread, activity.Viewer)
	}
	for _, review := range latest {
		// A no-code-change answer posted after the verdict resolves the thread without moving
		// the head, so the verdict still lists the finding it answered.
		covers := func(thread Thread) bool {
			return !settled[thread.ID] || answeredSince(thread, activity, sl, review.CreatedAt)
		}
		blockers, _ := parseVerdictBlockers(review.Body)
		unmatched := slices.DeleteFunc(blockers, func(b verdictBlocker) bool { return blockerOnThread(b, threads, covers) })
		if len(unmatched) > 0 {
			result[review.ID] = verdictFeedback{Review: review, Unmatched: unmatched}
		}
	}
	return result, nil
}

func (v verdictFeedback) startsRework() bool {
	return slices.ContainsFunc(v.Unmatched, verdictBlocker.startsRework)
}

func (v verdictFeedback) lowBlockers() []verdictBlocker {
	return slices.DeleteFunc(slices.Clone(v.Unmatched), verdictBlocker.startsRework)
}
