package github

import (
	"context"
	"fmt"
	"strings"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
)

func (p Poller) noteEarlyClose(ctx context.Context, sl flow.Slice, snap *Snapshot, res *PollResult) {
	if snap == nil || snap.State != PROpen || len(snap.ClosingIssues) == 0 {
		return
	}
	board, err := p.roundBoard(ctx, res)
	if err != nil {
		return
	}
	if note := earlyCloseNote(sl, snap, board); note != "" {
		res.Notes = append(res.Notes, note)
	}
}

func earlyCloseNote(sl flow.Slice, snap *Snapshot, board api.Board) string {
	var it flow.Item
	found := false
	for _, item := range board.Items {
		if item.ID == sl.ItemID {
			it, found = item, true
			break
		}
	}
	if !found {
		return ""
	}
	source := api.SourceIssue(sl, board.Slices, it)
	if source == nil || source.LastOpen || !closesIssue(snap.ClosingIssues, it.Ref) {
		return ""
	}
	status := make(map[string]flow.SliceStatus, len(board.Slices))
	for _, sibling := range board.Slices {
		status[sibling.ID] = sibling.Status
	}
	var unfinished []string
	for _, id := range it.Slices {
		if id == sl.ID {
			continue
		}
		if state, ok := status[id]; !ok || (state != flow.SliceMerged && state != flow.SliceDropped) {
			unfinished = append(unfinished, id)
		}
	}
	if len(unfinished) == 0 {
		return ""
	}
	return fmt.Sprintf("%s: PR %s would close %s on merge while sibling slices %s are unfinished; its description should say \"Part of %s\"",
		sl.ID, FormatPRRef(snap.Repo, snap.Number), it.Ref, strings.Join(unfinished, ", "), it.Ref)
}

func closesIssue(closing []string, ref string) bool {
	for _, issue := range closing {
		if strings.EqualFold(issue, ref) {
			return true
		}
	}
	return false
}
