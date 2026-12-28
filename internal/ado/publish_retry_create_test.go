package ado

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
)

type createRejector struct {
	m       *mirrorServer
	reject  bool
	perform bool
}

func (c *createRejector) az() AZ {
	return AZ{Run: func(ctx context.Context, args ...string) ([]byte, error) {
		if c.reject && slices.Contains(args, "workitems") && slices.Contains(args, "POST") {
			if c.perform {
				if _, err := c.m.run(ctx, args...); err != nil {
					return nil, err
				}
			} else {
				c.m.posts++
			}
			return nil, azReason("Bad Request")
		}
		return c.m.run(ctx, args...)
	}}
}

func retryRecord(seq int64, slice int) flow.Transition {
	r := mirrorRecord(seq, slice, flow.TransitionSliceCreateRetried)
	r.SliceCreatedSeq = int64(slice)
	return r
}

func rejectedMirror(t *testing.T, slices int, perform bool) (*createRejector, PublishOptions) {
	t.Helper()
	m, o := newMirrorServer(t), mirrorOptions(t)
	c := &createRejector{m: m, reject: true, perform: perform}
	var records []flow.Transition
	for i := 1; i <= slices; i++ {
		records = append(records, mirrorRecord(int64(i), i, "slice_created"))
	}
	if _, notes, err := publishRound(t, c.az(), o, mirrorInput(records...)); err != nil {
		t.Fatal(err, notes)
	}
	s := mirrorState(t, o)
	for i := 1; i <= slices; i++ {
		if !hasMirrorIssue(s, workFor(records[i-1]).key(), "create_failed") || len(s.Pending) != 0 {
			t.Fatal("create was not rejected terminally", s)
		}
	}
	return c, o
}

func TestRetryCreateRequeuesTerminalCreateAsFreshCreate(t *testing.T) {
	c, o := rejectedMirror(t, 1, false)
	key := workFor(mirrorRecord(1, 1, "slice_created")).key()
	before := mirrorState(t, o)
	c.reject = false
	_, notes, err := publishRound(t, c.az(), o, mirrorInput(retryRecord(2, 1)))
	if err != nil || !strings.Contains(notes, "create retried after create_failed") {
		t.Fatal(err, notes)
	}
	s := mirrorState(t, o)
	if c.m.posts != 2 || s.Slices[key].ID == 0 || hasMirrorIssue(s, key, "create_failed") || len(s.Pending) != 0 || s.Slices[key].Failures != 0 || s.Slices[key].Since != 0 {
		t.Fatal(c.m.posts, s)
	}
	if !slices.Equal(s.Completed, []string{transitionKey(retryRecord(2, 1))}) && s.Seq != 2 {
		t.Fatal(s.Seq, s.Completed)
	}
	if len(s.Items) != len(before.Items) {
		t.Fatal("mirroring state was discarded", s.Items, before.Items)
	}
	if _, notes, err := publishRound(t, c.az(), o, mirrorInput(retryRecord(2, 1))); err != nil || c.m.posts != 2 {
		t.Fatal("replayed transition created again", err, notes, c.m.posts)
	}
}

func TestRetryCreateBindsChildFoundByMarker(t *testing.T) {
	c, o := rejectedMirror(t, 1, true)
	key := workFor(mirrorRecord(1, 1, "slice_created")).key()
	c.reject = false
	if _, notes, err := publishRound(t, c.az(), o, mirrorInput(retryRecord(2, 1))); err != nil {
		t.Fatal(err, notes)
	}
	s := mirrorState(t, o)
	if c.m.posts != 1 || s.Slices[key].ID == 0 || hasMirrorIssue(s, key, "create_failed") {
		t.Fatal("marker match was not bound", c.m.posts, s)
	}
}

