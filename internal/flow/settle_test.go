package flow_test

import (
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
)

func TestSettle(t *testing.T) {
	for _, test := range []struct {
		name   string
		in     flow.SettleInput
		want   string
		detail string
	}{
		{"push held while a required check is running", flow.SettleInput{Read: true, Pending: []string{"build"}, Failing: []string{"lint"}}, flow.SettleWait, "build"},
		{"running checks and no failure wait", flow.SettleInput{Read: true, Pending: []string{"build"}}, flow.SettleWait, "build"},
		{"terminal set proceeds", flow.SettleInput{Read: true, Failing: []string{"lint"}}, flow.SettleProceed, ""},
		{"every failure known to be the code's proceeds while others run", flow.SettleInput{Read: true, Pending: []string{"build"}, Failing: []string{"lint"}, CodeFailing: []string{"lint"}}, flow.SettleProceed, ""},
		{"one failure not known to be the code's waits", flow.SettleInput{Read: true, Pending: []string{"build"}, Failing: []string{"lint", "unit"}, CodeFailing: []string{"lint"}}, flow.SettleWait, "build"},
		{"unreadable required set holds", flow.SettleInput{Read: false, Failing: []string{"lint"}, CodeFailing: []string{"lint"}}, flow.SettleUnread, "could not be read"},
		{"base-red hold is never pushed past", flow.SettleInput{Read: true, Failing: []string{"lint"}, CodeFailing: []string{"lint"}, BaseHold: true}, flow.SettleWait, "base-branch"},
	} {
		t.Run(test.name, func(t *testing.T) {
			verdict, detail := flow.Settle(test.in)
			if verdict != test.want || !strings.Contains(detail, test.detail) {
				t.Fatal(verdict, detail)
			}
		})
	}
}
