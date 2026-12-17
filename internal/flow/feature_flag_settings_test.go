package flow_test

import (
	"reflect"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/instance"
)

func featureFlagHarness(t *testing.T, tweak func(*flow.Config)) *harness {
	t.Helper()
	registry, err := (instance.Config{
		Commands:    []instance.RegisteredCommand{{Name: "acme-flags", Kind: "publish", Command: []string{"true"}, GitHubOwner: "acme"}},
		Workstreams: []instance.Workstream{{Name: "default"}},
	}).LoopPolicy(nil)
	if err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, func(cfg *flow.Config) {
		cfg.Loops = registry
		if tweak != nil {
			tweak(cfg)
		}
	})
	h.ok(h.eng.SeedOwners(ctx(), "operator", map[string][]string{"default": {"owner"}}))
	return h
}

func flagProviderPublisher(name string) flow.PublisherSpec {
	spec := flow.DefaultPublisherSpec()
	spec.Name, spec.Command, spec.Stage = name, "acme-flags", flow.PublisherStageFeatureFlag
	return spec
}

func refusedFeatureFlagEvents(h *harness) []string {
	var reasons []string
	for _, event := range h.eng.EventsAfter(0, 10000) {
		if event.Type == flow.EvFeatureFlagRefused {
			reasons = append(reasons, string(event.Data))
		}
	}
	return reasons
}

func TestFeatureFlagSettingsOffByDefaultOverrideAndInheritance(t *testing.T) {
	h := newHarness(t, nil)
	view := workstreamView(h.eng, "default")
	if !reflect.DeepEqual(view.FeatureFlag, flow.FeatureFlagSettings{}) {
		t.Fatalf("feature_flag defaults = %+v", view.FeatureFlag)
	}
	for _, action := range flow.FeatureFlagActions {
		for _, field := range []string{"enabled", "at", "environments", "confirm", "dependents_wait"} {
			if source := view.Sources["feature_flag."+string(action)+"."+field]; source != flow.SettingSourceBuiltIn {
				t.Fatalf("%s.%s source = %q", action, field, source)
			}
		}
	}
	read := flow.PartialFeatureFlagSettings{Read: flow.PartialFeatureFlagAction{Enabled: new(true), At: new(flow.FeatureFlagAtReleaseFinished), Environments: &[]string{"staging", "production"}, DependentsWait: new(true)}}
	h.ok(h.eng.SetFeatureFlagSettings(ctx(), "operator", "", "default", read))
	h.eng = h.reload()
	view = workstreamView(h.eng, "default")
	want := flow.FeatureFlagActionSettings{Enabled: true, At: flow.FeatureFlagAtReleaseFinished, Environments: []string{"staging", "production"}, DependentsWait: true}
	if !reflect.DeepEqual(view.FeatureFlag.Read, want) || view.FeatureFlag.Change.Enabled || view.Sources["feature_flag.read.environments"] != flow.SettingSourceWorkstream || view.Sources["feature_flag.read.confirm"] != flow.SettingSourceBuiltIn {
		t.Fatalf("view = %+v sources = %v", view.FeatureFlag, view.Sources)
	}
	_, err := h.eng.InheritWorkstreamSettings(ctx(), "operator", "", "default", []string{"feature_flag.read.at"})
	if err == nil || !strings.Contains(err.Error(), "feature_flag read is on and needs at") {
		t.Fatalf("inheriting at alone left read on without a workflow point: %v", err)
	}
	h.ok(h.eng.InheritWorkstreamSettings(ctx(), "operator", "", "default", []string{"feature_flag.read.enabled", "feature_flag.read.at", "feature_flag.read.environments", "feature_flag.read.dependents_wait"}))
	h.eng = h.reload()
	view = workstreamView(h.eng, "default")
	if !reflect.DeepEqual(view.FeatureFlag, flow.FeatureFlagSettings{}) || view.Sources["feature_flag.read.enabled"] != flow.SettingSourceBuiltIn {
		t.Fatalf("inherited view = %+v", view.FeatureFlag)
	}
}