func TestRetryCreateRejectedAgainStaysTerminal(t *testing.T) {
	c, o := rejectedMirror(t, 1, false)
	key := workFor(mirrorRecord(1, 1, "slice_created")).key()
	if _, notes, err := publishRound(t, c.az(), o, mirrorInput(retryRecord(2, 1))); err != nil {
		t.Fatal(err, notes)
	}
	for i := 0; i < 3; i++ {
		if _, notes, err := publishRound(t, c.az(), o, ""); err != nil {
			t.Fatal(err, notes)
		}
	}
	s := mirrorState(t, o)
	if c.m.posts != 2 || !hasMirrorIssue(s, key, "create_failed") || len(s.Pending) != 0 {
		t.Fatal("rejected retry was retried automatically", c.m.posts, s)
	}
}

func TestRetryCreateRefusesEveryOtherState(t *testing.T) {
	r := retryRecord(9, 1)
	w := workFor(r)
	key := w.Ref + "/" + w.SliceID + "/g1"
	for _, test := range []struct {
		name  string
		setup func(*publishState)
		edit  func(*flow.Transition)
		want  string
	}{
		{"pending", func(s *publishState) { s.Pending[key] = w }, nil, "pending"},
		{"bound", func(s *publishState) { b := w; b.ID = 5; s.Slices[key] = b }, nil, "bound"},
		{"held", func(s *publishState) { s.Pending[key] = w; s.createHoldIssue(w, "create_config", nil) }, nil, "held"},
		{"create_ambiguous", func(s *publishState) { s.Ambiguous[key] = w; s.issue(w, "create_ambiguous", nil) }, nil, "create_ambiguous"},
		{"retired", func(s *publishState) { x := w; x.Retire = true; s.Pending[key] = x }, nil, "retired"},
		{"superseded", func(s *publishState) { s.issue(w, "create_failed", nil) }, func(r *flow.Transition) { r.Superseded = true }, "superseded"},
		{"untracked", func(*publishState) {}, nil, "not rejected"},
		{"other code", func(s *publishState) { s.issue(w, "create_failed", nil) }, func(r *flow.Transition) { r.RetryCode = "create_config" }, "terminal create_failed, not the named create_config"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var s publishState
			s.initMirror(mirrorOptions(t))
			test.setup(&s)
			rec := r
			if test.edit != nil {
				test.edit(&rec)
			}
			p := &slicePublisher{state: s}
			refusal, code := p.retryRefusal(workFor(rec), rec)
			if !strings.Contains(refusal, test.want) || code != "" {
				t.Fatalf("refusal %q code %q", refusal, code)
			}
		})
	}
	var s publishState
	s.initMirror(mirrorOptions(t))
	for _, code := range []string{"create_failed", "create_config", "retry_exhausted"} {
		s.clearIssue(key, "")
		s.issue(w, code, nil)
		p := &slicePublisher{state: s}
		if refusal, got := p.retryRefusal(w, r); refusal != "" || got != code {
			t.Fatal(code, refusal, got)
		}
	}
}

func TestRetryCreateRefusalLeavesStateUntouched(t *testing.T) {
	m, o := newMirrorServer(t), mirrorOptions(t)
	runMirror(t, m, o, mirrorRecord(1, 1, "slice_created"))
	before := mirrorState(t, o)
	_, notes, err := publishRound(t, m.az(), o, mirrorInput(retryRecord(2, 1)))
	if err != nil || !strings.Contains(notes, "create retry refused: slice is bound") || m.posts != 1 {
		t.Fatal(err, notes, m.posts)
	}
	after := mirrorState(t, o)
	if len(after.Slices) != len(before.Slices) || after.Slices[workFor(retryRecord(2, 1)).key()].ID != before.Slices[workFor(retryRecord(2, 1)).key()].ID {
		t.Fatal(after)
	}
}

