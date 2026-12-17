package flow

import (
	"sort"
	"time"
)

const (
	BlockerSlice = "slice"
	BlockerItem  = "item"

	BlockerActionable = "actionable"
	BlockerCycle      = "cycle"
	BlockerMissing    = "missing"
)

// SliceBlocker is the end of a waiting slice's wait chain: the first node in it that is not itself waiting.
type SliceBlocker struct {
	SliceID    string    `json:"slice_id"`
	Kind       string    `json:"kind"`
	ID         string    `json:"id"`
	Ref        string    `json:"ref,omitempty"`
	ItemID     string    `json:"item_id,omitempty"`
	Title      string    `json:"title,omitempty"`
	Status     string    `json:"status,omitempty"`
	Owner      string    `json:"owner,omitempty"`
	WaitingFor string    `json:"waiting_for"`
	LastMoved  time.Time `json:"last_moved,omitzero"`
	Behind     int       `json:"behind"`
	Chain      []string  `json:"chain"`
	End        string    `json:"end"`
}

type statusMark struct {
	Status string
	At     time.Time
}

type waitNode struct {
	kind, id, ref string
}

func (n waitNode) key() string { return n.kind + " " + n.id }

func (s *State) markMoves(at time.Time) {
	for id, it := range s.Items {
		markMove(s.itemMoves, id, string(it.Status), at)
	}
	for id, sl := range s.Slices {
		markMove(s.sliceMoves, id, string(sl.Status), at)
	}
	for id := range s.itemMoves {
		if s.Items[id] == nil {
			delete(s.itemMoves, id)
		}
	}
	for id := range s.sliceMoves {
		if s.Slices[id] == nil {
			delete(s.sliceMoves, id)
		}
	}
}

func markMove(marks map[string]statusMark, id, status string, at time.Time) {
	if marks[id].Status != status {
		marks[id] = statusMark{Status: status, At: at}
	}
}

func (s *State) waitEdges(n waitNode) ([]waitNode, bool) {
	switch n.kind {
	case BlockerSlice:
		sl := s.Slices[n.id]
		if sl == nil {
			return nil, false
		}
		if sl.Status != SliceQueued && sl.Status != SliceStalled {
			return nil, true
		}
		var edges []waitNode
		for _, id := range sl.After {
			dep := s.Slices[id]
			if dep != nil && dep.Status == SliceMerged && !dep.ReleasePending {
				continue
			}
			edges = append(edges, waitNode{kind: BlockerSlice, id: id})
		}
		for _, dep := range s.ItemDependencies(sl.ID) {
			if dep.Waiting {
				edges = append(edges, waitNode{kind: BlockerItem, id: dep.ItemID, ref: dep.Ref})
			}
		}
		return edges, true
	case BlockerItem:
		if s.Items[n.id] == nil {
			return nil, false
		}
		var edges []waitNode
		for _, dep := range s.ItemDependenciesOf(n.id) {
			if dep.Waiting {
				edges = append(edges, waitNode{kind: BlockerItem, id: dep.ItemID, ref: dep.Ref})
			}
		}
		return edges, true
	}
	return nil, false
}

// SliceBlockerOf follows a waiting slice's first unmet dependency, slice to slice and item to item, until it reaches
// a node that is not waiting, a node Metronome does not hold, or a node already on the chain. It returns false for a
// slice that is not waiting on a dependency. Behind is left for SliceBlockers to count.
func (s *State) SliceBlockerOf(sliceID string) (SliceBlocker, bool) {
	start := waitNode{kind: BlockerSlice, id: sliceID}
	edges, known := s.waitEdges(start)
	if !known || len(edges) == 0 {
		return SliceBlocker{}, false
	}
	seen := map[string]bool{start.key(): true}
	b := SliceBlocker{SliceID: sliceID, Chain: []string{}}
	for {
		next := edges[0]
		b.Chain = append(b.Chain, next.id)
		if seen[next.key()] {
			b.Kind, b.ID, b.Ref, b.End = next.kind, next.id, next.ref, BlockerCycle
			b.WaitingFor = "dependencies that wait on each other in a cycle"
			return b, true
		}
		seen[next.key()] = true
		edges, known = s.waitEdges(next)
		if !known {
			b.Kind, b.ID, b.Ref, b.End = next.kind, next.id, next.ref, BlockerMissing
			b.WaitingFor = "a dependency Metronome does not hold"
			return b, true
		}
		if len(edges) == 0 {
			s.describeBlocker(&b, next)
			return b, true
		}
	}
}

