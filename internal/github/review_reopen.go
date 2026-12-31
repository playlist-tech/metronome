package github

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
)

type ThreadUnresolver interface {
	UnresolveThread(context.Context, string, string) error
}

func (g GH) UnresolveThread(ctx context.Context, repo, threadID string) error {
	data, err := g.call(ctx, repo, "api", "graphql", "-f", `query=mutation($id:ID!){unresolveReviewThread(input:{threadId:$id}){thread{isResolved}}}`, "-f", "id="+threadID)
	if err != nil {
		return err
	}
	var result struct {
		Data struct {
			UnresolveReviewThread struct{ Thread struct{ IsResolved bool } }
		}
	}
	if err := json.Unmarshal(data, &result); err != nil {
		return err
	}
	if result.Data.UnresolveReviewThread.Thread.IsResolved {
		return fmt.Errorf("GitHub did not confirm thread reopening")
	}
	return nil
}

func ownReply(comment Comment, viewer string) bool {
	return isViewer(comment.Author, viewer) && strings.Contains(comment.Body, replyMarker)
}

func hasOwnReply(thread Thread, viewer string) bool {
	return slices.ContainsFunc(thread.Comments, func(comment Comment) bool { return ownReply(comment, viewer) })
}

func resolverIsViewer(thread Thread, viewer string) bool {
	if thread.ResolvedBy == "" || viewer == "" {
		return false
	}
	// Unverified live shape: no query against live GitHub has confirmed which shape
	// resolvedBy takes when the app itself resolves a thread (Bot with the bare slug, User
	// with "slug[bot]", User with the bare slug, or null). Before relying on
	// review.resolved_replies poller or any in a GitHub App deployment, an operator must
	// resolve a thread as the app on a test PR, query resolvedBy{login __typename}, and
	// confirm it matches a shape accepted below (docs/operations.md, review_thread_reopened).
	// Until then this fails closed: a null resolver or a User-typed bare slug is not the
	// poller, so under poller no app-resolved thread reopens (any does not consult the
	// resolver), and slugResolver names the bare-slug shape in poll health as the signal
	// rather than guessing either way.
	// GitHub's GraphQL schema types PullRequestReviewThread.resolvedBy as User (nullable), the
	// same type as viewer, so an app poller's own resolution is expected back User-typed with
	// the viewer's login ("slug[bot]"); that matches below by exact login or by the [bot]
	// suffix, without needing a Bot __typename. A Bot-typed resolver needs no [bot] suffix:
	// its bare slug matches the viewer with the suffix stripped. A null resolver fails closed.
	// Bot-ness comes from the resolver's own identity, never the viewer's: the resolver is a
	// bot when GitHub reports its __typename as Bot or, only when no type was reported, when
	// its login ends in [bot]. A bot resolver matches the viewer with the [bot] suffix
	// stripped; any other resolver matches only the exact viewer login, so a person whose
	// login equals the app's slug is not the poller.
	bot := thread.ResolverType == "Bot" || (thread.ResolverType == "" && strings.HasSuffix(strings.ToLower(thread.ResolvedBy), "[bot]"))
	return isViewer(Author{Login: thread.ResolvedBy, Bot: bot}, viewer)
}

// slugResolver reports whether GitHub reported a resolver as a User whose login is the app
// viewer's bare slug. That shape is ambiguous: an app's slug may equal the login of the
// account that owns it, so it is read as that person (resolverIsViewer fails closed), but
// it is also how an app's own resolution would look if GitHub ever returned it so. Poll
// health names it so a poller that never matches its own resolutions is visible.
func slugResolver(thread Thread, viewer string) bool {
	login := strings.ToLower(viewer)
	return thread.ResolverType == "User" && strings.HasSuffix(login, "[bot]") &&
		strings.EqualFold(thread.ResolvedBy, strings.TrimSuffix(login, "[bot]"))
}

func pollerResolved(thread Thread, viewer string) bool {
	return thread.Resolved && resolverIsViewer(thread, viewer) && hasOwnReply(thread, viewer)
}

// reopenEligible reports whether a resolved thread can be reopened by a trusted reviewer's
// later pushback under review.resolved_replies. Under ignore, the default, no resolved
// thread is; under poller, only a thread the poller itself resolved; under any, every
// resolved thread whoever resolved it. Pushback is counted from the poller's latest reply,
// so a thread the poller never replied to has nothing to reopen from under either mode.
func reopenEligible(thread Thread, settings flow.ReviewSettings, viewer string) bool {
	if !thread.Resolved {
		return false
	}
	switch settings.ResolvedReplies {
	case flow.ResolvedRepliesPoller:
		return pollerResolved(thread, viewer)
	case flow.ResolvedRepliesAny:
		return viewer != "" && hasOwnReply(thread, viewer)
	}
	return false
}