func TestRetryCreateBulkRequeuesNamedCodeOnly(t *testing.T) {
	c, o := rejectedMirror(t, 2, false)
	c.reject = false
	first, second := retryRecord(3, 1), retryRecord(3, 2)
	first.RetryBulk, first.RetryCode = true, "create_failed"
	second.RetryBulk, second.RetryCode = true, "create_config"
	_, notes, err := publishRound(t, c.az(), o, mirrorInput(first, second))
	if err != nil {
		t.Fatal(err, notes)
	}
	s := mirrorState(t, o)
	for _, want := range []string{
		"create retry for create_failed: re-queued 1 [I3.1]; refused 0 []",
		"create retry for create_config: re-queued 0 []; refused 1 [I3.2: terminal create_failed, not the named create_config]",
	} {
		if !strings.Contains(notes, want) {
			t.Fatal("bulk report missing or mislabelled:", want, notes)
		}
	}
	if got := s.Slices[workFor(first).key()].RetriedFrom; got != "create_failed" {
		t.Fatal("publisher did not record the terminal code it acted on", got)
	}
	if s.Slices[workFor(first).key()].ID == 0 || !hasMirrorIssue(s, workFor(second).key(), "create_failed") || c.m.posts != 3 {
		t.Fatal(c.m.posts, s)
	}
}

func TestRetryCreateKeepsCreateRoute404HoldAndRecordsActedCode(t *testing.T) {
	c, o := rejectedMirror(t, 1, false)
	key := workFor(mirrorRecord(1, 1, "slice_created")).key()
	c.reject = false
	c.m.hold = 404
	// The record carries no operator hint: the code the publisher acted on must still be recorded.
	s := runMirror(t, c.m, o, retryRecord(2, 1))
	if hasMirrorIssue(s, key, "create_failed") || s.rejectedCreate(workFor(retryRecord(2, 1))) {
		t.Fatal("rejected-create issue survived an accepted retry", s.MetronomeHealth)
	}
	if !s.MetronomeHealth.HasPending || len(s.Pending) != 1 || !hasMirrorIssue(s, key, "create_config") {
		t.Fatal("the re-queued create did not hit the shared create-route hold", s)
	}
	if issue, ok := createConfigIssue(s, key); !ok || !issue.CreateHold {
		t.Fatal("a 404 on the retried create must be a hold, not a terminal rejection", issue, ok)
	}
	if got := s.Pending[key].RetriedFrom; got != "create_failed" {
		t.Fatal("publisher did not record the terminal code it acted on", got)
	}
	r := retryRecord(3, 1)
	r.RetryCode = "create_failed"
	p := &slicePublisher{state: s}
	if refusal, _ := p.retryRefusal(workFor(r), r); !strings.Contains(refusal, "held") {
		t.Fatal("a held create must not accept another retry", refusal)
	}
}

func TestRetryCreateBulkReportSurvivesErrorMidBatch(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("chmod-based state write failure is not enforced for root")
	}
	c, o := rejectedMirror(t, 2, false)
	c.reject = false
	first, second := retryRecord(3, 1), retryRecord(4, 2)
	first.RetryBulk, first.RetryCode = true, "create_failed"
	second.RetryBulk, second.RetryCode = true, "create_failed"
	az := c.az()
	run := az.Run
	dir := filepath.Dir(o.StateFile)
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	az.Run = func(ctx context.Context, args ...string) ([]byte, error) {
		out, err := run(ctx, args...)
		if slices.Contains(args, "workitems") && slices.Contains(args, "POST") {
			// The state commit after the first re-queued slice cannot be written, so the round stops with an error.
			_ = os.Chmod(dir, 0o500)
		}
		return out, err
	}
	_, notes, err := publishRound(t, az, o, mirrorInput(first, second))
	if err == nil {
		t.Fatal("the batch was expected to stop early", notes)
	}
	if !strings.Contains(notes, "create retry for create_failed: re-queued") {
		t.Fatal("bulk report lost when the round stopped early", notes)
	}
}

func childRelationURLs(m *mirrorServer, id int) []string {
	var urls []string
	for _, raw := range m.items[id]["relations"].([]any) {
		switch rel := raw.(type) {
		case map[string]any:
			urls = append(urls, fmt.Sprint(rel["url"]))
		case map[string]string:
			urls = append(urls, rel["url"])
		}
	}
	return urls
}

