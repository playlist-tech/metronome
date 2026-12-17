package github

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// The fixture's closingIssuesReferences items follow gh's --json export: id, number, url and repository{id, name, owner{id, login}}.
const closingIssuesPRList = `[{"number":7,"headRefOid":"aaa","state":"OPEN","updatedAt":"2026-11-26T09:00:00Z","reviews":[],"statusCheckRollup":[],
  "closingIssuesReferences":[
    {"id":"I_1","number":12,"url":"https://github.com/acme/app/issues/12","repository":{"id":"R_1","name":"app","owner":{"id":"O_1","login":"acme"}}},
    {"id":"I_2","number":3,"url":"https://github.com/acme/lib/issues/3","repository":{"id":"R_2","name":"lib","owner":{"id":"O_1","login":"acme"}}},
    {"id":"I_3","number":0,"url":"","repository":{"id":"","name":"","owner":{"id":"","login":""}}}
  ]}]`

func TestGHReadsThePRsClosingIssueReferencesIntoTheSnapshot(t *testing.T) {
	var got []string
	g := GH{Run: func(_ context.Context, args ...string) ([]byte, error) {
		got = args
		return []byte(closingIssuesPRList), nil
	}}
	snap, err := g.PRForBranch(t.Context(), "acme/app", "metronome/I1.1")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(strings.Split(got[len(got)-1], ","), "closingIssuesReferences") {
		t.Fatalf("gh %v does not ask for closingIssuesReferences", got)
	}
	if want := []string{"acme/app#12", "acme/lib#3"}; !slices.Equal(snap.ClosingIssues, want) {
		t.Fatalf("closing issues = %v, want %v", snap.ClosingIssues, want)
	}
}

func TestAPRWithoutClosingIssueReferencesHasNoneOnTheSnapshot(t *testing.T) {
	snap, err := ParsePRList("acme/app", []byte(`[{"number":7,"headRefOid":"aaa","state":"OPEN","closingIssuesReferences":[]}]`))
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.ClosingIssues) != 0 {
		t.Fatalf("closing issues = %v", snap.ClosingIssues)
	}
}