func TestFeatureFlagSettingsFromInstanceDefaults(t *testing.T) {
	h := newHarness(t, func(cfg *flow.Config) {
		cfg.WorkstreamDefaults.FeatureFlag.Change.Environments = &[]string{"staging"}
	})
	view := workstreamView(h.eng, "default")
	if !reflect.DeepEqual(view.FeatureFlag.Change.Environments, []string{"staging"}) || view.Sources["feature_flag.change.environments"] != flow.SettingSourceDefaults || view.FeatureFlag.Change.Enabled {
		t.Fatal(view)
	}
	change := flow.PartialFeatureFlagSettings{Change: flow.PartialFeatureFlagAction{Enabled: new(true), At: new(flow.FeatureFlagAtReleaseFinished), Environments: &[]string{"staging", "production"}}}
	h.ok(h.eng.SetFeatureFlagSettings(ctx(), "operator", "", "default", change))
	view = workstreamView(h.reload(), "default")
	if !reflect.DeepEqual(view.FeatureFlag.Change.Environments, []string{"staging", "production"}) || view.Sources["feature_flag.change.environments"] != flow.SettingSourceWorkstream {
		t.Fatal(view)
	}
	h.ok(h.eng.InheritWorkstreamSettings(ctx(), "operator", "", "default", []string{"feature_flag.change.environments"}))
	view = workstreamView(h.reload(), "default")
	if !reflect.DeepEqual(view.FeatureFlag.Change.Environments, []string{"staging"}) || view.Sources["feature_flag.change.environments"] != flow.SettingSourceDefaults || !view.FeatureFlag.Change.Enabled {
		t.Fatal(view)
	}
}

func TestFeatureFlagInconsistencyOnlyBlocksFeatureFlagInherits(t *testing.T) {
	h := newHarness(t, func(cfg *flow.Config) {
		cfg.WorkstreamDefaults.FeatureFlag.Read.At = new(flow.FeatureFlagAtReleaseFinished)
	})
	h.ok(h.eng.SetFeatureFlagSettings(ctx(), "operator", "", "default", flow.PartialFeatureFlagSettings{Read: flow.PartialFeatureFlagAction{Enabled: new(true), Environments: &[]string{"staging"}}}))
	h.ok(h.eng.SetMergeSettings(ctx(), "operator", "", "default", flow.PartialMergeSettings{ClassicProtection: new("evaluate")}))
	h.cfg.WorkstreamDefaults.FeatureFlag.Read.At = nil
	h.eng = h.reload()
	if view := workstreamView(h.eng, "default"); !view.FeatureFlag.Read.Enabled || view.FeatureFlag.Read.At != "" {
		t.Fatalf("read = %+v, want on without at", view.FeatureFlag.Read)
	}
	h.ok(h.eng.InheritWorkstreamSettings(ctx(), "operator", "", "default", []string{"merge.classic_protection"}))
	if view := workstreamView(h.eng, "default"); view.Sources["merge.classic_protection"] != flow.SettingSourceBuiltIn {
		t.Fatalf("merge.classic_protection source = %q", view.Sources["merge.classic_protection"])
	}
	_, err := h.eng.InheritWorkstreamSettings(ctx(), "operator", "", "default", []string{"feature_flag.read.environments"})
	if err == nil || !strings.Contains(err.Error(), "feature_flag read is on and needs at") {
		t.Fatalf("inheriting a feature_flag field left read on without at: %v", err)
	}
}

