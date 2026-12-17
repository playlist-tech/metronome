package cli

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/githubapp"
	"github.com/jystringfellow/metronome/internal/instance"
	"github.com/jystringfellow/metronome/internal/supervise"
)

var (
	notifierTimeout    = 30 * time.Second
	notifyRoundTimeout = 30 * time.Second
)

type watchNotification struct {
	Workstream  string             `json:"workstream"`
	Watcher     string             `json:"watcher"`
	Component   string             `json:"component"`
	Title       string             `json:"title"`
	Tier        int                `json:"tier"`
	Trigger     flow.NotifyTrigger `json:"trigger"`
	ItemID      string             `json:"item_id,omitempty"`
	OpenedItem  bool               `json:"opened_item"`
	Link        string             `json:"link,omitempty"`
	Destination string             `json:"destination"`
	Text        string             `json:"text"`
}

func newWatchNotification(boardURL string, notice flow.WatchNotice, target flow.NotifyTarget) watchNotification {
	n := watchNotification{
		Workstream: notice.Workstream, Watcher: notice.Source, Component: notice.Component, Title: notice.Title, Tier: notice.Tier,
		Trigger: notice.Trigger, ItemID: notice.ItemID, OpenedItem: notice.ItemID != "", Destination: target.Destination,
	}
	if board := strings.TrimRight(boardURL, "/"); board != "" {
		if item := cmp.Or(notice.Subject, n.ItemID, notice.AboutItem); item != "" {
			n.Link = board + "/items/" + url.PathEscape(item)
		} else {
			n.Link = board + "/?workstream=" + url.QueryEscape(n.Workstream)
		}
	}
	switch {
	case notice.Source == flow.FlowHealthSource && n.ItemID == "":
		n.Text = fmt.Sprintf("%s: %s (tier %d). Flow health opened no Backlog item.", n.Component, n.Title, n.Tier)
	case notice.Source == flow.FlowHealthSource && n.Trigger != flow.NotifyEscalation:
		n.Text = fmt.Sprintf("%s: %s (tier %d). Flow health opened Backlog item %s.", n.Component, n.Title, n.Tier, n.ItemID)
	case n.ItemID == "":
		n.Text = fmt.Sprintf("%s: %s (tier %d). Backlog is full, so watcher %s opened no item.", n.Component, n.Title, n.Tier, n.Watcher)
	case n.Trigger == flow.NotifyEscalation:
		n.Text = fmt.Sprintf("%s: %s raised Backlog item %s to tier %d.", n.Component, n.Title, n.ItemID, n.Tier)
	default:
		n.Text = fmt.Sprintf("%s: %s (tier %d). Watcher %s opened Backlog item %s.", n.Component, n.Title, n.Tier, n.Watcher, n.ItemID)
	}
	if n.Link != "" {
		n.Text += " " + n.Link
	}
	return n
}

func (a *app) notifyWatch(ctx context.Context, registry *instance.LoopRegistry, boardURL string, res flow.Result) {
	sent, failures, _ := a.deliverWatchNotifications(ctx, registry, boardURL, res)
	supervise.ReporterFrom(ctx).Notified(sent, failures)
}

// notifyFlowHealth sends a flow-health round's notices, then records each notify-only occurrence a notifier
// delivered. An occurrence whose every target failed is left unrecorded, so the next round notifies again.
func (a *app) notifyFlowHealth(ctx context.Context, eng *flow.Engine, registry *instance.LoopRegistry, boardURL string, res flow.Result) {
	sent, failures, delivered := a.deliverWatchNotifications(ctx, registry, boardURL, res)
	for _, notice := range delivered {
		if notice.Source != flow.FlowHealthSource || notice.Occurrence == "" {
			continue
		}
		if _, err := eng.RecordFlowHealthNotified(ctx, notice.Workstream, notice.Component, notice.Key, notice.Occurrence); err != nil {
			failures = append(failures, fmt.Sprintf("recording the delivered notice for %s: %s", notice.Key, err))
			fmt.Fprintf(a.errOut, "flow health %s: recording the delivered notice for %s failed: %s\n", notice.Workstream, notice.Key, a.redact(err.Error()))
		}
	}
	supervise.ReporterFrom(ctx).Notified(sent, failures)
}

type undeliveredNotice struct {
	notice flow.WatchNotice
	reason string
}

