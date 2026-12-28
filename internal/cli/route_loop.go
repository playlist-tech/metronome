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
	"github.com/jystringfellow/metronome/internal/instance"
	"github.com/jystringfellow/metronome/internal/supervise"
)

var (
	errRouteBatch   = errors.New("could not read asks to route")
	errRouteCommand = errors.New("router command failed; its asks returned to their owners")
	errRouteTimeout = errors.New("router command timed out; its asks returned to their owners")
	errRouteReport  = errors.New("invalid router reply; its asks returned to their owners")
	errRouteRecord  = errors.New("could not record a routing step; the ask stays with its owner")
	errRouteRelease = errors.New("could not return the asks the router holds to their owners; retrying, or pause the router to return them")
)

type routeReply struct {
	Answers  []flow.RouteAnswer `json:"answers"`
	Declined []struct {
		FlagID    string `json:"flag_id"`
		HandoffID string `json:"handoff_id"`
	} `json:"declined"`
}

// routeRound runs one round of a stored router and stops the loop, with its reason in loop health, after MaxFailures
// failed rounds in a row. Resuming the router starts a new loop.
func routeRound(ws string, stored flow.StoredRoute, cmd instance.RegisteredCommand, env []string) func(context.Context, *app) error {
	path := workstreamPath(ws) + "/routes/" + escapePathSegment(stored.Name)
	return routeRoundWith(stored.MaxFailures, func(ctx context.Context, local *app, ran *bool) error {
		return local.routeOnce(ctx, path, ws, stored, cmd.Command, env, ran)
	}, func(ctx context.Context, local *app) error {
		return local.releaseRoute(ctx, path, flow.RouteReturnStopped)
	})
}

// routeRoundWith counts consecutive failed rounds. A round that ran the router command and succeeded resets the
// count, a failed round adds to it, and a round with no asks to route runs nothing and leaves it where it was. At
// MaxFailures the router runs no more, and release returns the asks it still holds to their owners; a failed release
// is tried again each scheduled round, and the loop records its stop once a release succeeds.
func routeRoundWith(maxFailures int, once func(ctx context.Context, local *app, ran *bool) error, release func(ctx context.Context, local *app) error) func(context.Context, *app) error {
	failures := 0
	var last error
	return func(ctx context.Context, local *app) error {
		if last == nil {
			ran := false
			err := once(ctx, local, &ran)
			if err == nil {
				if ran {
					failures = 0
				}
				return nil
			}
			failures++
			if failures < maxFailures || ctx.Err() != nil {
				return err
			}
			last = err
		}
		if releaseErr := release(ctx, local); releaseErr != nil {
			return fmt.Errorf("stopped routing after %d failed rounds in a row: %w; %w", failures, last, errRouteRelease)
		}
		stopped := fmt.Errorf("stopped after %d failed rounds in a row: %w; resume the router to restart it", failures, last)
		reporter := supervise.ReporterFrom(ctx)
		if reporter == nil {
			<-ctx.Done()
			return stopped
		}
		reporter.Stopped(stopped)
		return stopped
	}
}

func (a *app) returnRoute(ctx context.Context, path string, ref flow.RouteHandoffRef, reason string) error {
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return a.client.Post(recordCtx, path+"/return", "", api.RouteReturnRequest{Ref: ref, Reason: reason}, nil)
}

// releaseRoute returns every ask the router holds to its owner, without retiring them, when its loop stops.
func (a *app) releaseRoute(ctx context.Context, path, reason string) error {
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	return a.client.Post(recordCtx, path+"/release", "", api.RouteReleaseRequest{Reason: reason}, nil)
}

