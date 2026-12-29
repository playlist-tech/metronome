package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/githubapp"
	"github.com/jystringfellow/metronome/internal/instance"
	"github.com/jystringfellow/metronome/internal/supervise"
)

var (
	errAdvisorBatch    = errors.New("could not read asks to advise")
	errAdvisorInput    = errors.New("could not prepare advisor input; its asks will be offered again")
	errAdvisorCommand  = errors.New("advisor command failed; its asks will be offered again")
	errAdvisorTimeout  = errors.New("advisor command timed out; its asks will be offered again")
	errAdvisorReport   = errors.New("invalid advisor reply; its asks will be offered again")
	errAdvisorAttach   = errors.New("could not attach advisor recommendations; their asks will be offered again")
	errAdvisorAdvance  = errors.New("could not record advised asks; they will be offered again")
	errAdvisorDispatch = errors.New("could not record the asks handed to the advisor; they will be offered again")
	errAdvisorFinish   = errors.New("could not record that an advisor run finished")
)

// advisorRun is the outcome of one advisor command run over one chunk of a batch.
type advisorRun struct {
	asks []flow.AdvisorAsk
	// replies are the kept replies, each with the count of its questions the host dropped.
	replies []flow.AdvisorAttach
	dropped int
	// questionsDropped counts the malformed questions dropped from replies that were kept.
	questionsDropped int
	named            int
	err              error
	// retried is set for a run over asks an earlier run of this round was already handed.
	retried bool
	// unfinished is set when the run succeeded but recording that it finished failed.
	unfinished bool
}

type advisorCounts struct {
	attached, refused, dropped, questionsDropped, omitted, timedOut, skipped int
	// reoffered counts the asks left unadvanced because the advisor was reconfigured during the round, so its new
	// definition is offered them.
	reoffered int
}

func (c advisorCounts) String() string {
	summary := fmt.Sprintf("%d attached, %d refused, %d dropped, %d questions dropped, %d omitted, %d timed out, %d skipped", c.attached, c.refused, c.dropped,
		c.questionsDropped, c.omitted, c.timedOut, c.skipped)
	if c.reoffered > 0 {
		summary += fmt.Sprintf(", %d re-offered after a reconfigure", c.reoffered)
	}
	return summary
}

// advisorRound runs one round of a stored advisor and stops the loop, with its reason in loop health, after
// MaxFailures failed rounds in a row. Resuming the advisor starts a new loop.
func advisorRound(ws string, stored flow.StoredAdvisor, cmd instance.RegisteredCommand, env []string) func(context.Context, *app) error {
	path := workstreamPath(ws) + "/advisors/" + escapePathSegment(stored.Name)
	failures := 0
	// last is the summary of the latest round that had asks. That round's own attach and advance writes wake the
	// loop again, so the empty round that follows reports it instead of replacing its counts.
	var last string
	return func(ctx context.Context, local *app) error {
		err := local.adviseOnce(ctx, path, ws, stored, cmd.Command, env, &last)
		if err == nil {
			failures = 0
			return nil
		}
		failures++
		if failures < stored.MaxFailures || ctx.Err() != nil {
			return err
		}
		stopped := fmt.Errorf("stopped after %d failed rounds in a row: %w; resume the advisor to restart it", failures, err)
		reporter := supervise.ReporterFrom(ctx)
		if reporter == nil {
			<-ctx.Done()
			return stopped
		}
		reporter.Stopped(stopped)
		return stopped
	}
}

