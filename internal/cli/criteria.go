package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
)

func criteriaSubject(id string) flow.Subject {
	kind := flow.SubjectItem
	if strings.Contains(id, ".") {
		kind = flow.SubjectSlice
	}
	return flow.Subject{Kind: kind, ID: id}
}

func (a *app) criteria(ctx context.Context, args []string) error {
	if len(args) > 0 && args[0] == "evidence" {
		return a.criteriaEvidence(ctx, args[1:])
	}
	if len(args) == 0 || args[0] != "revise" {
		return usagef("usage: criteria revise SLICE|ITEM --revision N --reason TEXT [--criterion TEXT | --file FILE]\n       criteria evidence ITEM (--criterion TEXT | --number N) --evidence TEXT --source test|ci|builder|reviewer")
	}
	fs := newFlags("criteria revise")
	revision := fs.Int64("revision", 0, "")
	reason := fs.String("reason", "", "")
	file := fs.String("file", "", "")
	var criteria []string
	fs.Func("criterion", "", func(s string) error { criteria = append(criteria, s); return nil })
	if err := parse(fs, args[1:], 1); err != nil {
		return err
	}
	specified, fromFlags := false, false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "revision" {
			specified = true
		}
		if f.Name == "criterion" {
			fromFlags = true
		}
	})
	if !specified {
		return usagef("--revision is required (initial revision is 0)")
	}
	if *file != "" {
		if fromFlags {
			return usagef("--criterion and --file are mutually exclusive")
		}
		data, err := os.ReadFile(*file)
		if err != nil {
			return err
		}
		criteria, err = parseCriteriaFile(data)
		if err != nil {
			return err
		}
	}
	req := flow.ReviseCriteriaRequest{Target: criteriaSubject(fs.Arg(0)), Revision: revision, Reason: *reason, Criteria: criteria}
	if err := flow.ValidateCriteriaRevision(req); err != nil {
		return err
	}
	return a.post(ctx, "/v1/criteria/revise", req)
}

func (a *app) criteriaEvidence(ctx context.Context, args []string) error {
	fs := newFlags("criteria evidence")
	criterion := fs.String("criterion", "", "")
	number := fs.Int("number", 0, "")
	evidence := fs.String("evidence", "", "")
	source := fs.String("source", "", "")
	if err := parse(fs, args, 1); err != nil {
		return err
	}
	if (*criterion == "") == (*number == 0) {
		return usagef("give exactly one of --criterion TEXT or --number N")
	}
	req := flow.CriterionEvidenceRequest{ItemID: fs.Arg(0), Criterion: *criterion, Evidence: *evidence, Source: *source}
	if *number != 0 {
		var board api.Board
		if err := a.client.Get(ctx, "/v1/board", &board); err != nil {
			return err
		}
		it := boardItem(board, req.ItemID)
		if it == nil {
			return fmt.Errorf("unknown item %q", req.ItemID)
		}
		if *number < 1 || *number > len(it.Criteria) {
			return usagef("item %s has %d criteria; --number must be 1 to %d", it.ID, len(it.Criteria), len(it.Criteria))
		}
		req.Criterion = it.Criteria[*number-1]
	}
	return a.post(ctx, "/v1/criteria/evidence", req)
}

func parseCriteriaFile(data []byte) ([]string, error) {
	if !utf8.Valid(data) {
		return nil, usagef("criteria file must contain valid UTF-8")
	}
	text := strings.TrimSpace(string(data))
	var criteria []string
	if strings.HasPrefix(text, "[") {
		if err := json.Unmarshal(data, &criteria); err != nil {
			return nil, err
		}
		return criteria, nil
	}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		line = strings.TrimPrefix(line, "- ")
		if line != "" {
			criteria = append(criteria, line)
		}
	}
	return criteria, nil
}

