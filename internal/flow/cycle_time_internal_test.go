package flow

import (
	"bufio"
	"bytes"
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestCycleTimeOverlapCountsOnceUnderTheHigherCause(t *testing.T) {
	statuses := map[string]SliceStatus{CyclePhaseWaitingForMerge: SliceApproved, CyclePhaseWaitingForReviewer: SliceInReview}
	tracks := []string{CyclePhaseReworkRun, CyclePhaseRerun, CyclePhaseFixingBaseConflicts, CyclePhaseFixingReviewFeedback, CyclePhaseWaitingOnCI}
	type pair struct{ higher, lower string }
	var pairs []pair
	for _, hold := range []string{CyclePhaseHeld, CyclePhaseUnread} {
		for _, lower := range append(append([]string(nil), tracks...), CyclePhaseWaitingForMerge, CyclePhaseWaitingForReviewer) {
			pairs = append(pairs, pair{hold, lower})
		}
	}
	for _, higher := range tracks {
		pairs = append(pairs, pair{higher, CyclePhaseWaitingForMerge}, pair{higher, CyclePhaseWaitingForReviewer})
	}
	for _, p := range pairs {
		t.Run(p.higher+" over "+p.lower, func(t *testing.T) {
			t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
			at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }
			c := &CycleTime{OpenedAt: t0, PhaseSince: t0, Phase: CyclePhaseWaitingOnCI, track: CyclePhaseWaitingOnCI}
			status := SlicePROpen
			if st, ok := statuses[p.lower]; ok {
				status = st
				c.move(CyclePhaseWaiting)
			} else {
				c.move(p.lower)
			}
			c.settle(status, at(0))
			if c.Phase != p.lower {
				t.Fatalf("lower cause not running: %+v", c)
			}
			if p.higher == CyclePhaseHeld || p.higher == CyclePhaseUnread {
				c.hold(p.higher)
			} else {
				c.move(p.higher)
			}
			c.settle(status, at(10))
			if c.Phase != p.higher {
				t.Fatalf("%s must take precedence over %s: %+v", p.higher, p.lower, c)
			}
			if _, ok := statuses[p.lower]; !ok && (p.higher == CyclePhaseHeld || p.higher == CyclePhaseUnread) {
				c.resume(&Slice{})
			} else {
				c.move(CyclePhaseWaiting)
			}
			c.settle(status, at(20))
			if c.Phase != p.lower {
				t.Fatalf("the lower cause must resume once the higher one ends: %+v", c)
			}
			c.finish(SliceMerged, at(30))
			if c.spans[p.lower] != 20*time.Second || c.spans[p.higher] != 10*time.Second || len(c.spans) != 2 {
				t.Fatalf("the overlapped span must be counted once, under %s: %v", p.higher, c.spans)
			}
			if p.higher == CyclePhaseUnread {
				if c.Split != nil || c.Excluded == nil {
					t.Fatalf("an unread report must exclude the PR: %+v", c)
				}
				return
			}
			s := c.Split
			if s == nil || s.TotalSeconds != 30 || s.OtherSeconds+s.WaitingOnCISeconds+s.FixingFailedChecks.Seconds+s.FixingBaseConflictsSeconds+
				s.FixingReviewFeedbackSeconds+s.WaitingForMergeSeconds+s.WaitingForReviewerSeconds != 30 {
				t.Fatalf("split does not add up: %+v", s)
			}
		})
	}
}

func TestCycleTimeHasExactlyOneOpenToMergeMeasurement(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var splitTypes, splitFields, cycleFields []string
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			spec, ok := n.(*ast.TypeSpec)
			if !ok {
				return true
			}
			st, ok := spec.Type.(*ast.StructType)
			if !ok {
				return true
			}
			for _, field := range st.Fields.List {
				if field.Tag != nil && strings.Contains(field.Tag.Value, `json:"waiting_on_ci_seconds`) {
					splitTypes = append(splitTypes, spec.Name.Name)
				}
				typ := field.Type
				if star, ok := typ.(*ast.StarExpr); ok {
					typ = star.X
				}
				ident, ok := typ.(*ast.Ident)
				if !ok {
					continue
				}
				for _, fieldName := range field.Names {
					switch ident.Name {
					case "CycleSplit":
						splitFields = append(splitFields, spec.Name.Name+"."+fieldName.Name)
					case "CycleTime":
						cycleFields = append(cycleFields, spec.Name.Name+"."+fieldName.Name)
					}
				}
			}
			return true
		})
	}
	if !reflect.DeepEqual(splitTypes, []string{"CycleSplit"}) || !reflect.DeepEqual(splitFields, []string{"CycleTime.Split"}) ||
		!reflect.DeepEqual(cycleFields, []string{"Slice.CycleTime", "Slice.cycle"}) {
		t.Fatalf("want one open-to-merge measurement: split types %v, split fields %v, cycle fields %v", splitTypes, splitFields, cycleFields)
	}
}