// adviseOnce runs one advisor round. last, when set, carries the summary of the latest round that had asks, so an
// empty round reports it beside "no asks to advise".
func (a *app) adviseOnce(ctx context.Context, path, ws string, stored flow.StoredAdvisor, args, env []string, last *string) error {
	reporter := supervise.ReporterFrom(ctx)
	var batch flow.AdvisorBatch
	if err := a.client.Get(ctx, path+"/batch?limit="+strconv.Itoa(stored.Batch*stored.Concurrency), &batch); err != nil {
		if flow.CodeOf(err) == flow.CodeForbidden {
			return fmt.Errorf("%w: %w", errAdvisorBatch, err)
		}
		return errAdvisorBatch
	}
	if len(batch.Asks) == 0 {
		summary := "no asks to advise"
		if last != nil && *last != "" {
			summary += "; last round with asks " + *last
		}
		reporter.Summarize(summary)
		return nil
	}
	// The asks are recorded as dispatched before any run starts, and each run that returns an accepted reply is
	// recorded as finished before its recommendations are attached, apart from the cursor advanced afterwards, so a
	// resolution meanwhile tells an ask still in flight from one the advisor finished without advising.
	if err := a.recordAdvisorAsks(ctx, path, "/dispatched", advisorDelivered(batch.Asks)); err != nil {
		return errAdvisorDispatch
	}
	childEnv := advisorEnv(a.secretFileEnv(a.inheritedEnviron()), env, ws, stored.Name)
	attempt := func(asks []flow.AdvisorAsk) advisorRun {
		run := advisorAttempt(ctx, args, childEnv, batch, asks, stored.TimeoutDuration())
		if run.err == nil {
			// A finish refused because the advisor was reconfigured is no failure: the attach and advance that follow
			// are refused for the same reason and leave the asks offered to the new definition.
			err := a.recordAdvisorAsks(ctx, path, "/finished", advisorDelivered(run.asks))
			run.unfinished = err != nil && flow.ReasonOf(err) != flow.ReasonAdvisorReconfigured
		}
		return run
	}
	var chunks [][]flow.AdvisorAsk
	for chunk := range slices.Chunk(batch.Asks, stored.Batch) {
		chunks = append(chunks, chunk)
	}
	var (
		mu      sync.Mutex
		counts  advisorCounts
		failed  error
		skipped []flow.AdvisorDelivered
	)
	// settle attaches a run that returned an accepted reply and advances its asks, folding the outcome into the
	// round's counts and failure.
	settle := func(run advisorRun) {
		delta, err := a.settleAdvisorRun(ctx, path, ws, stored, run)
		mu.Lock()
		defer mu.Unlock()
		counts.add(delta)
		failed = cmpError(failed, err)
	}
	// Each chunk's runs that return an accepted reply are settled as soon as their chunk's command returns, so a slow
	// sibling command never holds back the recommendations of a fast one.
	results := make([][]advisorRun, len(chunks))
	var wg sync.WaitGroup
	for i := range chunks {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = adviseChunk(ctx, chunks[i], attempt)
			for _, run := range results[i] {
				if run.err == nil {
					settle(run)
				}
			}
		}()
	}
	wg.Wait()
	runs := slices.Concat(results...)
	// A run that succeeded shows the command works, so a run of one ask that still failed may be that ask's failure,
	// not the command's. Such a run is retried once (advisorLoneRetries), so a one-off failure of the command does not
	// cost the ask its advice; an ask that fails its retry too is skipped (recorded as handed over at its token)
	// instead of failing the round, so it cannot hold back every later ask. With no run succeeding the round fails,
	// and its asks are offered again. Nothing is retried or skipped once the loop is stopping: a run cut short by
	// shutdown is not its ask's failure, so the ask stays offered for the next start.
	succeeded := slices.ContainsFunc(runs, func(run advisorRun) bool { return run.err == nil })
	for _, run := range runs {
		if run.err == nil {
			continue
		}
		for retry := 0; retry < advisorLoneRetries && succeeded && advisorLoneFailure(ctx, run); retry++ {
			run = attempt(run.asks)
			run.retried = true
			if run.err == nil {
				settle(run)
				break
			}
		}
		if run.err == nil {
			continue
		}
		if errors.Is(run.err, errAdvisorTimeout) {
			counts.timedOut += len(run.asks)
		}
		if succeeded && advisorLoneFailure(ctx, run) {
			skipped = append(skipped, flow.AdvisorDelivered{FlagID: run.asks[0].FlagID, Token: run.asks[0].Token})
			continue
		}
		failed = cmpError(failed, run.err)
		// A run that failed outright is recorded, so an ask decided before it is offered again is told apart from one
		// still in flight. A timeout stays in flight, and a run cut short by shutdown is nobody's failure.
		if !errors.Is(run.err, errAdvisorTimeout) && ctx.Err() == nil {
			_ = a.recordAdvisorAsks(ctx, path, "/failed", advisorDelivered(run.asks))
		}
	}
	if len(skipped) > 0 {
		switch err := a.advanceAdvisor(ctx, path, stored.CursorRevision, skipped); {
		case err == nil:
			counts.skipped += len(skipped)
		case flow.ReasonOf(err) == flow.ReasonAdvisorReconfigured:
			counts.reoffered += len(skipped)
		default:
			failed = cmpError(failed, errAdvisorAdvance)
		}
	}
	summary := fmt.Sprintf("advised %d ask(s): %s", len(batch.Asks), counts)
	if last != nil {
		*last = summary
	}
	reporter.Summarize(summary)
	// A batch that filled the round's limit may have left asks behind, and the round's own writes do not wake the
	// loop (see flow.Engine.AdvisorChanged), so a successful full round asks for the next one straight away rather
	// than leaving the rest of the backlog to wait a full `every` per batch.
	if failed == nil && len(batch.Asks) >= stored.Batch*stored.Concurrency {
		supervise.Again(ctx)
	}
	return failed
}