// routeOnce runs one router round. Every ask handed over is either settled by a verified answer or returned to its
// owner; a failure here never touches the ask itself.
func (a *app) routeOnce(ctx context.Context, path, ws string, stored flow.StoredRoute, args, env []string, ran *bool) error {
	reporter := supervise.ReporterFrom(ctx)
	var read api.RouteBatchResponse
	if err := a.client.Get(ctx, path+"/batch?limit="+strconv.Itoa(stored.Batch*stored.Concurrency), &read); err != nil {
		return errRouteBatch
	}
	var failed error
	// A router that runs past its timeout is stopped and its asks returned as timeout within its own round, so an ask
	// still routed after the timeout is one whose round was cancelled (a serve restart or a router edit) or whose
	// return was never recorded. Neither is a router failure, so it goes back as interrupted, which does not retire
	// its revision, and the router can be handed it again.
	for _, ref := range read.Expired {
		if err := a.returnRoute(ctx, path, ref, flow.RouteReturnInterrupted); err != nil {
			failed = cmpError(failed, errRouteRecord)
		}
	}
	if len(read.Batch.Asks) == 0 {
		reporter.Summarize("no asks to route")
		return failed
	}
	var handoff struct {
		Routed []string `json:"routed"`
	}
	handoffCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	err := a.client.Post(handoffCtx, path+"/handoff", "", api.RouteHandoffRequest{Refs: read.Handoffs}, &handoff)
	cancel()
	if err != nil {
		return errRouteRecord
	}
	refs := map[string]flow.RouteHandoffRef{}
	for _, ref := range read.Handoffs {
		refs[ref.FlagID] = ref
	}
	var asks []flow.RouteBrief
	for _, brief := range read.Batch.Asks {
		if slices.Contains(handoff.Routed, brief.FlagID) {
			asks = append(asks, brief)
		}
	}
	childEnv := routeEnv(a.secretFileEnv(a.inheritedEnviron()), env, ws, stored.Name)
	var chunks [][]flow.RouteBrief
	for chunk := range slices.Chunk(asks, stored.Batch) {
		chunks = append(chunks, chunk)
	}
	type outcome struct {
		answered, refused, returned, superseded int
		err                                     error
	}
	*ran = len(chunks) > 0
	results := make([]outcome, len(chunks))
	var wg sync.WaitGroup
	for i := range chunks {
		wg.Add(1)
		go func() {
			defer wg.Done()
			part := read.Batch
			part.Asks = chunks[i]
			reply, err := runRouter(ctx, args, childEnv, part, stored.TimeoutDuration())
			named := map[string]bool{}
			// Whether the router itself ran cleanly is fixed here; a later failed return must not change how the
			// briefs it already answered or declined are treated.
			ranClean := err == nil
			var recordErr error
			if ranClean {
				for _, ans := range reply.Answers {
					named[ans.FlagID] = true
					var settled flow.RouteOutcome
					postCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
					postErr := a.client.Post(postCtx, path+"/answer", "", ans, &settled)
					cancel()
					if postErr == nil && settled.Settled {
						results[i].answered++
						continue
					}
					if flow.CodeOf(postErr) == flow.CodeConflict {
						// The ask moved on while the router ran: its owner decided it locally, or the router was
						// paused or redefined. Neither is a host or router failure, so the round does not fail. The
						// ask is still handed back as interrupted: the server ignores that for an ask already
						// decided, so a decided ask records no return, while a still-routed one goes back to its
						// owner without retiring its revision.
						results[i].superseded++
						if returnErr := a.returnRoute(ctx, path, refs[ans.FlagID], flow.RouteReturnInterrupted); returnErr != nil {
							recordErr = errRouteRecord
						}
						continue
					}
					reason := flow.RouteReturnRefused
					if postErr != nil {
						// The router answered cleanly; the host could not record it (a server or transport failure).
						// That is no router failure, so the ask is returned without retiring its revision, but the
						// round fails. A changed router definition is a conflict, handled above.
						reason = flow.RouteReturnInterrupted
						recordErr = errRouteRecord
						results[i].returned++
					} else {
						results[i].refused++
					}
					if returnErr := a.returnRoute(ctx, path, refs[ans.FlagID], reason); returnErr != nil {
						recordErr = errRouteRecord
					}
				}
				for _, declined := range reply.Declined {
					named[declined.FlagID] = true
				}
			}
			if err != nil && ctx.Err() != nil {
				// A cancelled round says nothing about the router. Its asks stay routed and come back through the
				// expiry path once the router's timeout passes, returned as interrupted so their revision is not
				// retired.
				results[i].err = cmpError(err, recordErr)
				return
			}
			reason := flow.RouteReturnRefused
			switch {
			case errors.Is(err, errRouteTimeout):
				reason = flow.RouteReturnTimeout
			case err != nil:
				reason = flow.RouteReturnUnusable
			}
			for _, brief := range chunks[i] {
				if ranClean && named[brief.FlagID] && !declinedOnly(reply, brief.FlagID) {
					continue
				}
				results[i].returned++
				if returnErr := a.returnRoute(ctx, path, refs[brief.FlagID], reason); returnErr != nil {
					err = cmpError(err, errRouteRecord)
				}
			}
			results[i].err = cmpError(err, recordErr)
		}()
	}
	wg.Wait()
	var answered, refused, returned, superseded int
	for _, result := range results {
		answered, refused, returned = answered+result.answered, refused+result.refused, returned+result.returned
		superseded += result.superseded
		failed = cmpError(failed, result.err)
	}
	reporter.Summarize(fmt.Sprintf("routed %d ask(s): %d answered, %d refused, %d returned to their owners, %d decided or changed elsewhere mid-round", len(asks), answered, refused, returned, superseded))
	return failed
}