func TestRetryCreateAppliesCurrentStateAndPRLink(t *testing.T) {
	for _, test := range []struct {
		name    string
		perform bool
		posts   int
	}{{"created", false, 2}, {"bound by marker", true, 1}} {
		t.Run(test.name, func(t *testing.T) {
			m, o := newMirrorServer(t), mirrorOptions(t)
			o.TypeMapping["Task"]["submitted"] = "Doing"
			c := &createRejector{m: m, reject: true, perform: test.perform}
			if _, notes, err := publishRound(t, c.az(), o, mirrorInput(mirrorRecord(1, 1, "slice_created"))); err != nil {
				t.Fatal(err, notes)
			}
			pr := &flow.TransitionPR{Repo: "acme/app", Number: 7, Head: "abc"}
			submitted := mirrorRecord(2, 1, "submitted")
			submitted.PR = pr
			if _, notes, err := publishRound(t, c.az(), o, mirrorInput(submitted)); err != nil {
				t.Fatal(err, notes)
			}
			c.reject = false
			retry := retryRecord(3, 1)
			retry.SliceState, retry.PR = "submitted", pr
			if _, notes, err := publishRound(t, c.az(), o, mirrorInput(retry)); err != nil {
				t.Fatal(err, notes)
			}
			s := mirrorState(t, o)
			key := workFor(retry).key()
			id := s.Slices[key].ID
			if id == 0 || c.m.posts != test.posts || len(s.Pending) != 0 {
				t.Fatal("retry did not bind a child", c.m.posts, s)
			}
			fields := m.items[id]["fields"].(map[string]any)
			if fields["System.State"] != "Doing" || fields["System.Title"] != "Slice 1" {
				t.Fatal("child does not carry the slice's current state and title", fields)
			}
			if !slices.Contains(childRelationURLs(m, id), "https://github.com/acme/app/pull/7") {
				t.Fatal("child lacks the slice's PR link", m.items[id]["relations"])
			}
		})
	}
}

func scopeFoldRejection(t *testing.T, o PublishOptions, w sliceWork, drop bool) {
	t.Helper()
	s := mirrorState(t, o)
	s.clearIssue(w.key(), "create_failed")
	h := s.MetronomeHealth
	if !drop {
		if h.Omitted == nil {
			h.Omitted = map[string]omittedIssue{}
		}
		h.Omitted[rejectionScope(w, "create_failed")] = omittedIssue{Code: "create_failed", Ref: w.Ref, Adopted: w.Adopted, Count: 1}
	}
	h.IssuesOverflow++
	if err := savePublishState(o.StateFile, s); err != nil {
		t.Fatal(err)
	}
	if got := mirrorState(t, o); hasMirrorIssue(got, w.key(), "create_failed") || got.MetronomeHealth.IssuesOverflow != 1 {
		t.Fatal("fixture did not fold the rejection out of the issue table", got.MetronomeHealth)
	}
}

func TestRetryCreateFindsRejectionOmitFoldsIntoScope(t *testing.T) {
	w := workFor(retryRecord(9, 1))
	var s publishState
	s.initMirror(mirrorOptions(t))
	s.MetronomeHealth.Omitted = map[string]omittedIssue{}
	for i := 0; i < 256; i++ {
		s.MetronomeHealth.Omitted[fmt.Sprintf("identity-%d/create_failed", i)] = omittedIssue{Code: "create_failed", Ref: "AB#13"}
	}
	s.omit(mirrorIssue{Key: w.key(), Code: "create_failed", Ref: w.Ref, Adopted: w.Adopted})
	if _, ok := s.MetronomeHealth.Omitted[rejectionScope(w, "create_failed")]; !ok {
		t.Fatal("omit did not fold the rejection under the ref scope", s.MetronomeHealth.Omitted)
	}
	// The folded entry is shared with every sibling of the ref and adopted seq, so it alone does not accept a retry.
	p := &slicePublisher{state: s}
	if refusal, code := p.retryRefusal(w, retryRecord(9, 1)); !strings.HasPrefix(refusal, "folded: its only terminal create_failed record") || code != "" {
		t.Fatal(refusal, code)
	}
}