// add folds the counts of one settled run into c.
func (c *advisorCounts) add(o advisorCounts) {
	c.attached += o.attached
	c.refused += o.refused
	c.dropped += o.dropped
	c.questionsDropped += o.questionsDropped
	c.omitted += o.omitted
	c.timedOut += o.timedOut
	c.skipped += o.skipped
	c.reoffered += o.reoffered
}

// settleAdvisorRun attaches the replies of a run that returned an accepted reply and then advances its asks. It
// returns what the run adds to the round's counts and the failure that should fail the round, if any.
func (a *app) settleAdvisorRun(ctx context.Context, path, ws string, stored flow.StoredAdvisor, run advisorRun) (advisorCounts, error) {
	var counts advisorCounts
	var failed error
	if run.unfinished {
		failed = errAdvisorFinish
	}
	counts.dropped += run.dropped
	counts.questionsDropped += run.questionsDropped
	counts.omitted += len(run.asks) - run.named
	byFlag := make(map[string]flow.AdvisorAsk, len(run.asks))
	for _, ask := range run.asks {
		byFlag[ask.FlagID] = ask
	}
	attachFailed := false
	reconfigured := map[string]bool{}
	for _, attach := range run.replies {
		reply := attach.AdvisorReply
		ask := byFlag[reply.FlagID]
		attach.AdvisorRevision, attach.Delivery, attach.Resend = stored.CursorRevision, ask.Delivery, advisorResend(ask, run.retried)
		attachCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		err := a.client.Post(attachCtx, path+"/attach", flow.AdvisorRequestID(ws, stored.Name, stored.CursorRevision, reply.FlagID, reply.Token, ask.Delivery), attach, nil)
		cancel()
		switch {
		case err == nil:
			counts.attached++
		case advisorAttachRetryable(err):
			attachFailed = true
		case flow.ReasonOf(err) == flow.ReasonAdvisorReconfigured:
			// The reply was built under a definition the advisor no longer has; its ask is not advanced, so the
			// new definition is offered it next round, recheck or not.
			counts.refused++
			counts.reoffered++
			reconfigured[reply.FlagID] = true
		default:
			// A stale, decided or otherwise refused reply is counted and never retried.
			counts.refused++
		}
	}
	if attachFailed {
		return counts, cmpError(failed, errAdvisorAttach)
	}
	advance := slices.DeleteFunc(advisorDelivered(run.asks), func(ask flow.AdvisorDelivered) bool { return reconfigured[ask.FlagID] })
	if len(advance) == 0 {
		return counts, failed
	}
	switch err := a.advanceAdvisor(ctx, path, stored.CursorRevision, advance); {
	case err == nil:
	case flow.ReasonOf(err) == flow.ReasonAdvisorReconfigured:
		counts.reoffered += len(advance)
	default:
		failed = cmpError(failed, errAdvisorAdvance)
	}
	return counts, failed
}

// advisorResend says how a reply's run relates to earlier runs of its ask: a recheck is a later delivery of an
// unchanged ask, and a retry runs the same delivery again, whether within the round or in a later round after a
// run that did not advance it.
func advisorResend(ask flow.AdvisorAsk, retried bool) string {
	switch {
	case ask.Recheck:
		return flow.RecommendationRecheck
	case ask.Retry || retried:
		return flow.RecommendationRetry
	}
	return ""
}

// advanceAdvisor records asks as handed over at their tokens. advisorRevision is the advisor's cursor revision the
// round's batch was read under: the server refuses the advance with reason advisor_reconfigured, recording nothing,
// when the advisor was reconfigured since, so a reconfigure during the round never marks its asks handed to a
// definition that did not see them.
func (a *app) advanceAdvisor(ctx context.Context, path string, advisorRevision int64, delivered []flow.AdvisorDelivered) error {
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return a.client.Post(recordCtx, path+"/advance", "", api.AdvisorAdvanceRequest{Asks: delivered, AdvisorRevision: advisorRevision}, nil)
}