func (a *app) status(ctx context.Context, args []string) error {
	fs := newFlags("status")
	asJSON := fs.Bool("json", false, "")
	if err := parse(fs, args, 1); err != nil {
		return err
	}
	var board api.Board
	if err := a.client.Get(ctx, "/v1/board", &board); err != nil {
		return err
	}
	id := fs.Arg(0)
	var target any
	if sl := inboxSlice(board, id); sl != nil {
		target = sl
	} else if it := boardItem(board, id); it != nil {
		target = it
	} else {
		return fmt.Errorf("unknown item or slice %q", id)
	}
	var history []flow.Event
	var after int64
	for {
		var events []flow.Event
		if err := a.client.Get(ctx, fmt.Sprintf("/v1/events?after=%d", after), &events); err != nil {
			return err
		}
		if len(events) == 0 {
			break
		}
		for _, ev := range events {
			var p struct {
				Target  flow.Subject `json:"target"`
				ItemID  string       `json:"item_id"`
				SliceID string       `json:"slice_id"`
			}
			if json.Unmarshal(ev.Data, &p) == nil && (p.Target.ID == id || p.ItemID == id || p.SliceID == id) {
				history = append(history, ev)
			}
		}
		next := events[len(events)-1].Seq
		if next <= after {
			break
		}
		after = next
	}
	var itemSlices []flow.Slice
	if _, ok := target.(*flow.Item); ok {
		for _, sl := range board.Slices {
			if sl.ItemID == id {
				itemSlices = append(itemSlices, sl)
			}
		}
	}
	var held *statusPlanHold
	if it, ok := target.(*flow.Item); ok {
		held = planHoldStatus(board, *it, a.now())
	}
	output := struct {
		Target   any             `json:"target"`
		Events   []flow.Event    `json:"events"`
		Slices   []flow.Slice    `json:"slices,omitempty"`
		PlanHold *statusPlanHold `json:"plan_hold,omitempty"`
	}{target, history, itemSlices, held}
	if *asJSON {
		return json.NewEncoder(a.out).Encode(output)
	}

	var text strings.Builder
	writeHistory := func(m flow.CriteriaMetadata) {
		writeCriteriaMetadata(&text, m)
		fmt.Fprintln(&text, "criteria history:")
		if len(m.CriteriaHistory) == 0 {
			fmt.Fprintln(&text, "  none")
		}
		for _, h := range m.CriteriaHistory {
			fmt.Fprintf(&text, "  revision %d -> %d (%s, %s): %q -> %q; %s\n", h.PreviousRevision, h.Revision, h.Origin, sourceMetadata(h.Actor), h.PreviousCriteria, h.Criteria, sourceMetadata(h.Reason))
		}
	}
	writeSync := func(sl flow.Slice) {
		if sl.ReviewHold != nil {
			fmt.Fprintln(&text, a.redact(reviewHoldLine(sl.ID, sl.ReviewHold, reviewHoldCommand(board, sl.Workstream))))
		}
		if f := sl.PromotionFailure; f != nil {
			fmt.Fprintln(&text, a.redact(fmt.Sprintf("%s: draft promotion failing since %s: %s (%s#%d)", sl.ID, f.Since.UTC().Format(time.RFC3339), f.Reason, f.Repo, f.Number)))
		}
		if sl.MergeAsk != nil {
			fmt.Fprintf(&text, "merge ask %s: raised revision %d, current %d; out of date: %t\n", sl.MergeAsk.ID, sl.MergeAsk.CriteriaRevision, sl.MergeAsk.CurrentCriteriaRevision, sl.MergeAsk.CriteriaOutOfDate)
		}
		fmt.Fprintf(&text, "PR body synced revision: %d\npending PR sync:", sl.CriteriaPRBodySyncedRev)
		if len(sl.PendingCriteriaSync) == 0 {
			fmt.Fprintln(&text, " none")
		} else {
			fmt.Fprintln(&text)
			for _, p := range sl.PendingCriteriaSync {
				fmt.Fprintf(&text, "  revision %d on %s#%d\n", p.Revision, p.Repo, p.Number)
			}
		}
	}
	switch value := target.(type) {
	case *flow.Slice:
		fmt.Fprintf(&text, "%s: %s\n%s\n", value.ID, value.Status, sourceMetadata(value.Title))
		for _, c := range value.Criteria {
			fmt.Fprintf(&text, "  - %s\n", cleanSourceText(c))
		}
		writeHistory(value.CriteriaMetadata)
		writeSync(*value)
	case *flow.Item:
		fmt.Fprintf(&text, "%s: %s\n%s\n", value.ID, value.Status, sourceMetadata(value.Title))
		if value.FeatureFlag != nil {
			fmt.Fprintf(&text, "feature_flag: %s\n", sourceMetadata(featureFlagText(*value.FeatureFlag)))
		}
		if held != nil {
			writePlanHold(&text, value.ID, *held)
		}
		for _, c := range value.Criteria {
			fmt.Fprintf(&text, "  - %s\n", cleanSourceText(c))
			writeCriterionRef(&text, value.CriteriaRefs, c)
			writeEvidence(&text, value.CriteriaEvidence, c)
		}
		writeHistory(value.CriteriaMetadata)
		writeDecisionOutcomes(&text, value.DecisionOutcomes)
		var retired []string
		for id := range value.RetiredCriteria {
			retired = append(retired, id)
		}
		for _, sl := range itemSlices {
			fmt.Fprintf(&text, "slice %s: %s\n", sl.ID, sl.Status)
			for _, c := range sl.Criteria {
				fmt.Fprintf(&text, "  - %s\n", cleanSourceText(c))
			}
			writeHistory(sl.CriteriaMetadata)
			writeSync(sl)
		}
		sort.Strings(retired)
		for _, id := range retired {
			fmt.Fprintf(&text, "withdrawn slice %s\n", id)
			writeHistory(value.RetiredCriteria[id].CriteriaMetadata)
		}
	}
	_, err := fmt.Fprint(a.out, text.String())
	return err
}

