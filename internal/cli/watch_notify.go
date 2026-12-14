package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os/exec"
	"strings"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/githubapp"
	"github.com/jystringfellow/metronome/internal/instance"
	"github.com/jystringfellow/metronome/internal/supervise"
)

const notifierTimeout = 30 * time.Second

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
		if n.ItemID != "" {
			n.Link = board + "/items/" + url.PathEscape(n.ItemID)
		} else {
			n.Link = board + "/?workstream=" + url.QueryEscape(n.Workstream)
		}
	}
	switch {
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
	sent := 0
	var failures []string
	for _, ev := range res.Events {
		if ev.Type != flow.EvWatchNotified {
			continue
		}
		var notice flow.WatchNotice
		if err := json.Unmarshal(ev.Data, &notice); err != nil {
			failures = append(failures, "unreadable notification: "+err.Error())
			continue
		}
		for _, target := range notice.Targets {
			if err := a.runNotifier(ctx, registry, newWatchNotification(boardURL, notice, target), target.Notifier); err != nil {
				failures = append(failures, fmt.Sprintf("notifier %s for %s: %s", target.Notifier, target.Destination, err))
				fmt.Fprintf(a.errOut, "watcher %s/%s: notifier %s failed: %s\n", notice.Workstream, notice.Source, target.Notifier, a.redact(err.Error()))
				continue
			}
			sent++
		}
	}
	supervise.ReporterFrom(ctx).Notified(sent, failures)
}

func (a *app) runNotifier(ctx context.Context, registry *instance.LoopRegistry, n watchNotification, notifier string) error {
	if registry == nil {
		return fmt.Errorf("notifier %s is not registered", notifier)
	}
	cmd, err := registry.ResolveNotifier(notifier)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(n)
	if err != nil {
		return err
	}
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
		var exit *exec.ExitError
		if errors.As(runErr, &exit) {
			return fmt.Errorf("exited %d", exit.ExitCode())
		}
		if ctx.Err() != nil {
			return fmt.Errorf("did not finish within %s", notifierTimeout)
		}
		return fmt.Errorf("failed: %w", runErr)
	}
	return nil
}