// recordAdvisorAsks posts asks at their tokens to one of the advisor's record routes: /dispatched, /finished or
// /advance.
func (a *app) recordAdvisorAsks(ctx context.Context, path, route string, delivered []flow.AdvisorDelivered) error {
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return a.client.Post(recordCtx, path+route, "", struct {
		Asks []flow.AdvisorDelivered `json:"asks"`
	}{delivered}, nil)
}

func advisorDelivered(asks []flow.AdvisorAsk) []flow.AdvisorDelivered {
	delivered := make([]flow.AdvisorDelivered, 0, len(asks))
	for _, ask := range asks {
		delivered = append(delivered, flow.AdvisorDelivered{FlagID: ask.FlagID, Token: ask.Token})
	}
	return delivered
}

// advisorLoneRetries is how many more times a run of one ask that failed is run before its ask is skipped.
const advisorLoneRetries = 1

// advisorLoneFailure reports whether run is one ask whose run failed in a way that ask could cause, while the loop is
// still running. A run cut short because the loop's context ended is never one ask's failure.
func advisorLoneFailure(ctx context.Context, run advisorRun) bool {
	return ctx.Err() == nil && run.err != nil && len(run.asks) == 1 && advisorSplittable(run.err)
}

// advisorSplittable reports whether a run's failure could be caused by one of its asks: the command failed or
// printed a reply the host refused whole. A timeout is not: a hung command or backend would time out every half
// too, so splitting it would cost up to 2n-1 full timeouts before the round failed and reached max_failures. A
// timed-out run therefore fails the round at once, and its asks are offered again.
func advisorSplittable(err error) bool {
	return errors.Is(err, errAdvisorCommand) || errors.Is(err, errAdvisorReport)
}

// adviseChunk runs the advisor command over one chunk of a batch, making each attempt through run. When a run of
// several asks fails in a way one ask could cause (advisorSplittable, which excludes a timeout), it runs each half of
// the chunk on its own and keeps splitting every half that fails, so each ask that reliably fails the command ends
// up in a run by itself and the asks run with it are advised, even when such asks sit in both halves. Whether a lone
// failed run is that ask's failure, and so is retried and skipped, or the command's, failing the round, is decided
// over the whole round by the caller.
func adviseChunk(ctx context.Context, asks []flow.AdvisorAsk, run func([]flow.AdvisorAsk) advisorRun) []advisorRun {
	var split func(failed advisorRun) []advisorRun
	split = func(failed advisorRun) []advisorRun {
		if failed.err == nil || len(failed.asks) < 2 || !advisorSplittable(failed.err) || ctx.Err() != nil {
			return []advisorRun{failed}
		}
		mid := len(failed.asks) / 2
		left, right := run(failed.asks[:mid]), run(failed.asks[mid:])
		left.retried, right.retried = true, true
		return append(split(left), split(right)...)
	}
	return split(run(asks))
}

// advisorAttempt runs the advisor command once over asks, a part of batch.
func advisorAttempt(ctx context.Context, args, env []string, batch flow.AdvisorBatch, asks []flow.AdvisorAsk, timeout time.Duration) advisorRun {
	part := batch
	part.Asks = asks
	out := advisorRun{asks: asks}
	out.replies, out.dropped, out.questionsDropped, out.named, out.err = runAdvisor(ctx, args, env, part, timeout)
	return out
}

// advisorAttachRetryable reports whether an attach failed without a decision on the reply: a transport failure, or
// a server that failed or was unavailable. Its asks are not advanced, so they are offered again.
func advisorAttachRetryable(err error) bool {
	switch flow.CodeOf(err) {
	case "", "internal", "unavailable":
		return true
	}
	return false
}

func cmpError(first, next error) error {
	if first != nil {
		return first
	}
	return next
}

// advisorEnv is the advisor child's environment: the host's, without any Metronome or GitHub credential, Metronome
// server or board URL, plus the advisor's declared params and names. The batch itself goes only on stdin.
func advisorEnv(base, params []string, ws, name string) []string {
	env := githubapp.WithoutCredentials(withoutMetronomeCredentials(base))
	env = slices.DeleteFunc(env, func(entry string) bool {
		key, _, _ := strings.Cut(entry, "=")
		return key == "METRONOME_URL" || key == "METRONOME_BOARD_URL" || key == "METRONOME_NOTICE_STATE" || strings.HasPrefix(key, loopEnvPrefix)
	})
	return append(append(env, params...), "METRONOME_WORKSTREAM="+ws, "METRONOME_ADVISOR="+name)
}