func (s *State) describeBlocker(b *SliceBlocker, n waitNode) {
	b.Kind, b.ID, b.Ref, b.End = n.kind, n.id, n.ref, BlockerActionable
	if n.kind == BlockerSlice {
		sl := s.Slices[n.id]
		it := s.Items[sl.ItemID]
		b.ItemID, b.Ref, b.Title, b.Status = it.ID, it.Ref, sl.Title, string(sl.Status)
		b.Owner = it.Owner
		if b.Owner == "" {
			b.Owner = it.Approver
		}
		b.WaitingFor = s.sliceWaitingFor(sl)
		b.LastMoved = s.sliceStages[sl.ID].At
		if b.LastMoved.IsZero() {
			b.LastMoved = s.sliceMoves[sl.ID].At
		}
		return
	}
	it := s.Items[n.id]
	b.ItemID, b.Ref, b.Title, b.Status, b.Owner = it.ID, it.Ref, it.Title, string(it.Status), it.Owner
	b.WaitingFor = itemWaitingFor(it)
	b.LastMoved = s.itemStages[it.ID].At
	if b.LastMoved.IsZero() {
		b.LastMoved = s.itemMoves[it.ID].At
	}
}

func (s *State) sliceWaitingFor(sl *Slice) string {
	switch sl.Status {
	case SliceMerged:
		if sl.ReleasePending {
			return "release"
		}
	case SliceDropped:
		return "a person to decide; the prerequisite was dropped"
	case SliceQueued, SliceStalled:
		if sl.AmendHold {
			return "a plan amend"
		}
		if held := s.blockMessage(sl, false); held != "" {
			return "its hold to clear (" + held + ")"
		}
		if sl.Status == SliceStalled {
			return "a runner to resume it"
		}
		return "a runner to claim it"
	case SliceRunning:
		return "its run to finish"
	case SliceFlagged:
		return "an ask to be answered"
	case SliceSubmitted:
		return "its PR to open"
	case SlicePROpen, SliceInReview:
		return "review"
	case SliceApproved:
		return "merge"
	}
	return string(sl.Status)
}

func itemWaitingFor(it *Item) string {
	switch it.Status {
	case ItemReady:
		return "someone to start it"
	case ItemShelved:
		return "its claim by " + it.ClaimedBy + " in the source to end"
	case ItemRefining:
		return "refining to finish"
	case ItemPlanning:
		return "a plan"
	case ItemExecuting:
		return "its slices"
	case ItemAwaitingRelease, ItemReleasing:
		return "release"
	case ItemDeploying:
		return "deploy"
	}
	return string(it.Status)
}

// SliceBlockers resolves the blocker of every waiting slice in the workstream, ordered by item then slice. Behind counts
// the distinct slices in the workstream whose chain ends at the same node.
func (s *State) SliceBlockers(workstream string) []SliceBlocker {
	var out []SliceBlocker
	behind := map[string]int{}
	for id, sl := range s.Slices {
		if sl.Workstream != workstream {
			continue
		}
		if b, ok := s.SliceBlockerOf(id); ok {
			out = append(out, b)
			behind[b.End+" "+b.Kind+" "+b.ID]++
		}
	}
	for i := range out {
		out[i].Behind = behind[out[i].End+" "+out[i].Kind+" "+out[i].ID]
	}
	sort.Slice(out, func(i, j int) bool {
		left, right := s.Slices[out[i].SliceID], s.Slices[out[j].SliceID]
		if left.ItemID != right.ItemID {
			return flagIDLess(left.ItemID, right.ItemID)
		}
		return left.Seq < right.Seq
	})
	return out
}