// settledResolved reports whether a resolved thread stays answered whatever comes after
// it. Under ignore that is every resolved thread, exactly as before reopening existed.
func settledResolved(thread Thread, settings flow.ReviewSettings, viewer string) bool {
	return thread.Resolved && !reopenEligible(thread, settings, viewer)
}

// reopenCapped reports whether a reopen-eligible thread has used up its reopenings.
// A pushback that is itself the last recorded reopening is not capped: its unresolve
// write may have failed, and the thread must still start rework until the write lands.
func reopenCapped(sl flow.Slice, settings flow.ReviewSettings, thread Thread, viewer string) bool {
	state := sl.ThreadReopens[thread.ID]
	if !reopenEligible(thread, settings, viewer) || settings.ReopenCap <= 0 || state.Count < settings.ReopenCap {
		return false
	}
	return !reopenRecorded(thread, state, viewer)
}

// gateThreadOpen reports whether a thread holds the merge gate, and the required-reviewer
// readiness check, open. An unresolved thread is open unless it was answered and no comment
// other than Metronome's own reply follows the answer, exactly as before reopening existed.
// A resolved thread under ignore, or one not reopen-eligible, is settled. A reopen-eligible
// resolved thread is open only while the poller has counted (recorded) a reopening for a
// comment strictly later than its latest reply: the poller decides pushback with the full
// trust, PR-author, item-owner and cap rules, and the gate has none of that context, so it
// follows the poller's decision instead of judging comments itself. An untrusted comment, the
// PR author's or item owner's, or pushback past the cap therefore never refuses a merge on a
// thread GitHub shows resolved, and a new Metronome reply clears a counted reopening.
func gateThreadOpen(thread Thread, answered []flow.AnsweredThread, reopens map[string]flow.ThreadReopen, settings flow.ReviewSettings, viewer string) bool {
	if settledResolved(thread, settings, viewer) {
		return false
	}
	if thread.Resolved {
		return reopenRecorded(thread, reopens[thread.ID], viewer)
	}
	open, _ := answeredOpen(thread, answered, settings, viewer, notOwnReply(viewer))
	return !open
}

// reopenRecorded reports whether the recorded reopening came from a comment that is
// later than the poller's latest reply, so the thread's pending pushback was already
// counted.
func reopenRecorded(thread Thread, state flow.ThreadReopen, viewer string) bool {
	reply := latestOwnReply(thread, viewer)
	if reply < 0 || state.CommentID == "" {
		return false
	}
	return slices.ContainsFunc(thread.Comments, func(comment Comment) bool {
		return comment.ID == state.CommentID && comment.CreatedAt.After(thread.Comments[reply].CreatedAt)
	})
}

func latestOwnReply(thread Thread, viewer string) int {
	latest := -1
	for index, comment := range thread.Comments {
		if ownReply(comment, viewer) && (latest < 0 || !comment.CreatedAt.Before(thread.Comments[latest].CreatedAt)) {
			latest = index
		}
	}
	return latest
}

// reopenPushback returns the earliest comment strictly later than the poller's latest reply
// that threadPushback counts, so the PR author's or item owner's comment on a resolved thread
// neither reopens it nor spends a reopen, just as it does not leave the thread unanswered.
func reopenPushback(thread Thread, sl flow.Slice, settings flow.ReviewSettings, owner string, activity *Activity, canWrite func(string) (bool, error)) (*Comment, error) {
	reply := latestOwnReply(thread, activity.Viewer)
	if reply < 0 {
		return nil, nil
	}
	comments := slices.Clone(thread.Comments)
	slices.SortStableFunc(comments, func(a, b Comment) int {
		if order := a.CreatedAt.Compare(b.CreatedAt); order != 0 {
			return order
		}
		return strings.Compare(a.ID, b.ID)
	})
	at := thread.Comments[reply].CreatedAt
	for _, comment := range comments {
		if comment.ID == thread.Comments[reply].ID || !comment.CreatedAt.After(at) {
			continue
		}
		ok, err := threadPushback(comment, settings, sl, owner, activity, canWrite)
		if err != nil || ok {
			if err != nil {
				return nil, err
			}
			found := comment
			return &found, nil
		}
	}
	return nil, nil
}