func TestCycleTimeMeasuresPreChangeLogsWhichReplayUnchanged(t *testing.T) {
	logs, err := filepath.Glob("testdata/*.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	measured := 0
	for _, log := range logs {
		golden := strings.TrimSuffix(log, ".jsonl") + ".golden.json"
		want, err := os.ReadFile(golden)
		if err != nil {
			continue
		}
		t.Run(filepath.Base(log), func(t *testing.T) {
			file, err := os.Open(log)
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			state := NewState()
			scanner := bufio.NewScanner(file)
			scanner.Buffer(make([]byte, 0, 1<<20), 1<<20)
			for scanner.Scan() {
				var event Event
				if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
					t.Fatal(err)
				}
				if err := state.Apply(event); err != nil {
					t.Fatal(err)
				}
			}
			if err := scanner.Err(); err != nil {
				t.Fatal(err)
			}
			var replayed any = state
			if bytes.HasPrefix(want, []byte("{\n  \"state\":")) {
				replayed = struct {
					State      *State                     `json:"state"`
					Publishers map[string]PublisherCursor `json:"publisher_cursors"`
				}{state, state.Publishers}
			}
			got, err := json.MarshalIndent(replayed, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(append(got, '\n'), want) {
				t.Fatalf("old log replayed to a different state")
			}
			for id, sl := range state.Slices {
				view := state.SliceView(id)
				if sl.Status != SliceMerged || sl.PR == nil {
					if view.CycleTime != nil && (view.CycleTime.Split != nil || view.CycleTime.Counts != nil) {
						t.Fatalf("unmerged slice %s measured: %+v", id, view.CycleTime)
					}
					continue
				}
				c := view.CycleTime
				switch {
				case c == nil:
					t.Fatalf("merged slice %s neither measured nor excluded", id)
				case c.Split != nil:
					measured++
					s := c.Split
					if total := int64(c.MergedAt.Sub(c.OpenedAt) / time.Second); s.TotalSeconds != total ||
						s.WaitingOnCISeconds+s.FixingFailedChecks.Seconds+s.FixingReviewFeedbackSeconds+s.FixingBaseConflictsSeconds+
							s.WaitingForReviewerSeconds+s.WaitingForMergeSeconds+s.OtherSeconds != total {
						t.Fatalf("merged slice %s split does not add up: %+v", id, *s)
					}
					if n := c.Counts; n == nil || n.ReviewRounds < 0 || n.BaseConflicts < 0 || n.ReviewRoundsWithCommit < 0 ||
						n.ReviewRoundsReplyOnly < 0 || n.ReviewRoundsWithCommit+n.ReviewRoundsReplyOnly > n.ReviewRounds {
						t.Fatalf("merged slice %s counts = %+v", id, c.Counts)
					}
				case c.Excluded == nil || c.Excluded.Event == "":
					t.Fatalf("merged slice %s excluded without naming the event: %+v", id, c)
				}
			}
		})
	}
	if measured == 0 {
		t.Fatal("no pre-change log measured a merged PR")
	}
}

func TestCycleTimeCountsRequestsWithinOneRoundAndConflictsAtOneHeadOnce(t *testing.T) {
	c := &CycleTime{head: "sha-1"}
	c.countRework(ResumeChangesRequested, "sha-1")
	c.countRework(ResumeReviewCommand, "sha-1")
	c.closeRound(true)
	c.head = "sha-2"
	c.closeRound(false)
	c.countRework(ResumeReviewTriage, "sha-2")
	c.closeRound(false)
	c.countRework(ResumeChecksFailed, "sha-2")
	c.baseConflict("sha-2")
	c.countRework(ResumeBranchUpdateFailed, "sha-2")
	c.countRework(ResumeBehindBase, "")
	c.countRework(ResumeConflictsWithBase, "sha-3")
	want := CycleCounts{ReviewRounds: 2, ReviewRoundsWithCommit: 1, ReviewRoundsReplyOnly: 1, BaseConflicts: 2}
	if c.counts != want {
		t.Fatalf("counts = %+v, want %+v", c.counts, want)
	}
}
