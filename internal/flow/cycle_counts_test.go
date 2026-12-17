package flow_test

import (
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

type countsPR struct {
	*harness
	id   string
	head int
}

func newCountsPR(t *testing.T) *countsPR {
	t.Helper()
	h := newHarness(t, func(cfg *flow.Config) { cfg.Lease = time.Hour })
	h.backlog(1)
	h.approvedItem("I1", 1)
	p := &countsPR{harness: h, id: h.claim("runner").SliceID, head: 1}
	h.ok(h.eng.Submit(ctx(), "runner", "", h.slice(p.id).RunID, "metronome/"+p.id))
	h.ok(h.eng.PROpened(ctx(), "github", "", p.id, "acme/app", 10, p.sha()))
	h.clock.advance(time.Minute)
	p.backToReview()
	return p
}

func (p *countsPR) sha() string { return fmt.Sprintf("sha-%d", p.head) }

func (p *countsPR) backToReview() {
	p.t.Helper()
	p.ok(p.eng.ChecksCompletedWith(ctx(), "github", "", p.id, p.sha(), true, true))
	p.ok(p.eng.ReadyForReview(ctx(), "github", "", p.id))
	p.clock.advance(time.Minute)
}

func (p *countsPR) push() {
	p.t.Helper()
	p.head++
	p.ok(p.eng.PROpened(ctx(), "github", "", p.id, "acme/app", 10, p.sha()))
	p.clock.advance(time.Minute)
}

func (p *countsPR) runPushes(newCommit bool) {
	p.t.Helper()
	run := p.claim("fixer")
	p.clock.advance(time.Minute)
	p.ok(p.eng.Submit(ctx(), "fixer", "", run.RunID, "metronome/"+p.id))
	if newCommit {
		p.push()
		return
	}
	p.ok(p.eng.PROpened(ctx(), "github", "", p.id, "acme/app", 10, p.sha()))
	p.clock.advance(time.Minute)
}

func (p *countsPR) changesRequested() {
	p.t.Helper()
	p.ok(p.eng.PRChangesRequested(ctx(), "github", "", p.id, "rev"))
	p.clock.advance(time.Minute)
}

func (p *countsPR) reviewRework(trigger string) {
	p.t.Helper()
	comments := []flow.ReviewComment{{Kind: "thread", ID: "c" + p.sha(), URL: "https://example.com/acme/app/pull/10"}}
	p.ok(p.eng.ReviewRework(ctx(), "github", "", p.id, p.sha(), trigger, "rev", comments))
	p.clock.advance(time.Minute)
}

func (p *countsPR) roundWithCommit() {
	p.t.Helper()
	p.changesRequested()
	p.runPushes(true)
	p.backToReview()
}

func (p *countsPR) roundReplyOnly() {
	p.t.Helper()
	p.reviewRework("triage")
	p.runPushes(false)
	p.backToReview()
}

func (p *countsPR) conflictFixed() {
	p.t.Helper()
	p.ok(p.eng.PRRework(ctx(), "github", "", p.id, p.sha(), flow.ResumeConflictsWithBase, "", flow.ReworkOutcome{}))
	p.clock.advance(time.Minute)
	p.runPushes(true)
	p.backToReview()
}

func (p *countsPR) approve() {
	p.t.Helper()
	if p.slice(p.id).Status != flow.SliceApproved {
		p.ok(p.eng.PRApproved(ctx(), "github", "", p.id, p.sha(), "rev"))
		p.clock.advance(time.Minute)
	}
}

func (p *countsPR) branchUpdated() {
	p.t.Helper()
	p.approve()
	p.ok(p.eng.BranchUpdateRequested(ctx(), "github", "", p.id, p.sha(), "", 0))
	p.clock.advance(time.Minute)
	p.push()
	p.ok(p.eng.ChecksCompletedWith(ctx(), "github", "", p.id, p.sha(), true, true))
	p.clock.advance(time.Minute)
	if p.slice(p.id).Status == flow.SlicePROpen {
		p.ok(p.eng.ReadyForReview(ctx(), "github", "", p.id))
		p.clock.advance(time.Minute)
	}
}

func (p *countsPR) mergeApproved() *flow.CycleTime {
	p.t.Helper()
	p.approve()
	return p.merge(p.id)
}

func TestCycleTimeCountsReviewRoundsAndBaseConflicts(t *testing.T) {
	for _, tc := range []struct {
		name  string
		steps func(p *countsPR)
		want  flow.CycleCounts
	}{
		{"none", func(p *countsPR) {}, flow.CycleCounts{}},
		{"one review round with a commit", (*countsPR).roundWithCommit,
			flow.CycleCounts{ReviewRounds: 1, ReviewRoundsWithCommit: 1}},
		{"one review round closed with only a reply", (*countsPR).roundReplyOnly,
			flow.CycleCounts{ReviewRounds: 1, ReviewRoundsReplyOnly: 1}},
		{"several review rounds of both kinds", func(p *countsPR) {
			p.roundWithCommit()
			p.roundReplyOnly()
			p.roundWithCommit()
			p.roundReplyOnly()
			p.roundReplyOnly()
		}, flow.CycleCounts{ReviewRounds: 5, ReviewRoundsWithCommit: 2, ReviewRoundsReplyOnly: 3}},
		{"review rounds from a fix command and review comments", func(p *countsPR) {
			p.reviewRework("command")
			p.runPushes(true)
			p.backToReview()
			p.reviewRework("comments")
			p.runPushes(false)
			p.backToReview()
		}, flow.CycleCounts{ReviewRounds: 2, ReviewRoundsWithCommit: 1, ReviewRoundsReplyOnly: 1}},
		{"one base conflict", (*countsPR).conflictFixed, flow.CycleCounts{BaseConflicts: 1}},
		{"one branch update", (*countsPR).branchUpdated, flow.CycleCounts{BaseConflicts: 1}},
		{"several base conflicts", func(p *countsPR) {
			p.conflictFixed()
			p.branchUpdated()
			p.ok(p.eng.PRRework(ctx(), "github", "", p.id, p.sha(), flow.ResumeBehindBase, "", flow.ReworkOutcome{}))
			p.runPushes(true)
			p.backToReview()
		}, flow.CycleCounts{BaseConflicts: 3}},
		{"a failed branch update and its rework are one base conflict", func(p *countsPR) {
			p.approve()
			p.ok(p.eng.BranchUpdateRequested(ctx(), "github", "", p.id, p.sha(), "", 1))
			p.clock.advance(time.Minute)
			p.ok(p.eng.PRRework(ctx(), "github", "", p.id, p.sha(), flow.ResumeBranchUpdateFailed, "", flow.ReworkOutcome{Attempt: 1}))
			p.runPushes(true)
			p.backToReview()
		}, flow.CycleCounts{BaseConflicts: 1}},
		{"base conflicts are not review rounds", func(p *countsPR) {
			p.roundWithCommit()
			p.conflictFixed()
			p.roundReplyOnly()
			p.branchUpdated()
		}, flow.CycleCounts{ReviewRounds: 2, ReviewRoundsWithCommit: 1, ReviewRoundsReplyOnly: 1, BaseConflicts: 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newCountsPR(t)
			tc.steps(p)
			if c := sliceCycle(t, p.eng, p.id); c == nil || c.Counts != nil {
				t.Fatalf("an unmerged PR must report no counts: %+v", c)
			}
			c := p.mergeApproved()
			wantSplitAddsUp(t, c)
			if c.Counts == nil || *c.Counts != tc.want {
				t.Fatalf("counts = %+v, want %+v", c.Counts, tc.want)
			}
			p.clock.advance(48 * time.Hour)
			if got := sliceCycle(t, p.eng, p.id); !reflect.DeepEqual(got, c) {
				t.Fatalf("time after the merge changed the counts: %+v, want %+v", got, c)
			}
			if got := sliceCycle(t, p.reload(), p.id); !reflect.DeepEqual(got, c) {
				t.Fatalf("replay derived different counts: %+v, want %+v", got.Counts, c.Counts)
			}
		})
	}
}

func TestCycleTimeCountsOnlyMergedMeasuredPRs(t *testing.T) {
	p := newCountsPR(t)
	p.roundWithCommit()
	p.ok(p.eng.ChecksReportIncomplete(ctx(), "github", "", flow.ChecksIncompleteRequest{SliceID: p.id, HeadSHA: p.sha(), Detail: "base result unreadable"}))
	p.clock.advance(time.Minute)
	p.ok(p.eng.ChecksReportComplete(ctx(), "github", "", p.id, p.sha(), "complete report read"))
	p.clock.advance(time.Minute)
	if c := p.mergeApproved(); c == nil || c.Excluded == nil || c.Counts != nil {
		t.Fatalf("an excluded PR must report no counts: %+v", c)
	}
}