func TestRetryCreateRefusesScopeFoldedRejection(t *testing.T) {
	c, o := rejectedMirror(t, 1, false)
	w := workFor(mirrorRecord(1, 1, "slice_created"))
	scopeFoldRejection(t, o, w, false)
	c.reject = false
	_, notes, err := publishRound(t, c.az(), o, mirrorInput(retryRecord(2, 1)))
	if err != nil || !strings.Contains(notes, "create retry refused: slice is folded: its only terminal create_failed record is the ref-scoped entry") ||
		!strings.Contains(notes, "reset the publisher's mirror") {
		t.Fatal(err, notes)
	}
	s := mirrorState(t, o)
	if c.m.posts != 1 || s.Slices[w.key()].ID != 0 || len(s.Pending) != 0 {
		t.Fatal("a scope-folded record alone re-queued a create", c.m.posts, s)
	}
	if i, ok := s.MetronomeHealth.Omitted[rejectionScope(w, "create_failed")]; !ok || i.Count != 1 || s.MetronomeHealth.IssuesOverflow != 1 {
		t.Fatal("refused retry spent the scope-folded rejection", s.MetronomeHealth)
	}
}

// One slice's rejection is folded into the ref-scoped entry; its sibling was never rejected and has no record at all.
// Neither the single nor the bulk form may create a child for the sibling or spend the folded record, and the
// rejected slice keeps its record and is refused as folded, not as never rejected.
func TestRetryCreateScopeFoldedRejectionDoesNotAcceptUnrejectedSibling(t *testing.T) {
	c, o := rejectedMirror(t, 2, false)
	rejected, sibling := workFor(mirrorRecord(1, 1, "slice_created")), workFor(mirrorRecord(2, 2, "slice_created"))
	if rejectionScope(rejected, "create_failed") != rejectionScope(sibling, "create_failed") {
		t.Fatal("fixture slices do not share a rejection scope")
	}
	s := mirrorState(t, o)
	s.clearIssue(sibling.key(), "")
	if err := savePublishState(o.StateFile, s); err != nil {
		t.Fatal(err)
	}
	scopeFoldRejection(t, o, rejected, false)
	c.reject = false
	unchanged := func(t *testing.T) {
		t.Helper()
		s := mirrorState(t, o)
		if c.m.posts != 2 || len(s.Slices) != 0 || len(s.Pending) != 0 {
			t.Fatal("a scope-folded record re-queued a create", c.m.posts, s.Slices, s.Pending)
		}
		if i, ok := s.MetronomeHealth.Omitted[rejectionScope(rejected, "create_failed")]; !ok || i.Count != 1 || s.MetronomeHealth.IssuesOverflow != 1 {
			t.Fatal("the folded record was spent", s.MetronomeHealth)
		}
	}
	_, notes, err := publishRound(t, c.az(), o, mirrorInput(retryRecord(3, 2)))
	if err != nil || !strings.Contains(notes, "slice I3.2: create retry refused: slice is folded: its only terminal create_failed record") {
		t.Fatal("never-rejected sibling was not refused", err, notes)
	}
	unchanged(t)
	_, notes, err = publishRound(t, c.az(), o, mirrorInput(retryRecord(4, 1)))
	if err != nil || !strings.Contains(notes, "slice I3.1: create retry refused: slice is folded") || strings.Contains(notes, "not rejected") {
		t.Fatal("rejected slice lost its record or was misreported", err, notes)
	}
	unchanged(t)
	first, second := retryRecord(5, 1), retryRecord(5, 2)
	first.RetryBulk, first.RetryCode = true, "create_failed"
	second.RetryBulk, second.RetryCode = true, "create_failed"
	_, notes, err = publishRound(t, c.az(), o, mirrorInput(first, second))
	if err != nil || !strings.Contains(notes, "create retry for create_failed: re-queued 0 []; refused 2 [I3.1: folded: its only terminal create_failed record") ||
		!strings.Contains(notes, "; I3.2: folded: its only terminal create_failed record") {
		t.Fatal("bulk form accepted a scope-folded record", err, notes)
	}
	unchanged(t)
}

