package flow

import (
	"slices"
	"strings"
)

const (
	SettleProceed = "proceed"
	SettleWait    = "wait"
	SettleUnread  = "unread"
)

// SettleInput is the provider's report of the required checks at a PR head, read before a rework or branch-update push.
// Read is false when the required set could not be read, so Pending and Failing mean nothing. CodeFailing names the
// failing checks already known to need a code change, such as one that failed again after its re-run or one that
// cannot be re-run. BaseHold is true while base-branch results hold re-runs and rework for the failing checks.
type SettleInput struct {
	Read        bool
	Pending     []string
	Failing     []string
	CodeFailing []string
	BaseHold    bool
}

// Settle decides whether a rework or branch-update push may start. A push restarts CI and cancels required checks that
// are still running, so it waits until the required set is terminal, unless at least one required check has failed
// and every failure is already known to need a code change. An unreadable required set and a base-red hold never let
// a push start. It returns SettleProceed, SettleWait or SettleUnread, and the reason for the last two.
func Settle(in SettleInput) (string, string) {
	switch {
	case !in.Read:
		return SettleUnread, "required checks could not be read, so whether they are terminal is unknown"
	case in.BaseHold:
		return SettleWait, "base-branch results hold re-runs and rework for the failing required checks"
	case len(in.Pending) == 0:
		return SettleProceed, ""
	case len(in.Failing) > 0 && allIn(in.Failing, in.CodeFailing):
		return SettleProceed, ""
	}
	pending := slices.Clone(in.Pending)
	slices.Sort(pending)
	return SettleWait, "required checks are still running (" + strings.Join(slices.Compact(pending), ", ") + "); a push would cancel them"
}

func allIn(set, of []string) bool {
	for _, item := range set {
		if !slices.Contains(of, item) {
			return false
		}
	}
	return true
}