func TestFeatureFlagCreateCannotBeTurnedOnBeforeTheCleanupRule(t *testing.T) {
	h := newHarness(t, nil)
	create := flow.PartialFeatureFlagSettings{Create: flow.PartialFeatureFlagAction{Enabled: new(true), At: new(flow.FeatureFlagAtPlanApproved), Environments: &[]string{"staging"}}}
	before := h.eng.LastSeq()
	_, err := h.eng.SetFeatureFlagSettings(ctx(), "operator", "", "default", create)
	if flow.CodeOf(err) != flow.CodeInvalid || !strings.Contains(err.Error(), "cleanup rule") || h.eng.LastSeq() != before {
		t.Fatalf("create was turned on: %v", err)
	}
	if _, err := (flow.WorkstreamDefaults{FeatureFlag: create}).Canonical(); err == nil || !strings.Contains(err.Error(), "cleanup rule") {
		t.Fatalf("instance defaults turned create on: %v", err)
	}
	h.ok(h.eng.SetFeatureFlagSettings(ctx(), "operator", "", "default", flow.PartialFeatureFlagSettings{Create: flow.PartialFeatureFlagAction{Enabled: new(false), Environments: &[]string{"staging"}}}))
}

func TestFeatureFlagSettingsRefuseInvalidValuesAndOtherActors(t *testing.T) {
	h := featureFlagHarness(t, nil)
	for want, partial := range map[string]flow.PartialFeatureFlagSettings{
		"at must be one of":             {Read: flow.PartialFeatureFlagAction{At: new("backlog")}},
		"lists environment \"staging\"": {Read: flow.PartialFeatureFlagAction{Environments: &[]string{"staging", "staging"}}},
		"environment \"*\" must be":     {Change: flow.PartialFeatureFlagAction{Environments: &[]string{"*"}}},
		"needs at":                      {Archive: flow.PartialFeatureFlagAction{Enabled: new(true)}},
	} {
		refused(h, flow.CodeInvalid, want, func() (flow.Result, error) {
			return h.eng.SetFeatureFlagSettings(ctx(), "operator", "", "default", partial)
		})
	}
	read := flow.PartialFeatureFlagSettings{Read: flow.PartialFeatureFlagAction{Enabled: new(true), At: new(flow.FeatureFlagAtReleaseFinished)}}
	refused(h, flow.CodeForbidden, "owner or operator", func() (flow.Result, error) {
		return h.eng.SetFeatureFlagSettings(ctx(), "stranger", "", "default", read)
	})
	refused(h, flow.CodeForbidden, "a run token cannot manage workstream loops", func() (flow.Result, error) {
		return h.eng.SetFeatureFlagSettings(flow.WithRunGrant(ctx(), flow.RunGrant{RunID: "R1", Actor: "owner"}), "owner", "", "default", read)
	})
	h.ok(h.eng.SetFeatureFlagSettings(ctx(), "owner", "", "default", read))
}

func TestFeatureFlagProviderIsARegisteredCommandBoundByOnePublisher(t *testing.T) {
	h := featureFlagHarness(t, nil)
	refused(h, flow.CodeForbidden, "a run token cannot manage workstream loops", func() (flow.Result, error) {
		return h.eng.AddPublisher(flow.WithRunGrant(ctx(), flow.RunGrant{RunID: "R1", Actor: "owner"}), "owner", "", "default", flagProviderPublisher("flags"))
	})
	unregistered := flagProviderPublisher("flags")
	unregistered.Command = "my-flags"
	refused(h, flow.CodeInvalid, "command my-flags is not registered", func() (flow.Result, error) {
		return h.eng.AddPublisher(ctx(), "owner", "", "default", unregistered)
	})
	h.ok(h.eng.AddPublisher(ctx(), "owner", "", "default", flagProviderPublisher("flags")))
	refused(h, flow.CodeConflict, "already binds feature_flag provider acme-flags", func() (flow.Result, error) {
		return h.eng.AddPublisher(ctx(), "owner", "", "default", flagProviderPublisher("more-flags"))
	})
	h.ok(h.eng.PausePublisher(ctx(), "owner", "", "default", "flags"))
	refused(h, flow.CodeConflict, "already binds feature_flag provider acme-flags", func() (flow.Result, error) {
		return h.eng.AddPublisher(ctx(), "owner", "", "default", flagProviderPublisher("more-flags"))
	})
	if p := storedPublisher(h, "flags"); p == nil || p.Stage != flow.PublisherStageFeatureFlag || p.Command != "acme-flags" {
		t.Fatalf("stored provider = %+v", p)
	}
}

