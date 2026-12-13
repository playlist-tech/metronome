package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/githubapp"
)

const rankUsage = "usage: backlog rank ITEM --rank N --reason TEXT [--evidence URL]... | backlog rank ITEM --by rule|runner -- CMD [ARGS...]"

func (a *app) backlogRank(ctx context.Context, args []string) error {
	var command []string
	if separator := slices.Index(args, "--"); separator >= 0 {
		args, command = args[:separator], args[separator+1:]
		if len(command) == 0 {
			return usagef(rankUsage)
		}
	}
	fs := newFlags("backlog rank")
	by := fs.String("by", "", "")
	rank := fs.Int("rank", 0, "")
	reason := fs.String("reason", "", "")
	var evidence []string
	fs.Func("evidence", "", func(link string) error {
		evidence = append(evidence, link)
		return nil
	})
	if err := parse(fs, args, 1); err != nil {
		return err
	}
	item := fs.Arg(0)
	req := api.RankRequest{By: flow.RankByPerson}
	if command == nil {
		if *by != "" && *by != string(flow.RankByPerson) {
			return usagef("--by %s needs -- CMD [ARGS...]", *by)
		}
		req.RankResult = flow.RankResult{AdapterResult: flow.AdapterResult{Verdict: flow.VerdictDone, Evidence: evidence, Reason: *reason}, Rank: *rank}
		return a.post(ctx, "/v1/items/"+url.PathEscape(item)+"/rank", req)
	}
	req.By = flow.RankSource(*by)
	if req.By != flow.RankByRule && req.By != flow.RankByRunner {
		return usagef("a prioritizer command needs --by rule or --by runner")
	}
	if *rank != 0 || *reason != "" || len(evidence) > 0 {
		return usagef("a prioritizer command writes its rank, reason and evidence to METRONOME_RANK_FILE")
	}
	result, err := a.runPrioritizer(ctx, item, command)
	if err != nil {
		return err
	}
	switch result.Verdict {
	case flow.VerdictFailed:
		return fmt.Errorf("prioritizer failed: %s", a.redact(result.Reason))
	case flow.VerdictWaiting:
		return fmt.Errorf("a prioritizer cannot wait; it returns done or needs_person")
	}
	req.RankResult = result
	return a.post(ctx, "/v1/items/"+url.PathEscape(item)+"/rank", req)
}

func (a *app) runPrioritizer(ctx context.Context, item string, command []string) (flow.RankResult, error) {
	var brief flow.RankBrief
	if err := a.client.Get(ctx, "/v1/items/"+url.PathEscape(item)+"/rank-brief", &brief); err != nil {
		return flow.RankResult{}, err
	}
	dir, err := os.MkdirTemp("", "metronome-rank-*")
	if err != nil {
		return flow.RankResult{}, err
	}
	defer os.RemoveAll(dir)
	briefPath, rankPath := filepath.Join(dir, "brief.json"), filepath.Join(dir, "rank.json")
	var data bytes.Buffer
	if err := writeJSON(&data, brief); err != nil {
		return flow.RankResult{}, err
	}
	if err := os.WriteFile(briefPath, data.Bytes(), 0o600); err != nil {
		return flow.RankResult{}, err
	}
	if err := os.WriteFile(rankPath, nil, 0o600); err != nil {
		return flow.RankResult{}, err
	}
	env := withoutMetronomeCredentials(githubapp.WithoutAppSettings(a.secretFileEnv(a.withAmbientGitHub(a.inheritedEnviron()))))
	env = slices.DeleteFunc(env, func(entry string) bool {
		key, _, _ := strings.Cut(entry, "=")
		return strings.HasPrefix(key, "METRONOME_") && key != "METRONOME_URL" && key != "METRONOME_ACTOR" && key != "METRONOME_CREDENTIALS"
	})
	env = append(env,
		"METRONOME_STAGE="+flow.RankStage,
		"METRONOME_ITEM_ID="+brief.Item.ID,
		"METRONOME_BRIEF="+briefPath,
		"METRONOME_RANK_FILE="+rankPath,
		"METRONOME_URL="+a.runnerURL(),
		"METRONOME_ACTOR="+a.client.Actor,
	)
	cmd := exec.CommandContext(ctx, command[0], command[1:]...)
	cmd.Env = a.extendChildEnv(env)
	stderr := &redactingOutput{writer: a.errOut, redact: a.redact}
	cmd.Stdout, cmd.Stderr = stderr, stderr
	cmd.WaitDelay = 5 * time.Second
	runErr := cmd.Run()
	if err := stderr.flush(); err != nil {
		return flow.RankResult{}, err
	}
	if runErr != nil {
		var exit *exec.ExitError
		if errors.As(runErr, &exit) {
			return flow.RankResult{}, fmt.Errorf("prioritizer exited %d; nothing ranked", exit.ExitCode())
		}
		return flow.RankResult{}, fmt.Errorf("prioritizer failed: %w; nothing ranked", runErr)
	}
	return readRankResult(rankPath, a.unsafeArtifact)
}

func readRankResult(path string, checks ...func(string) bool) (flow.RankResult, error) {
	var result flow.RankResult
	data, err := os.ReadFile(path)
	if err != nil {
		return result, err
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return result, fmt.Errorf("prioritizer wrote no result to METRONOME_RANK_FILE; nothing ranked")
	}
	if err := checkArtifact(data, checks...); err != nil {
		return result, err
	}
	if !utf8.Valid(data) {
		return result, fmt.Errorf("prioritizer result must be valid UTF-8")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&result); err != nil || dec.Decode(new(any)) != io.EOF {
		return result, fmt.Errorf("prioritizer result must contain one JSON object with known fields")
	}
	return result, nil
}

func (a *app) backlogConfirmRank(ctx context.Context, args []string) error {
	fs := newFlags("backlog confirm-rank")
	rank := fs.Int("rank", 0, "")
	reason := fs.String("reason", "", "")
	if err := parse(fs, args, 1); err != nil {
		return err
	}
	req := api.RankConfirmRequest{Reason: *reason}
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "rank" {
			req.Rank = rank
		}
	})
	return a.post(ctx, "/v1/items/"+url.PathEscape(fs.Arg(0))+"/rank/confirm", req)
}

func (a *app) backlogReact(ctx context.Context, args []string) error {
	fs := newFlags("backlog react")
	if err := parse(fs, args, 3); err != nil {
		return err
	}
	reaction := flow.FindingReactionKind(fs.Arg(2))
	if !reaction.Valid() {
		return usagef("reaction must be useful, not_useful or mute")
	}
	return a.post(ctx, "/v1/items/"+url.PathEscape(fs.Arg(0))+"/findings/"+url.PathEscape(fs.Arg(1))+"/reaction", api.FindingReactionRequest{Reaction: reaction})
}
