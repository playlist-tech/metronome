package flow

import (
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// AdvisoryRecommendation is the current recommendation for an open ask as it is displayed while the ask's
// workstream sets recommendation.mode to show. Text is the advisory line every display surface uses.
type AdvisoryRecommendation struct {
	ID           string   `json:"id"`
	Choice       string   `json:"choice,omitempty"`
	Answer       string   `json:"answer,omitempty"`
	Abstain      bool     `json:"abstain,omitempty"`
	MissingFacts []string `json:"missing_facts,omitempty"`
	Reason       string   `json:"reason"`
	Advisor      string   `json:"advisor"`
	RunRef       string   `json:"run_ref,omitempty"`
	Text         string   `json:"text"`
}

// ShownRecommendation returns the advisory recommendation to display on an open ask, or nil when the ask's
// workstream does not set recommendation.mode to show or the ask has no current recommendation. Like
// CurrentRecommendation, it judges the ask at the read's time (readNow).
func (s *State) ShownRecommendation(f *Flag) *AdvisoryRecommendation {
	return s.shownRecommendation(f, s.readNow())
}

// shownRecommendation is ShownRecommendation judged at now.
func (s *State) shownRecommendation(f *Flag, now time.Time) *AdvisoryRecommendation {
	if f == nil || f.Closed {
		return nil
	}
	workstream, _ := s.waitSubject(f.Subject)
	ws := s.Workstreams[workstream]
	if ws == nil || ws.RecommendationSettings().Mode != RecommendationShow {
		return nil
	}
	rec := s.currentRecommendation(f, now)
	if rec == nil {
		return nil
	}
	shown := &AdvisoryRecommendation{
		ID: rec.ID, Choice: rec.Choice, Answer: rec.Answer, Abstain: rec.Abstain, MissingFacts: slices.Clone(rec.MissingFacts),
		Reason: rec.Reason, Advisor: rec.Advisor, RunRef: rec.RunRef,
	}
	shown.Text = shown.advisoryText()
	return shown
}

func (r AdvisoryRecommendation) advisoryText() string {
	source := r.Advisor
	if r.RunRef != "" {
		source += ", run " + r.RunRef
	}
	if r.Abstain {
		text := fmt.Sprintf("Advisory abstention from %s (not a decision): no recommendation. Reason: %s", source, r.Reason)
		if len(r.MissingFacts) > 0 {
			text += sentenceEnd(r.Reason) + " Missing facts: " + strings.Join(r.MissingFacts, "; ")
		}
		return text
	}
	suggestion := fmt.Sprintf("choose %q", r.Choice)
	if r.Choice == "" {
		suggestion = fmt.Sprintf("answer %q", r.Answer)
	}
	text := fmt.Sprintf("Advisory recommendation from %s (not a decision): %s. Reason: %s", source, suggestion, r.Reason)
	if len(r.MissingFacts) > 0 {
		text += sentenceEnd(r.Reason) + " Missing facts: " + strings.Join(r.MissingFacts, "; ")
	}
	return text
}

// sentenceEnd returns the period that closes text before another sentence follows it, or nothing when text,
// ignoring trailing spaces, already ends in terminal punctuation.
func sentenceEnd(text string) string {
	last, _ := utf8.DecodeLastRuneInString(strings.TrimRight(text, " "))
	switch last {
	case '.', '!', '?', '…':
		return ""
	}
	return "."
}