// notifyHeld sends a held check's notices and splits them into those a notifier delivered and those none did.
func (a *app) notifyHeld(ctx context.Context, registry *instance.LoopRegistry, boardURL string, res flow.Result) ([]flow.WatchNotice, []undeliveredNotice) {
	sent, failures, delivered := a.deliverWatchNotifications(ctx, registry, boardURL, res)
	supervise.ReporterFrom(ctx).Notified(sent, failures)
	reason := "no notify target"
	if len(failures) > 0 {
		reason = failures[len(failures)-1]
	}
	var undelivered []undeliveredNotice
	for _, ev := range res.Events {
		var notice flow.WatchNotice
		if ev.Type != flow.EvWatchNotified || json.Unmarshal(ev.Data, &notice) != nil {
			continue
		}
		if !slices.ContainsFunc(delivered, func(d flow.WatchNotice) bool { return d.Component == notice.Component && d.Key == notice.Key }) {
			undelivered = append(undelivered, undeliveredNotice{notice: notice, reason: reason})
		}
	}
	return delivered, undelivered
}

func (a *app) sendWatchNotifications(ctx context.Context, registry *instance.LoopRegistry, boardURL string, res flow.Result) (int, []string) {
	sent, failures, _ := a.deliverWatchNotifications(ctx, registry, boardURL, res)
	return sent, failures
}

// deliverWatchNotifications also returns the notices at least one of whose targets was sent.
func (a *app) deliverWatchNotifications(ctx context.Context, registry *instance.LoopRegistry, boardURL string, res flow.Result) (int, []string, []flow.WatchNotice) {
	// One budget for every notifier in the round, so a hung notifier cannot hold off the next intake round.
	round, cancel := context.WithTimeout(ctx, notifyRoundTimeout)
	defer cancel()
	sent := 0
	var failures []string
	var delivered []flow.WatchNotice
	for _, ev := range res.Events {
		if ev.Type != flow.EvWatchNotified {
			continue
		}
		var notice flow.WatchNotice
		if err := json.Unmarshal(ev.Data, &notice); err != nil {
			failures = append(failures, "unreadable notification: "+err.Error())
			continue
		}
		reached := false
		for _, target := range notice.Targets {
			var err error
			if round.Err() != nil {
				err = fmt.Errorf("not sent: the round's %s notifier budget ran out", notifyRoundTimeout)
			} else {
				err = a.runNotifier(round, registry, newWatchNotification(boardURL, notice, target), target.Notifier)
			}
			if err != nil {
				failures = append(failures, fmt.Sprintf("notifier %s for %s: %s", target.Notifier, target.Destination, err))
				fmt.Fprintf(a.errOut, "watcher %s/%s: notifier %s failed: %s\n", notice.Workstream, notice.Source, target.Notifier, a.redact(err.Error()))
				continue
			}
			sent++
			reached = true
		}
		if reached {
			delivered = append(delivered, notice)
		}
	}
	return sent, failures, delivered
}

func (a *app) runNotifier(ctx context.Context, registry *instance.LoopRegistry, n watchNotification, notifier string) error {
	if registry == nil {
		return fmt.Errorf("notifier %s is not registered", notifier)
	}
	cmd, err := registry.ResolveNotifier(notifier, n.Destination)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(n)
	if err != nil {
		return err
	}
	round := ctx
	ctx, cancel := context.WithTimeout(ctx, notifierTimeout)
	defer cancel()
	child := loopCommand(ctx, cmd.Command, "notify")
	child.Env = a.extendChildEnv(githubapp.WithoutCredentials(withoutMetronomeCredentials(a.secretFileEnv(a.inheritedEnviron()))), "METRONOME_WORKSTREAM="+n.Workstream)
	child.Stdin = bytes.NewReader(payload)
	stderr := &redactingOutput{writer: a.errOut, redact: a.redact}
	child.Stdout, child.Stderr = io.Discard, stderr
	child.WaitDelay = 5 * time.Second
	runErr := child.Run()
	if err := stderr.flush(); err != nil && runErr == nil {
		runErr = err
	}
	if runErr != nil {
		if errors.Is(round.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("stopped: the round's notifier budget ran out")
		}
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return fmt.Errorf("did not finish within %s", notifierTimeout)
		}
		var exit *exec.ExitError
		if errors.As(runErr, &exit) {
			return fmt.Errorf("exited %d", exit.ExitCode())
		}
		return fmt.Errorf("failed: %w", runErr)
	}
	return nil
}
