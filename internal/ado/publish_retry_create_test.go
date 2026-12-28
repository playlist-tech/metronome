package ado

import (
	"context"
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