func writeDecisionOutcomes(text *strings.Builder, outcomes []flow.DecisionOutcome) {
	if len(outcomes) == 0 {
		fmt.Fprintln(text, "decision outcomes:\n  none recorded")
		return
	}
	api.WriteDecisionOutcomesText(text, outcomes)
}

func writeCriterionRef(text *strings.Builder, refs []flow.CriterionRef, criterion string) {
	for _, ref := range refs {
		if ref.Criterion != criterion {
			continue
		}
		switch ref.Status {
		case flow.CriterionRefSatisfied:
			fmt.Fprintf(text, "    reference: satisfied (%s done)\n", sourceMetadata(ref.ItemID))
		case flow.CriterionRefUnknown:
			fmt.Fprintf(text, "    reference: waiting for %s, unknown (%s)\n", sourceMetadata(ref.Ref), sourceMetadata(ref.Reason))
		default:
			fmt.Fprintf(text, "    reference: waiting for %s (%s %s)\n", sourceMetadata(ref.Ref), sourceMetadata(ref.ItemID), sourceMetadata(ref.Reason))
		}
		return
	}
}

func writeEvidence(text *strings.Builder, evidence []flow.CriterionEvidence, criterion string) {
	for _, ev := range evidence {
		if ev.Criterion == criterion {
			fmt.Fprintf(text, "    evidence (%s, %s): %s\n", ev.Source, sourceMetadata(ev.By), cleanSourceText(ev.Evidence))
			return
		}
	}
	fmt.Fprintln(text, "    evidence: missing")
}

func writeCriteriaMetadata(text *strings.Builder, m flow.CriteriaMetadata) {
	fmt.Fprintf(text, "criteria revision: %d\n", m.CriteriaRevision)
	if m.CriteriaRevisedBy != "" {
		fmt.Fprintf(text, "revised by %s: %s\n", sourceMetadata(m.CriteriaRevisedBy), sourceMetadata(m.CriteriaRevisedReason))
	}
}

func reviewHoldCommand(board api.Board, workstream string) string {
	for _, ws := range board.Workstreams {
		if ws.Name == workstream {
			return ws.Review.Command
		}
	}
	return ""
}

type statusPlanHold struct {
	HeldAt      time.Time  `json:"held_at"`
	RunID       string     `json:"run_id"`
	LastRefusal string     `json:"last_refusal"`
	Ask         *flow.Flag `json:"ask,omitempty"`
	Waited      string     `json:"waited,omitempty"`
}

func planHoldStatus(board api.Board, it flow.Item, now time.Time) *statusPlanHold {
	if it.PlanHold == nil {
		return nil
	}
	held := &statusPlanHold{HeldAt: it.PlanHold.At, RunID: it.PlanHold.RunID, LastRefusal: it.PlanHold.Message}
	if index := slices.IndexFunc(board.Flags, func(f flow.Flag) bool { return f.ID == it.PlanHold.FlagID && !f.Closed }); index >= 0 {
		ask := board.Flags[index]
		held.Ask, held.Waited = &ask, waitedSince(now, ask.RaisedAt)
	}
	return held
}

func writePlanHold(text *strings.Builder, itemID string, held statusPlanHold) {
	fmt.Fprintf(text, "planning held since %s: the tracker refused the plan from run %s as invalid\n", held.HeldAt.UTC().Format(time.RFC3339), held.RunID)
	fmt.Fprintf(text, "last refusal: %s\n", sourceMetadata(held.LastRefusal))
	if held.Ask == nil {
		fmt.Fprintln(text, "hold ask: not open")
		return
	}
	fmt.Fprintf(text, "hold ask %s: waiting on %s for %s\n", held.Ask.ID, dash(held.Ask.Owner), held.Waited)
	fmt.Fprintf(text, "  answer it with guidance (metronome answer %s TEXT), lift it without guidance (metronome plan lift %s) or drop the plan (metronome plan drop %s)\n", held.Ask.ID, itemID, itemID)
}
