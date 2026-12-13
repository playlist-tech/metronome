package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
)

const deployUsage = "usage: deploy claim|report|watch|record (see help)"

func (a *app) deploy(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return usagef("%s", deployUsage)
	}
	switch args[0] {
	case "claim":
		return a.deployClaim(ctx, args[1:])
	case "report":
		return a.deployReport(ctx, args[1:])
	case "watch":
		return a.deployWatch(ctx, args[1:])
	case "record":
		return a.deployRecord(ctx, args[1:])
	}
	return usagef("%s", deployUsage)
}

func (a *app) claimDeploy(ctx context.Context, runner, workstream, item string) (flow.ItemClaim, json.RawMessage, error) {
	var res flow.Result
	if err := a.client.Post(ctx, "/v1/deploy/claims", a.requestID, api.DeployClaimRequest{Runner: runner, Workstream: workstream, Item: item}, &res); err != nil {
		return flow.ItemClaim{}, nil, err
	}
	a.credentials.remember(res.RunToken)
	claim, _, ok := flow.DeployClaimFrom(res)
	if !ok {
		return claim, nil, fmt.Errorf("the claim returned no deploy run")
	}
	var brief json.RawMessage
	if err := a.client.Get(ctx, "/v1/runs/"+escapePathSegment(claim.RunID)+"/brief", &brief); err != nil {
		return claim, nil, err
	}
	return claim, brief, nil
}

func (a *app) deployClaim(ctx context.Context, args []string) error {
	fs := newFlags("deploy claim")
	runner := fs.String("runner", "", "")
	workstream := fs.String("workstream", "", "")
	item := fs.String("item", "", "")
	if err := parse(fs, args, 0); err != nil {
		return err
	}
	if *runner == "" {
		return usagef("--runner is required")
	}
	_, brief, err := a.claimDeploy(ctx, *runner, *workstream, *item)
	if err != nil {
		return err
	}
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, brief, "", "  "); err != nil {
		return err
	}
	pretty.WriteByte('\n')
	_, err = a.out.Write(pretty.Bytes())
	return err
}

func readDeployResult(path string) (flow.DeployResult, error) {
	var result flow.DeployResult
	data, err := os.ReadFile(path)
	if err != nil {
		return result, err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&result); err != nil || dec.Decode(new(any)) != io.EOF {
		return result, fmt.Errorf("deploy result must contain one JSON object with known fields")
	}
	return result, result.Validate()
}

func (a *app) deployReport(ctx context.Context, args []string) error {
	fs := newFlags("deploy report")
	run := fs.String("run", "", "")
	file := fs.String("file", "", "")
	if err := parse(fs, args, 0); err != nil {
		return err
	}
	if *run == "" || *file == "" {
		return usagef("--run RUN and --file RESULT.json are required")
	}
	result, err := readDeployResult(*file)
	if err != nil {
		return usagef("%s", err)
	}
	return a.post(useRunToken(ctx), "/v1/runs/"+url.PathEscape(*run)+"/deploy-report", api.DeployReportRequest{DeployResult: result})
}

func (a *app) deployRecord(ctx context.Context, args []string) error {
	fs := newFlags("deploy record")
	link := fs.String("link", "", "")
	note := fs.String("note", "", "")
	if err := parse(fs, args, 1); err != nil {
		return err
	}
	return a.post(ctx, "/v1/items/"+escapePathSegment(fs.Arg(0))+"/deploy-done", api.DeployDoneRequest{Link: *link, Note: *note})
}

func (a *app) deployWatch(ctx context.Context, args []string) error {
	var command []string
	for i, arg := range args {
		if arg == "--" {
			args, command = args[:i], args[i+1:]
			break
		}
	}
	fs := newFlags("deploy watch")
	runner := fs.String("runner", "", "")
	workstream := fs.String("workstream", "", "")
	item := fs.String("item", "", "")
	if err := parse(fs, args, 0); err != nil {
		return err
	}
	if *runner == "" || len(command) == 0 {
		return usagef("usage: deploy watch --runner R [--workstream W] -- COMMAND...")
	}
	claim, brief, err := a.claimDeploy(ctx, *runner, *workstream, *item)
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "metronome-deploy-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	briefPath, resultPath := filepath.Join(dir, "brief.json"), filepath.Join(dir, "deploy.json")
	if err := os.WriteFile(briefPath, brief, 0o600); err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, command[0], command[1:]...)
	cmd.Env = append(os.Environ(), "METRONOME_STAGE=deploy", "METRONOME_RUN_ID="+claim.RunID, "METRONOME_ITEM_ID="+claim.ItemID, "METRONOME_BRIEF="+briefPath, "METRONOME_DEPLOY_FILE="+resultPath)
	cmd.Stdout, cmd.Stderr = a.errOut, a.errOut
	stop := make(chan struct{})
	go func() {
		ticker := time.NewTicker(time.Until(claim.LeaseUntil) / 3)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				_ = a.client.Post(useRunToken(ctx), "/v1/runs/"+escapePathSegment(claim.RunID)+"/heartbeat", "", map[string]string{"note": "deploy watcher running"}, nil)
			}
		}
	}()
	runErr := cmd.Run()
	close(stop)
	result, readErr := readDeployResult(resultPath)
	if runErr != nil || readErr != nil {
		reason := "deploy watcher failed"
		if runErr == nil {
			reason = "invalid deploy result in $METRONOME_DEPLOY_FILE"
		}
		_ = a.client.Post(useRunToken(ctx), "/v1/runs/"+escapePathSegment(claim.RunID)+"/release", "", api.ReleaseRequest{}, nil)
		return fmt.Errorf("%s: %s", reason, strings.TrimSpace(fmt.Sprint(errors.Join(runErr, readErr))))
	}
	return a.post(useRunToken(ctx), "/v1/runs/"+url.PathEscape(claim.RunID)+"/deploy-report", api.DeployReportRequest{DeployResult: result})
}