func TestRetryCreateScopeFoldedStillRefusesPendingWork(t *testing.T) {
	_, o := rejectedMirror(t, 1, false)
	w := workFor(mirrorRecord(1, 1, "slice_created"))
	scopeFoldRejection(t, o, w, false)
	s := mirrorState(t, o)
	s.initMirror(o)
	s.Pending[w.key()] = w
	p := &slicePublisher{state: s}
	if refusal, code := p.retryRefusal(w, retryRecord(2, 1)); refusal != "pending" || code != "" {
		t.Fatal(refusal, code)
	}
}

func TestRetryCreateRefusesCompactedAwayRejection(t *testing.T) {
	c, o := rejectedMirror(t, 1, false)
	w := workFor(mirrorRecord(1, 1, "slice_created"))
	scopeFoldRejection(t, o, w, true)
	c.reject = false
	_, notes, err := publishRound(t, c.az(), o, mirrorInput(retryRecord(2, 1)))
	if err != nil || !strings.Contains(notes, "create retry refused: slice is unrecorded: its terminal create record was compacted away") ||
		!strings.Contains(notes, "metronome slice retry-creates") || !strings.Contains(notes, "reset the publisher's mirror") {
		t.Fatal(err, notes)
	}
	if strings.Contains(notes, "no terminal create is recorded") || c.m.posts != 1 {
		t.Fatal("compacted-away refusal misreported or created", notes, c.m.posts)
	}
	bulk := retryRecord(3, 1)
	bulk.RetryBulk, bulk.RetryCode = true, "create_failed"
	_, notes, err = publishRound(t, c.az(), o, mirrorInput(bulk))
	if err != nil || !strings.Contains(notes, "create retry for create_failed: re-queued 0 []; refused 1 [I3.1: unrecorded: its terminal create record was compacted away") ||
		!strings.Contains(notes, "reset the publisher's mirror") {
		t.Fatal("bulk form must refuse a compacted-away record too", err, notes)
	}
	if s := mirrorState(t, o); c.m.posts != 1 || s.Slices[w.key()].ID != 0 {
		t.Fatal("bulk form created a slice with no recorded rejection", c.m.posts, s)
	}
	if _, ok := mirrorState(t, o).Pending[w.key()]; ok {
		t.Fatal("bulk form queued a slice with no recorded rejection")
	}
}

func TestRetryCreateOwnRecordLeavesSiblingScopeFoldedRejection(t *testing.T) {
	for _, own := range []string{"inline", "per-slice"} {
		t.Run(own, func(t *testing.T) {
			c, o := rejectedMirror(t, 2, false)
			a, b := workFor(mirrorRecord(1, 1, "slice_created")), workFor(mirrorRecord(2, 2, "slice_created"))
			// B's rejection is folded into the scope it shares with A; A keeps a record of its own.
			scopeFoldRejection(t, o, b, false)
			if own == "per-slice" {
				s := mirrorState(t, o)
				s.clearIssue(a.key(), "create_failed")
				s.MetronomeHealth.Omitted[issueDigest(a.key())+"/create_failed"] = omittedIssue{Code: "create_failed", Ref: a.Ref, Adopted: a.Adopted, Count: 1}
				s.MetronomeHealth.IssuesOverflow++
				if err := savePublishState(o.StateFile, s); err != nil {
					t.Fatal(err)
				}
			}
			if rejectionScope(a, "create_failed") != rejectionScope(b, "create_failed") {
				t.Fatal("fixture slices do not share a rejection scope")
			}
			c.reject = false
			if _, notes, err := publishRound(t, c.az(), o, mirrorInput(retryRecord(3, 1))); err != nil || !strings.Contains(notes, "slice I3.1: create retried after create_failed") {
				t.Fatal(err, notes)
			}
			s := mirrorState(t, o)
			if s.Slices[a.key()].ID == 0 {
				t.Fatal("A's retry did not bind a child", s)
			}
			if i, ok := s.MetronomeHealth.Omitted[rejectionScope(b, "create_failed")]; !ok || i.Count != 1 {
				t.Fatal("A's retry consumed B's scope-folded rejection", s.MetronomeHealth)
			}
			// Only B's folded record is still counted as overflow: A's per-slice record, if any, went with A's retry.
			if got := s.MetronomeHealth.IssuesOverflow; got != 1 {
				t.Fatal("A's retry lowered the overflow count for B's record", got)
			}
			// B's only record is the shared scope entry, which cannot show it was B's: B is refused as folded,
			// not as never rejected, and the record stays.
			if _, notes, err := publishRound(t, c.az(), o, mirrorInput(retryRecord(4, 2))); err != nil || !strings.Contains(notes, "slice I3.2: create retry refused: slice is folded") {
				t.Fatal("B's scope-folded-only retry was not refused as folded", err, notes)
			}
			s = mirrorState(t, o)
			if s.Slices[b.key()].ID != 0 || s.MetronomeHealth.IssuesOverflow != 1 {
				t.Fatal(s.Slices[b.key()], s.MetronomeHealth)
			}
			if i, ok := s.MetronomeHealth.Omitted[rejectionScope(b, "create_failed")]; !ok || i.Count != 1 {
				t.Fatal("B's refused retry spent its scope-folded rejection", s.MetronomeHealth)
			}
		})
	}
}

