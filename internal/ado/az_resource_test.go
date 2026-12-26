package ado

import (
	"context"
	"errors"
	"io"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

const azResourceRejectionStderr = "DEBUG: cli.knack.cli: Command arguments: ['devops', 'invoke']\nDEBUG: cli.azext_devops: resolving locations\nERROR: --resource and --api-version combination is not correct\n"

func TestAZResourceRejectionIsTerminalCreateConfig(t *testing.T) {
	if status, kind := classifyAZFailure([]byte(azResourceRejectionStderr)); status != 0 || kind != azResourceRejected {
		t.Fatal(status, kind)
	}
	if status, kind := classifyAZFailure([]byte("DEBUG: cli.azure.cli.core.sdk.policies: Response status: 500\n" + azResourceRejectionStderr)); status != 500 || kind != "" {
		t.Fatal("HTTP status must win", status, kind)
	}
	raw := &exec.ExitError{Stderr: []byte(azResourceRejectionStderr)}
	_, err := (AZ{Run: func(context.Context, ...string) ([]byte, error) { return nil, raw }}).invoke(t.Context(), "https://dev.azure.com/example", "acme", "workItemTypesField", nil, nil, "GET", "", nil)
	var exit *azExitError
	if !errors.As(err, &exit) || exit.StatusCode != 0 || exit.Kind != azResourceRejected || roundHoldCode(err) != "" || preflightFailureCode(err) != "create_config" {
		t.Fatalf("%+v %v", exit, err)
	}
	if strings.Contains(err.Error(), "ERROR") {
		t.Fatal("diagnostic text leaked", err)
	}
	if code := preflightFailureCode(&azExitError{message: "exit status 1", ExitCode: 1, Detail: "ERROR: something else"}); code != "preflight_failed" {
		t.Fatal("an unclassified failure without HTTP status must stay retryable", code)
	}

	for _, failing := range []string{"workitemtypes", "workItemTypesField"} {
		t.Run(failing, func(t *testing.T) {
			created := false
			az := AZ{Run: func(_ context.Context, args ...string) ([]byte, error) {
				switch resource := args[slices.Index(args, "--resource")+1]; {
				case resource == failing:
					return nil, &exec.ExitError{Stderr: []byte(azResourceRejectionStderr)}
				case resource == "workitemtypes":
					return []byte(`{"name":"Task","states":[{"name":"New"}]}`), nil
				case resource == "workitems":
					created = true
				}
				return []byte(`{"value":[]}`), nil
			}}
			p := &slicePublisher{az: az, ctx: t.Context(), o: PublishOptions{Org: "https://dev.azure.com/example", Project: "acme", SliceType: "Task"}, types: workItemTypes{}, out: io.Discard, notes: io.Discard}
			if code := p.createPreflight(); code != "create_config" || created {
				t.Fatal(code, created)
			}
		})
	}
}

func TestPublisherAZResourcePairs(t *testing.T) {
	const org = "https://dev.azure.com/example"
	o := PublishOptions{Org: org, Project: "acme", SliceType: "Task"}
	var calls []string
	az := AZ{Run: func(_ context.Context, args ...string) ([]byte, error) {
		area := args[slices.Index(args, "--area")+1]
		resource := args[slices.Index(args, "--resource")+1]
		method := args[slices.Index(args, "--http-method")+1]
		if args[slices.Index(args, "--api-version")+1] != "7.1" {
			t.Fatal(args)
		}
		calls = append(calls, area+"/"+resource+" "+method)
		switch resource {
		case "workitemtypes":
			return []byte(`{"name":"Task","states":[{"name":"New"}]}`), nil
		case "workItemTypesField":
			return []byte(`{"value":[]}`), nil
		case "queries":
			return []byte(`{"isFolder":false,"wiql":"SELECT [System.Id] FROM WorkItems"}`), nil
		case "wiql":
			return []byte(`{"queryResultType":"workItem","workItems":[]}`), nil
		case "workitemsbatch":
			return []byte(`{"count":0,"value":[]}`), nil
		}
		return []byte(`{"id":101,"rev":2,"fields":{"System.TeamProject":"acme","System.WorkItemType":"Task","System.State":"New"}}`), nil
	}}
	ctx := t.Context()
	az.CreateWorkItem(ctx, org, "acme", "Task", []patchOp{{"add", "/fields/System.Title", "Child"}})
	az.patch(ctx, o, WorkItem{ID: 101, Rev: 1, Project: "acme", Type: "Task"}, []patchOp{{"add", "/fields/System.State", "New"}}, "")
	az.childItems(ctx, o, 101)
	az.WorkItems(ctx, org, "acme", []int{101})
	az.Query(ctx, Target{Org: org, Project: "acme", WIQL: "SELECT [System.Id] FROM WorkItems"})
	az.Query(ctx, Target{Org: org, Project: "acme", QueryID: "12345678-1234-1234-1234-123456789abc"})
	p := &slicePublisher{az: az, ctx: ctx, o: o, types: workItemTypes{}, out: io.Discard, notes: io.Discard}
	if code := p.createPreflight(); code != "" {
		t.Fatal(code)
	}
	want := []string{
		"wit/workitems POST",
		"wit/workitems PATCH",
		"wit/workitems GET",
		"wit/workitemsbatch POST",
		"wit/wiql POST",
		"wit/queries GET",
		"wit/wiql POST",
		"wit/workitemtypes GET",
		"wit/workItemTypesField GET",
	}
	if !slices.Equal(calls, want) {
		t.Fatalf("publisher az --area/--resource pairs changed:\n got %q\nwant %q", calls, want)
	}
}