func TestFeatureFlagActionIsRefusedBeforeTheProviderIsCalled(t *testing.T) {
	h := featureFlagHarness(t, nil)
	fake := newFakeFeatureFlags(flow.FeatureFlagActions...)
	change := func(environment string) flow.FeatureFlagRequest {
		return flow.FeatureFlagRequest{Action: flow.FeatureFlagChange, IdempotencyKey: "I1-" + environment, Key: "export", Environment: environment, Change: turnOn()}
	}
	call := func(provider flow.FeatureFlagProvider, request flow.FeatureFlagRequest) flow.FeatureFlagResult {
		t.Helper()
		result, err := h.eng.CallWorkstreamFeatureFlag(ctx(), "operator", "", "default", provider, request, "s3cret", fake.run)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	refusals := []string{
		"no feature_flag provider is registered",
		"feature_flag change is off",
		"not allowed in environment \\\"production\\\"",
		"not allowed in environment \\\"\\\"",
		"provider other-flags is not the command bound",
	}
	if result := call(allFeatureFlagActions, change("staging")); result.Verdict != flow.VerdictFailed || !strings.Contains(result.Summary, "no feature_flag provider is registered") {
		t.Fatalf("result without a provider = %+v", result)
	}
	h.ok(h.eng.AddPublisher(ctx(), "owner", "", "default", flagProviderPublisher("flags")))
	provider := allFeatureFlagActions
	if result := call(provider, change("staging")); result.Succeeded() {
		t.Fatalf("an action left off ran: %+v", result)
	}
	h.ok(h.eng.SetFeatureFlagSettings(ctx(), "owner", "", "default", flow.PartialFeatureFlagSettings{
		Change: flow.PartialFeatureFlagAction{Enabled: new(true), At: new(flow.FeatureFlagAtReleaseFinished), Environments: &[]string{"staging"}},
		Read:   flow.PartialFeatureFlagAction{Enabled: new(true), At: new(flow.FeatureFlagAtReleaseFinished), Environments: &[]string{"staging"}},
	}))
	if result := call(provider, change("production")); result.Succeeded() || !strings.Contains(result.Summary, "production") {
		t.Fatalf("production was reached without being listed: %+v", result)
	}
	if result := call(provider, flow.FeatureFlagRequest{Action: flow.FeatureFlagRead, IdempotencyKey: "R1", Key: "export"}); result.Succeeded() {
		t.Fatalf("an action naming no environment ran: %+v", result)
	}
	other := provider
	other.Name = "other-flags"
	if result := call(other, change("staging")); result.Succeeded() {
		t.Fatalf("an unbound provider ran: %+v", result)
	}
	if len(fake.calls) != 0 {
		t.Fatalf("refused actions reached the provider: %+v", fake.calls)
	}
	recorded := refusedFeatureFlagEvents(h)
	if len(recorded) != len(refusals) {
		t.Fatalf("recorded refusals = %v", recorded)
	}
	for i, want := range refusals {
		if !strings.Contains(recorded[i], want) || strings.Contains(recorded[i], "s3cret") {
			t.Fatalf("refusal %d = %s, want %q", i, recorded[i], want)
		}
	}
	if result := call(provider, change("staging")); !result.Succeeded() || len(fake.calls) != 1 || fake.effects != 1 {
		t.Fatalf("permitted change = %+v calls %d", result, len(fake.calls))
	}
	h.ok(h.eng.PausePublisher(ctx(), "owner", "", "default", "flags"))
	if result := call(provider, change("staging")); result.Succeeded() || len(fake.calls) != 1 {
		t.Fatalf("a paused provider ran: %+v", result)
	}
	_, err := h.eng.CallWorkstreamFeatureFlag(flow.WithRunGrant(ctx(), flow.RunGrant{RunID: "R1", Actor: "owner"}), "owner", "", "default", provider, change("staging"), "s3cret", fake.run)
	if flow.CodeOf(err) != flow.CodeForbidden || len(fake.calls) != 1 {
		t.Fatalf("a run token ran a feature_flag action: %v", err)
	}
	h.eng = h.reload()
	if got := len(refusedFeatureFlagEvents(h)); got != len(refusals)+1 {
		t.Fatalf("replayed refusals = %d", got)
	}
}

func TestFeatureFlagRefusalHoldsWhenTheRequestIDIsReused(t *testing.T) {
	h := featureFlagHarness(t, nil)
	fake := newFakeFeatureFlags(flow.FeatureFlagActions...)
	provider := allFeatureFlagActions
	change := func(environment string) flow.FeatureFlagRequest {
		return flow.FeatureFlagRequest{Action: flow.FeatureFlagChange, IdempotencyKey: "I1-" + environment, Key: "export", Environment: environment, Change: turnOn()}
	}
	call := func(requestID string, request flow.FeatureFlagRequest) flow.FeatureFlagResult {
		t.Helper()
		result, err := h.eng.CallWorkstreamFeatureFlag(ctx(), "operator", requestID, "default", provider, request, "s3cret", fake.run)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	staging := func(environments ...string) flow.PartialFeatureFlagSettings {
		return flow.PartialFeatureFlagSettings{Change: flow.PartialFeatureFlagAction{Enabled: new(true), At: new(flow.FeatureFlagAtReleaseFinished), Environments: &environments}}
	}
	h.ok(h.eng.AddPublisher(ctx(), "owner", "", "default", flagProviderPublisher("flags")))
	if result := call("rq-off", change("staging")); result.Succeeded() {
		t.Fatalf("an action left off ran: %+v", result)
	}
	h.ok(h.eng.SetFeatureFlagSettings(ctx(), "owner", "", "default", staging("staging")))
	if result := call("rq-off", change("staging")); result.Succeeded() || !strings.Contains(result.Summary, "is off") {
		t.Fatalf("a retried off action ran: %+v", result)
	}
	if result := call("rq-prod", change("production")); result.Succeeded() {
		t.Fatalf("production was reached without being listed: %+v", result)
	}
	h.ok(h.eng.SetFeatureFlagSettings(ctx(), "owner", "", "default", staging("staging", "production")))
	if result := call("rq-prod", change("production")); result.Succeeded() || !strings.Contains(result.Summary, "production") {
		t.Fatalf("a retried production refusal ran: %+v", result)
	}
	h.ok(h.eng.PausePublisher(ctx(), "owner", "", "default", "flags"))
	if result := call("rq-paused", change("staging")); result.Succeeded() {
		t.Fatalf("a paused provider ran: %+v", result)
	}
	h.ok(h.eng.ResumePublisher(ctx(), "owner", "", "default", "flags"))
	if result := call("rq-paused", change("staging")); result.Succeeded() {
		t.Fatalf("a retried paused refusal ran: %+v", result)
	}
	if len(fake.calls) != 0 {
		t.Fatalf("retried refusals reached the provider: %+v", fake.calls)
	}
	if got := refusedFeatureFlagEvents(h); len(got) != 3 {
		t.Fatalf("retries recorded new refusals: %v", got)
	}
	h.ok(h.eng.SetFeatureFlagSettings(ctx(), "owner", "rq-settings", "default", staging("staging")))
	if _, err := h.eng.CallWorkstreamFeatureFlag(ctx(), "operator", "rq-settings", "default", provider, change("staging"), "s3cret", fake.run); err == nil || strings.Contains(err.Error(), "s3cret") || len(fake.calls) != 0 {
		t.Fatalf("a request ID from another operation reached the provider: %v calls %d", err, len(fake.calls))
	}
	for range 2 {
		if result := call("rq-ok", change("staging")); !result.Succeeded() {
			t.Fatalf("permitted change = %+v", result)
		}
	}
	if fake.effects != 1 {
		t.Fatalf("a repeated permitted request had %d effects", fake.effects)
	}
}
