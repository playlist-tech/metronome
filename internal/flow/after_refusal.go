package flow

import (
	"regexp"
	"strings"
)

const afterItemsForm = "after_items accepts only an item's reference as shown on the board, e.g. owner/repo#123"

var (
	prNumberPattern = regexp.MustCompile(`^#?([1-9][0-9]*)$`)
	prURLPattern    = regexp.MustCompile(`^https?://[^/]+/([A-Za-z0-9-]+/[A-Za-z0-9_.-]+)/pull/([1-9][0-9]*)/?(?:[?#].*)?$`)
)

func afterItemRefusal(itemRef, entry string, s *State) error {
	workstream := ""
	if proposing := s.itemByRef(itemRef); proposing != nil {
		workstream = proposing.Workstream
	}
	notInWorkstream := fail(CodeInvalid, "item %s lists after %s, which is not in this workstream", itemRef, entry)
	if target := s.itemByRef(entry); target != nil {
		return notInWorkstream
	}
	if s.recordsPR(entry) {
		return fail(CodeInvalid, "item %s lists after %s, which is a pull request; %s", itemRef, entry, afterItemsForm)
	}
	if slice := s.Slices[entry]; slice != nil {
		if owner := s.Items[slice.ItemID]; owner != nil {
			return afterOwnerRefusal(itemRef, entry, "a slice ID", owner, workstream, notInWorkstream)
		}
	}
	if owner := s.Items[entry]; owner != nil {
		return afterOwnerRefusal(itemRef, entry, "an item ID", owner, workstream, notInWorkstream)
	}
	return fail(CodeInvalid, "item %s lists after %s, which is not a reference to any item Metronome holds; %s", itemRef, entry, afterItemsForm)
}

func afterOwnerRefusal(itemRef, entry, kind string, owner *Item, workstream string, notInWorkstream error) error {
	switch {
	case owner.Workstream != workstream:
		return notInWorkstream
	case owner.Ref == itemRef:
		return fail(CodeInvalid, "item %s lists after %s, which is %s of this item; %s", itemRef, entry, kind, afterItemsForm)
	}
	return fail(CodeInvalid, "item %s lists after %s, which is %s, not an item reference; %s. Use %s for the item it belongs to", itemRef, entry, kind, afterItemsForm, owner.Ref)
}

func (s *State) recordsPR(entry string) bool {
	var wantKey, wantNumber string
	switch {
	case prPattern.MatchString(entry):
		wantKey = strings.ToLower(entry)
	case prURLPattern.MatchString(entry):
		match := prURLPattern.FindStringSubmatch(entry)
		wantKey = strings.ToLower(match[1] + "#" + match[2])
	case prNumberPattern.MatchString(entry):
		wantNumber = prNumberPattern.FindStringSubmatch(entry)[1]
	default:
		return false
	}
	matches := func(key string) bool {
		key = strings.ToLower(key)
		if wantKey != "" {
			return key == wantKey
		}
		_, number, _ := strings.Cut(key, "#")
		return number == wantNumber
	}
	for key := range s.prRegistry {
		if matches(key) {
			return true
		}
	}
	for _, slice := range s.Slices {
		if slice.PR != nil && matches(prKey(slice.PR.Repo, slice.PR.Number)) {
			return true
		}
		for _, ref := range slice.SourcePRs {
			if matches(ref) {
				return true
			}
		}
	}
	for _, item := range s.Items {
		for _, ref := range item.PRs {
			if matches(ref) {
				return true
			}
		}
	}
	return false
}