func (p Poller) reopenThreads(ctx context.Context, sl flow.Slice, snap *Snapshot, read *ActivityRead, res *PollResult) {
	activity := read.Activity
	settings := res.settings[sl.Workstream]
	if settings.ResolvedReplies != flow.ResolvedRepliesPoller && settings.ResolvedReplies != flow.ResolvedRepliesAny {
		// Under ignore, the default, resolved threads stay answered: nothing is read, counted or reopened.
		return
	}
	if p.Reviews == nil || activity == nil || activity.Truncated || activity.Viewer == "" || sl.PR == nil || !sl.MatchesPR(snap.Repo, snap.Number) {
		return
	}
	canWrite := p.canWrite(ctx, snap.Repo, res)
	for _, thread := range activity.Threads {
		if !thread.Resolved {
			continue
		}
		state := sl.ThreadReopens[thread.ID]
		// Under any the resolver does not matter; under poller another resolver settles the thread.
		if settings.ResolvedReplies == flow.ResolvedRepliesPoller && !resolverIsViewer(thread, activity.Viewer) {
			if thread.ResolvedBy == "" {
				// An unreadable resolver fails closed: it neither raises nor clears the ask.
				if hasOwnReply(thread, activity.Viewer) {
					res.Notes = append(res.Notes, fmt.Sprintf("%s: resolver of review thread %s could not be read; leaving it resolved", sl.ID, thread.ID))
				}
				continue
			}
			if slugResolver(thread, activity.Viewer) && hasOwnReply(thread, activity.Viewer) {
				res.Notes = append(res.Notes, fmt.Sprintf("%s: resolver of review thread %s is reported as user %s, the app's bare slug; reading it as that person, not the poller, and leaving the thread resolved", sl.ID, thread.ID, thread.ResolvedBy))
			}
			if state.AskFlagID != "" {
				var out flow.Result
				req := flow.ReviewReopenAskClearedRequest{SliceID: sl.ID, Repo: snap.Repo, Number: snap.Number, ThreadID: thread.ID}
				if err := p.trackerPost(ctx, "/v1/github/review-reopen-ask-cleared", fmt.Sprintf("github:%s:reopen-clear:%s:%s", sl.ID, thread.ID, state.AskFlagID), req, &out, res); err != nil {
					res.Errors = append(res.Errors, err.Error())
				}
			}
			continue
		}
		if !reopenEligible(thread, settings, activity.Viewer) {
			continue
		}
		comment, err := reopenPushback(thread, sl, settings, res.itemOwners[sl.ItemID], activity, canWrite)
		if err != nil {
			res.repoError(snap.Repo, sl.ID, err)
			return
		}
		if comment == nil {
			continue
		}
		req := flow.ReviewThreadReopenedRequest{SliceID: sl.ID, Repo: snap.Repo, Number: snap.Number, ThreadID: thread.ID, CommentID: comment.ID}
		var out flow.Result
		if state.CommentID != comment.ID && state.Count >= settings.ReopenCap {
			req.Capped = true
			// A pushback an earlier ask already covered is not sent again once that ask
			// is answered; a later, different pushback still asks.
			if state.AskFlagID == "" && state.AskCommentID != comment.ID {
				// The pushback comment is part of the request ID so a later ask on this
				// thread, after an earlier one was cleared, is not dropped as a replay.
				if err := p.trackerPost(ctx, "/v1/github/review-thread-reopened", fmt.Sprintf("github:%s:reopen-cap:%s:%s", sl.ID, thread.ID, comment.ID), req, &out, res); err != nil {
					res.Errors = append(res.Errors, err.Error())
				}
			}
			continue
		}
		if err := p.trackerPost(ctx, "/v1/github/review-thread-reopened", fmt.Sprintf("github:%s:reopen:%s:%s", sl.ID, thread.ID, comment.ID), req, &out, res); err != nil {
			res.Errors = append(res.Errors, err.Error())
			continue
		}
		if !out.Duplicate {
			res.Recorded = append(res.Recorded, Action{Event: "review-thread-reopened", Request: api.GitHubRequest{SliceID: sl.ID}, ReplyText: fmt.Sprintf("%s reopened review thread %s for comment %s", sl.ID, thread.ID, comment.ID)})
		}
		unresolver, ok := p.Reviews.(ThreadUnresolver)
		if !ok {
			res.Notes = append(res.Notes, sl.ID+": review source cannot reopen threads")
			continue
		}
		if err := unresolver.UnresolveThread(ctx, snap.Repo, thread.ID); err != nil {
			res.repoError(snap.Repo, sl.ID, fmt.Errorf("reopening review thread %s: %w", thread.ID, err))
		}
	}
}