func TestRetryCreateAppliesStateOfAContinuouslyMirroredChild(t *testing.T) {
	inReview := []string{"claimed", "submitted", "pr_open", "in_review"}
	merged := []string{"claimed", "submitted", "pr_open", "in_review", "approved", "merged"}
	stalledRework := []string{"claimed", "submitted", "pr_open", "in_review", "rework"}
	reworkMapping := map[string]string{"claimed": "Doing", "rework": "Rework", "stalled": "Blocked"}
	for _, test := range []struct {
		name    string
		mapping map[string]string
		state   string
		passed  []string
		want    string
	}{
		{"in review with only claimed mapped", map[string]string{"claimed": "Doing"}, "in_review", inReview, "Doing"},
		{"no passed transition mapped keeps the creation state", map[string]string{"merged": "Done"}, "in_review", inReview, "New"},
		{"merged with merged mapped", map[string]string{"claimed": "Doing", "approved": "Review", "merged": "Done"}, "merged", merged, "Done"},
		{"latest mapped wins", map[string]string{"claimed": "Doing", "in_review": "Review", "merged": "Done"}, "approved", merged[:5], "Review"},
		{"stalled for rework never re-claimed", reworkMapping, "rework", stalledRework, "Rework"},
		{"rework re-claimed then stalled", reworkMapping, "rework", append(slices.Clone(stalledRework), "claimed", "stalled"), "Blocked"},
	} {
		states := map[string]any{}
		for _, bind := range []struct {
			name    string
			perform bool
			posts   int
		}{{"created", false, 2}, {"bound by marker", true, 1}} {
			t.Run(test.name+"/"+bind.name, func(t *testing.T) {
				m, o := newMirrorServer(t), mirrorOptions(t)
				o.TypeMapping["Task"] = test.mapping
				c := &createRejector{m: m, reject: true, perform: bind.perform}
				if _, notes, err := publishRound(t, c.az(), o, mirrorInput(mirrorRecord(1, 1, "slice_created"))); err != nil {
					t.Fatal(err, notes)
				}
				c.reject = false
				retry := retryRecord(2, 1)
				retry.SliceState, retry.SlicePassed = test.state, test.passed
				if _, notes, err := publishRound(t, c.az(), o, mirrorInput(retry)); err != nil {
					t.Fatal(err, notes)
				}
				s := mirrorState(t, o)
				id := s.Slices[workFor(retry).key()].ID
				if id == 0 || c.m.posts != bind.posts || len(s.Pending) != 0 {
					t.Fatal("retry did not bind a child", c.m.posts, s)
				}
				got := m.items[id]["fields"].(map[string]any)["System.State"]
				if got != test.want {
					t.Fatalf("child state = %v, want %v", got, test.want)
				}
				states[bind.name] = got
			})
		}
		if states["created"] != states["bound by marker"] {
			t.Fatalf("%s: created child holds %v, bound child holds %v", test.name, states["created"], states["bound by marker"])
		}
	}
}