// runAdvisor runs the advisor command once with batch on stdin and parses its reply.
func runAdvisor(ctx context.Context, args, env []string, batch flow.AdvisorBatch, timeout time.Duration) ([]flow.AdvisorAttach, int, int, int, error) {
	data, err := json.Marshal(batch)
	if err != nil {
		return nil, 0, 0, 0, errAdvisorInput
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := loopCommand(runCtx, args, "advise")
	cmd.Env = env
	cmd.Stdin = bytes.NewReader(data)
	cmd.WaitDelay = 5 * time.Second
	report := &notifyReport{kill: cmd.Cancel}
	cmd.Stdout = report
	err = cmd.Run()
	switch {
	case report.overflow:
		return nil, 0, 0, 0, errAdvisorReport
	case ctx.Err() == nil && errors.Is(runCtx.Err(), context.DeadlineExceeded):
		return nil, 0, 0, 0, errAdvisorTimeout
	case err != nil:
		return nil, 0, 0, 0, errAdvisorCommand
	}
	reply, ok := parseAdvisorReply(report.buf.Bytes(), batch.Asks)
	if !ok {
		return nil, 0, 0, 0, errAdvisorReport
	}
	return reply.replies, reply.dropped, reply.questionsDropped, reply.named, nil
}

// advisorParsed is a parsed advisor reply: the replies kept, the entries dropped, the malformed questions dropped from
// the replies kept, and how many asks of the batch some entry named.
type advisorParsed struct {
	replies          []flow.AdvisorAttach
	dropped          int
	questionsDropped int
	named            int
}

// parseAdvisorReply reads {"recommendations":[...]}. A reply that is not that one object is refused whole. Inside
// it, an entry that is not a well-formed recommendation, names an ask outside the batch or a token other than the
// one handed over, or repeats an ask is dropped and counted without dropping its siblings; both entries for a
// repeated ask are dropped. A malformed question is dropped and counted without dropping its entry.
func parseAdvisorReply(body []byte, asks []flow.AdvisorAsk) (parsed advisorParsed, ok bool) {
	if !utf8.Valid(body) {
		return advisorParsed{}, false
	}
	var top struct {
		Recommendations *[]json.RawMessage `json:"recommendations"`
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if dec.Decode(&top) != nil || top.Recommendations == nil {
		return advisorParsed{}, false
	}
	if _, err := dec.Token(); err != io.EOF {
		return advisorParsed{}, false
	}
	issued := make(map[string]string, len(asks))
	for _, ask := range asks {
		issued[ask.FlagID] = ask.Token
	}
	seen := map[string]int{}
	accepted := map[string]flow.AdvisorReply{}
	questionsDropped := map[string]int{}
	dropped := 0
	for _, raw := range *top.Recommendations {
		var shaped struct {
			flow.AdvisorReply
			Questions []json.RawMessage `json:"questions"`
		}
		entry := json.NewDecoder(bytes.NewReader(raw))
		entry.DisallowUnknownFields()
		if entry.Decode(&shaped) != nil {
			dropped++
			continue
		}
		reply := shaped.AdvisorReply
		malformed := 0
		for _, rawQuestion := range shaped.Questions {
			var question flow.OwnerQuestion
			dec := json.NewDecoder(bytes.NewReader(rawQuestion))
			dec.DisallowUnknownFields()
			if dec.Decode(&question) != nil {
				malformed++
				continue
			}
			reply.Questions = append(reply.Questions, question)
		}
		var cut int
		reply.Questions, cut = flow.KeepOwnerQuestions(reply.Questions)
		malformed += cut
		token, inBatch := issued[reply.FlagID]
		if !inBatch || token != reply.Token {
			dropped++
			continue
		}
		seen[reply.FlagID]++
		if seen[reply.FlagID] > 1 {
			dropped++
			if _, ok := accepted[reply.FlagID]; ok {
				delete(accepted, reply.FlagID)
				dropped++
			}
			continue
		}
		if reply.Check() != nil {
			dropped++
			continue
		}
		accepted[reply.FlagID] = reply
		questionsDropped[reply.FlagID] = malformed
	}
	parsed = advisorParsed{dropped: dropped, named: len(seen)}
	for _, ask := range asks {
		if reply, ok := accepted[ask.FlagID]; ok {
			parsed.replies = append(parsed.replies, flow.AdvisorAttach{AdvisorReply: reply, QuestionsDropped: questionsDropped[ask.FlagID]})
			parsed.questionsDropped += questionsDropped[ask.FlagID]
		}
	}
	return parsed, true
}