func declinedOnly(reply routeReply, flagID string) bool {
	return slices.ContainsFunc(reply.Declined, func(d struct {
		FlagID    string `json:"flag_id"`
		HandoffID string `json:"handoff_id"`
	}) bool {
		return d.FlagID == flagID
	})
}

// routeEnv is the router child's environment: the host's, without any Metronome or GitHub credential, Metronome
// server or board URL, plus the router's declared params and names. The brief itself goes only on stdin.
func routeEnv(base, params []string, ws, name string) []string {
	env := advisorEnv(base, params, ws, name)
	env = slices.DeleteFunc(env, func(entry string) bool { return strings.HasPrefix(entry, "METRONOME_ADVISOR=") })
	return append(env, "METRONOME_ROUTER="+name)
}

// runRouter runs the router command once with the brief on stdin and parses its reply.
func runRouter(ctx context.Context, args, env []string, batch flow.RouteBatch, timeout time.Duration) (routeReply, error) {
	var reply routeReply
	data, err := json.Marshal(batch)
	if err != nil {
		return reply, errRouteReport
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := loopCommand(runCtx, args, "route")
	cmd.Env = env
	cmd.Stdin = bytes.NewReader(data)
	cmd.WaitDelay = 5 * time.Second
	report := &notifyReport{kill: cmd.Cancel}
	cmd.Stdout = report
	err = cmd.Run()
	switch {
	case report.overflow:
		return reply, errRouteReport
	case ctx.Err() == nil && errors.Is(runCtx.Err(), context.DeadlineExceeded):
		return reply, errRouteTimeout
	case ctx.Err() != nil:
		// The serve loop stopped mid-round: the command was killed by us, not unusable.
		return reply, ctx.Err()
	case err != nil:
		return reply, errRouteCommand
	}
	dec := json.NewDecoder(bytes.NewReader(report.buf.Bytes()))
	dec.DisallowUnknownFields()
	if !utf8.Valid(report.buf.Bytes()) || dec.Decode(&reply) != nil {
		return routeReply{}, errRouteReport
	}
	if _, err := dec.Token(); err != io.EOF {
		return routeReply{}, errRouteReport
	}
	issued := map[string]string{}
	for _, ask := range batch.Asks {
		issued[ask.FlagID] = ask.HandoffID
	}
	for _, ans := range reply.Answers {
		if issued[ans.FlagID] != ans.HandoffID || ans.Check() != nil {
			return routeReply{}, errRouteReport
		}
	}
	for _, declined := range reply.Declined {
		if handoff, ok := issued[declined.FlagID]; !ok || handoff != declined.HandoffID {
			return routeReply{}, errRouteReport
		}
	}
	return reply.firstPerAsk(), nil
}

// firstPerAsk keeps one entry per ask: the router's first answer, or its first decline when it gave no answer. A
// repeated entry would otherwise be posted against an ask the first one already settled or returned.
func (r routeReply) firstPerAsk() routeReply {
	seen := map[string]bool{}
	answers := r.Answers[:0:0]
	for _, ans := range r.Answers {
		if !seen[ans.FlagID] {
			seen[ans.FlagID] = true
			answers = append(answers, ans)
		}
	}
	r.Answers = answers
	declined := r.Declined[:0:0]
	for _, d := range r.Declined {
		if !seen[d.FlagID] {
			seen[d.FlagID] = true
			declined = append(declined, d)
		}
	}
	r.Declined = declined
	return r
}
