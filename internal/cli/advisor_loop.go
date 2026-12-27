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

	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/githubapp"
	"github.com/jystringfellow/metronome/internal/instance"
	"github.com/jystringfellow/metronome/internal/supervise"
)

var (
	errAdvisorBatch   = errors.New("could not read asks to advise")
	errAdvisorInput   = errors.New("could not prepare advisor input; its asks will be offered again")
	errAdvisorCommand = errors.New("advisor command failed; its asks will be offered again")
	errAdvisorTimeout = errors.New("advisor command timed out; its asks will be offered again")
	errAdvisorReport  = errors.New("invalid advisor reply; its asks will be offered again")
	errAdvisorAttach  = errors.New("could not attach advisor recommendations; their asks will be offered again")
	errAdvisorAdvance = errors.New("could not record advised asks; they will be offered again")
)

// advisorRun is the outcome of one advisor command run over one chunk of a batch.
type advisorRun struct {
	asks    []flow.AdvisorAsk
	replies []flow.AdvisorReply
	dropped int
	named   int
	err     error
}

type advisorCounts struct {
	attached, refused, dropped, omitted, timedOut int
}

func (c advisorCounts) String() string {
	return fmt.Sprintf("%d attached, %d refused, %d dropped, %d omitted, %d timed out", c.attached, c.refused, c.dropped, c.omitted, c.timedOut)
}

// advisorRound runs one round of a stored advisor and stops the loop, with its reason in loop health, after
// MaxFailures failed rounds in a row. Resuming the advisor starts a new loop.
func advisorRound(ws string, stored flow.StoredAdvisor, cmd instance.RegisteredCommand, env []string) func(context.Context, *app) error {
	path := workstreamPath(ws) + "/advisors/" + escapePathSegment(stored.Name)
	failures := 0
	return func(ctx context.Context, local *app) error {
		err := local.adviseOnce(ctx, path, ws, stored, cmd.Command, env)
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

func (a *app) adviseOnce(ctx context.Context, path, ws string, stored flow.StoredAdvisor, args, env []string) error {
	reporter := supervise.ReporterFrom(ctx)
	var batch flow.AdvisorBatch
	if err := a.client.Get(ctx, path+"/batch?limit="+strconv.Itoa(stored.Batch*stored.Concurrency), &batch); err != nil {
		if flow.CodeOf(err) == flow.CodeForbidden {
			return fmt.Errorf("%w: %w", errAdvisorBatch, err)
		}
		return errAdvisorBatch
	}
	if len(batch.Asks) == 0 {
		reporter.Summarize("no asks to advise")
		return nil
	}
	childEnv := advisorEnv(a.secretFileEnv(a.inheritedEnviron()), env, ws, stored.Name)
	runs := make([]advisorRun, 0, stored.Concurrency)
	for chunk := range slices.Chunk(batch.Asks, stored.Batch) {
		runs = append(runs, advisorRun{asks: chunk})
	}
	var wg sync.WaitGroup
	for i := range runs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			part := batch
			part.Asks = runs[i].asks
			runs[i].replies, runs[i].dropped, runs[i].named, runs[i].err = runAdvisor(ctx, args, childEnv, part, stored.TimeoutDuration())
		}()
	}
	wg.Wait()
	var counts advisorCounts
	var failed error
	for _, run := range runs {
		if run.err != nil {
			failed = cmpError(failed, run.err)
			if errors.Is(run.err, errAdvisorTimeout) {
				counts.timedOut += len(run.asks)
			}
			continue
		}
		counts.dropped += run.dropped
		counts.omitted += len(run.asks) - run.named
		deliveries := make(map[string]int, len(run.asks))
		for _, ask := range run.asks {
			deliveries[ask.FlagID] = ask.Delivery
		}
		attachFailed := false
		for _, reply := range run.replies {
			attachCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			err := a.client.Post(attachCtx, path+"/attach", flow.AdvisorRequestID(ws, stored.Name, stored.Revision, reply.FlagID, reply.Token, deliveries[reply.FlagID]), reply, nil)
			cancel()
			switch {
			case err == nil:
				counts.attached++
			case advisorAttachRetryable(err):
				attachFailed = true
			default:
				// A stale, decided or otherwise refused reply is counted and never retried.
				counts.refused++
			}
		}
		if attachFailed {
			failed = cmpError(failed, errAdvisorAttach)
			continue
		}
		delivered := make([]flow.AdvisorDelivered, 0, len(run.asks))
		for _, ask := range run.asks {
			delivered = append(delivered, flow.AdvisorDelivered{FlagID: ask.FlagID, Token: ask.Token})
		}
		advanceCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		err := a.client.Post(advanceCtx, path+"/advance", "", struct {
			Asks []flow.AdvisorDelivered `json:"asks"`
		}{delivered}, nil)
		cancel()
		if err != nil {
			failed = cmpError(failed, errAdvisorAdvance)
		}
	}
	reporter.Summarize(fmt.Sprintf("advised %d ask(s): %s", len(batch.Asks), counts))
	return failed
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
func runAdvisor(ctx context.Context, args, env []string, batch flow.AdvisorBatch, timeout time.Duration) ([]flow.AdvisorReply, int, int, error) {
	data, err := json.Marshal(batch)
	if err != nil {
		return nil, 0, 0, errAdvisorInput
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
		return nil, 0, 0, errAdvisorReport
	case ctx.Err() == nil && errors.Is(runCtx.Err(), context.DeadlineExceeded):
		return nil, 0, 0, errAdvisorTimeout
	case err != nil:
		return nil, 0, 0, errAdvisorCommand
	}
	replies, dropped, named, ok := parseAdvisorReply(report.buf.Bytes(), batch.Asks)
	if !ok {
		return nil, 0, 0, errAdvisorReport
	}
	return replies, dropped, named, nil
}

// parseAdvisorReply reads {"recommendations":[...]}. A reply that is not that one object is refused whole. Inside
// it, an entry that is not a well-formed recommendation, names an ask outside the batch or a token other than the
// one handed over, or repeats an ask is dropped and counted without dropping its siblings; both entries for a
// repeated ask are dropped. named counts the asks of the batch that some entry named.
func parseAdvisorReply(body []byte, asks []flow.AdvisorAsk) (replies []flow.AdvisorReply, dropped, named int, ok bool) {
	if !utf8.Valid(body) {
		return nil, 0, 0, false
	}
	var top struct {
		Recommendations *[]json.RawMessage `json:"recommendations"`
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if dec.Decode(&top) != nil || top.Recommendations == nil {
		return nil, 0, 0, false
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, 0, 0, false
	}
	issued := make(map[string]string, len(asks))
	for _, ask := range asks {
		issued[ask.FlagID] = ask.Token
	}
	seen := map[string]int{}
	accepted := map[string]flow.AdvisorReply{}
	for _, raw := range *top.Recommendations {
		var reply flow.AdvisorReply
		entry := json.NewDecoder(bytes.NewReader(raw))
		entry.DisallowUnknownFields()
		if entry.Decode(&reply) != nil {
			dropped++
			continue
		}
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
	}
	for _, ask := range asks {
		if reply, ok := accepted[ask.FlagID]; ok {
			replies = append(replies, reply)
		}
	}
	return replies, dropped, len(seen), true
}
