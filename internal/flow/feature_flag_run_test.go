package flow_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/instance"
)

const featureFlagSecret = "s3cret-acme-flags-token"

const featureFlagProviderScript = `#!/bin/sh
set -eu
request=$(cat "$METRONOME_FEATURE_FLAG_REQUEST")
printf '%s\n' "$request" >> "$ACME_DIR/calls"
[ "${ACME_FLAGS_TOKEN:-}" = "` + featureFlagSecret + `" ] || { echo "no credential" >&2; exit 3; }
action=$(printf '%s' "$request" | sed -n 's/.*"action":"\([a-z]*\)".*/\1/p')
key=$(printf '%s' "$request" | sed -n 's/.*"idempotency_key":"\([^"]*\)".*/\1/p')
if ! grep -qxF "$key" "$ACME_DIR/seen" 2>/dev/null; then
	printf '%s\n' "$key" >> "$ACME_DIR/seen"
	echo effect >> "$ACME_DIR/effects"
fi
mode=$(cat "$ACME_DIR/mode" 2>/dev/null || echo done)
case "$mode" in
done) printf '{"action":"%s","verdict":"done","summary":"applied","state":"on"}' "$action" ;;
everyone) printf '{"action":"%s","verdict":"done","summary":"applied","state":"everyone"}' "$action" ;;
linked) printf '{"action":"%s","verdict":"done","summary":"applied","state":"on in staging","link":"https://flags.example.com/acme/new-checkout"}' "$action" ;;
refuse) printf '{"action":"%s","verdict":"failed","summary":"the provider refused the change"}' "$action" ;;
leak) printf '{"action":"%s","verdict":"done","summary":"used %s"}' "$action" "$ACME_FLAGS_TOKEN" ;;
garbage) printf '{"action":' ;;
mismatch) printf '{"action":"archive","verdict":"done","summary":"archived"}' ;;
slow) sleep 5 ;;
crash) echo "crashed holding $ACME_FLAGS_TOKEN" >&2; exit 4 ;;
esac > "$METRONOME_FEATURE_FLAG_FILE"
`

type featureFlagProvider struct {
	t       *testing.T
	h       *harness
	dir     string
	timeout time.Duration
}

func newFeatureFlagProvider(t *testing.T, settings flow.PartialFeatureFlagSettings) *featureFlagProvider {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the provider test command is a shell script")
	}
	registry, err := (instance.Config{
		Commands: []instance.RegisteredCommand{{Name: "acme-flags", Kind: "publish", Command: []string{"acme-flags"}, CredentialEnv: "ACME_FLAGS_TOKEN",
			Params: []instance.Parameter{{Name: "project", Pattern: "[a-z]+", Required: true}, {Name: "audiences", Pattern: ".+"}}}},
		Workstreams: []instance.Workstream{{Name: "default"}},
	}).LoopPolicy(nil)
	if err != nil {
		t.Fatal(err)
	}
	h := newHarness(t, func(cfg *flow.Config) { cfg.Loops = registry })
	h.ok(h.eng.SeedOwners(ctx(), "operator", map[string][]string{"default": {"owner"}}))
	spec := flagProviderPublisher("flags")
	spec.Params = map[string]string{"project": "web"}
	h.ok(h.eng.AddPublisher(ctx(), "owner", "", "default", spec))
	h.ok(h.eng.SetFeatureFlagSettings(ctx(), "owner", "", "default", settings))
	p := &featureFlagProvider{t: t, h: h, dir: t.TempDir(), timeout: 10 * time.Second}
	if err := os.WriteFile(filepath.Join(p.dir, "acme-flags"), []byte(featureFlagProviderScript), 0o700); err != nil {
		t.Fatal(err)
	}
	return p
}

func (p *featureFlagProvider) mode(mode string) {
	if err := os.WriteFile(filepath.Join(p.dir, "mode"), []byte(mode), 0o600); err != nil {
		p.t.Fatal(err)
	}
}

func (p *featureFlagProvider) command() func([]byte, string) ([]byte, error) {
	env := []string{"PATH=" + os.Getenv("PATH"), "ACME_DIR=" + p.dir, "ACME_FLAGS_TOKEN=stale-ambient-value"}
	return instance.FeatureFlagCommand(context.Background(), []string{filepath.Join(p.dir, "acme-flags")}, "ACME_FLAGS_TOKEN", env, p.timeout)
}

func (p *featureFlagProvider) run() int {
	p.t.Helper()
	provider := flow.FeatureFlagProvider{Name: "acme-flags", CredentialEnv: "ACME_FLAGS_TOKEN", Actions: flow.FeatureFlagActions}
	reported, err := p.h.eng.RunFeatureFlags(ctx(), "flags-loop", "default", provider, featureFlagSecret, p.command())
	if err != nil {
		p.t.Fatal(err)
	}
	return reported
}

func (p *featureFlagProvider) lines(name string) []string {
	data, _ := os.ReadFile(filepath.Join(p.dir, name))
	return strings.Fields(string(data))
}

func (p *featureFlagProvider) runs() map[string]flow.FeatureFlagRun {
	out := map[string]flow.FeatureFlagRun{}
	p.h.eng.View(func(s *flow.State) {
		for id, run := range s.FeatureFlagRuns {
			out[id] = *run
		}
	})
	return out
}

func (p *featureFlagProvider) openAsks(ask flow.AskType) []flow.Flag {
	var out []flow.Flag
	for _, f := range p.h.engFlags() {
		if !f.Closed && f.Ask == ask {
			out = append(out, f)
		}
	}
	return out
}

func (p *featureFlagProvider) item(ref string) {
	p.t.Helper()
	p.h.ok(p.h.eng.SyncBacklog(ctx(), "test", "", "", []flow.BacklogItem{{Ref: ref, Title: "Export " + ref, Owner: "pat", PredictedTier: intp(1), Rollout: &flow.RolloutPlan{Flag: "new-export"}}}))
}

// wantNoSecret checks the credential is absent from every event, the state (runs, asks, item views) and any extra text.
func (p *featureFlagProvider) wantNoSecret(extra ...string) {
	p.t.Helper()
	texts := extra
	for _, event := range p.h.eng.EventsAfter(0, 100000) {
		texts = append(texts, string(event.Data))
	}
	p.h.eng.View(func(s *flow.State) {
		state, err := json.Marshal(s)
		if err != nil {
			p.t.Fatal(err)
		}
		texts = append(texts, string(state))
	})
	for _, text := range texts {
		if strings.Contains(text, featureFlagSecret) {
			p.t.Fatalf("the credential leaked into %s", text)
		}
	}
}

func approveFeatureFlagItem(h *harness, id string, slices int) {
	h.t.Helper()
	h.ok(h.eng.StartPlan(ctx(), "test", "", "", id))
	var specs []flow.SliceSpec
	for i := range slices {
		specs = append(specs, flow.SliceSpec{Title: "slice " + string(rune('1'+i)), Repo: "acme/app", Approvers: []string{"rev"}})
	}
	h.ok(h.eng.ProposePlan(ctx(), "test", "", id, specs, ""))
	h.ok(h.eng.ApprovePlan(ctx(), "pat", "", id, intp(1)))
}

func TestFeatureFlagActionRunsTheRegisteredCommandAtItsWorkflowPoint(t *testing.T) {
	p := newFeatureFlagProvider(t, flow.PartialFeatureFlagSettings{
		Read:   flow.PartialFeatureFlagAction{Enabled: new(true), At: new(flow.FeatureFlagAtPlanApproved), Environments: &[]string{"staging"}},
		Change: flow.PartialFeatureFlagAction{Enabled: new(true), At: new(flow.FeatureFlagAtSliceMerged), Environments: &[]string{"staging"}},
	})
	if p.run() != 0 || len(p.runs()) != 0 {
		t.Fatal("an action ran before its workflow point")
	}
	p.item("ACME-1")
	approveFeatureFlagItem(p.h, "I1", 1)
	runs := p.runs()
	if len(runs) != 1 || runs["FF1"].Point != flow.FeatureFlagAtPlanApproved || runs["FF1"].Request.Action != flow.FeatureFlagRead || runs["FF1"].Result != nil {
		t.Fatalf("runs after plan approval = %+v", runs)
	}
	if p.run() != 1 {
		t.Fatal("the plan-approved read did not run")
	}
	calls := p.lines("calls")
	var request flow.FeatureFlagRequest
	if len(calls) != 1 || json.Unmarshal([]byte(calls[0]), &request) != nil {
		t.Fatalf("provider calls = %v", calls)
	}
	if request.Key != "new-export" || request.Project != "web" || request.Environment != "staging" || request.IdempotencyKey != fmt.Sprintf("metronome/default/I1/read/plan_approved/plan-%d/staging", p.h.item("I1").ProposalRevision) || p.h.item("I1").ProposalRevision == 0 {
		t.Fatalf("request = %+v", request)
	}
	read := p.runs()["FF1"]
	if read.Result == nil || !read.Result.Succeeded() || read.Result.State != "on" || read.ReportedBy != "flags-loop" || read.Provider != "acme-flags" || read.ReportedAt.IsZero() || read.QueuedBy == "" {
		t.Fatalf("recorded read = %+v", read)
	}
	reported := 0
	for _, event := range p.h.eng.EventsAfter(0, 100000) {
		if event.Type == flow.EvFeatureFlagReported {
			reported++
			if event.Actor != "flags-loop" || event.At.IsZero() || !strings.Contains(string(event.Data), `"provider":"acme-flags"`) {
				t.Fatalf("reported event = %+v %s", event, event.Data)
			}
		}
	}
	if reported != 1 {
		t.Fatalf("reported events = %d", reported)
	}
	p.h.ok(p.h.eng.PRMerged(ctx(), "github", "", p.h.claimAndApprove(), ""))
	if change := p.runs()["FF2"]; change.Point != flow.FeatureFlagAtSliceMerged || change.Occurrence != "I1.1" || change.Request.Change == nil || *change.Request.Change.On != true {
		t.Fatalf("merge queued %+v", change)
	}
	if p.run() != 1 || len(p.lines("calls")) != 2 || len(p.lines("effects")) != 2 {
		t.Fatalf("calls after merge = %v", p.lines("calls"))
	}
	p.h.ok(p.h.eng.Tick(ctx()))
	if p.run() != 0 || len(p.lines("calls")) != 2 || len(p.runs()) != 2 {
		t.Fatal("a reported action ran again on a later round")
	}
	p.wantNoSecret()
}

func TestFeatureFlagSliceStartedRunsOnlyAtASlicesFirstClaim(t *testing.T) {
	p := newFeatureFlagProvider(t, flow.PartialFeatureFlagSettings{
		Read: flow.PartialFeatureFlagAction{Enabled: new(true), At: new(flow.FeatureFlagAtSliceStarted), Environments: &[]string{"staging"}},
	})
	p.item("ACME-1")
	approveFeatureFlagItem(p.h, "I1", 1)
	first := p.h.claim("laptop")
	if runs := p.runs(); len(runs) != 1 || runs["FF1"].Point != flow.FeatureFlagAtSliceStarted || runs["FF1"].Occurrence != "I1.1" {
		t.Fatalf("runs after the first claim = %+v", runs)
	}
	p.h.ok(p.h.eng.SetFeatureFlagSettings(ctx(), "owner", "", "default", flow.PartialFeatureFlagSettings{
		Change: flow.PartialFeatureFlagAction{Enabled: new(true), At: new(flow.FeatureFlagAtSliceStarted), Environments: &[]string{"staging"}},
	}))
	p.h.ok(p.h.eng.ReleaseRun(ctx(), "laptop", "", first.RunID))
	p.h.claim("laptop")
	if runs := p.runs(); len(runs) != 1 {
		t.Fatalf("a later claim of the same slice queued an action: %+v", runs)
	}
}

func TestFeatureFlagAutoApprovedPlanIsKeyedByTheApprovedProposal(t *testing.T) {
	p := newFeatureFlagProvider(t, flow.PartialFeatureFlagSettings{
		Read: flow.PartialFeatureFlagAction{Enabled: new(true), At: new(flow.FeatureFlagAtPlanApproved), Environments: &[]string{"staging"}},
	})
	p.h.ok(p.h.eng.SetPlanGate(ctx(), "operator", "", "default", flow.PlanGate{Approval: "never"}))
	p.item("ACME-1")
	claim := claimGatePlan(p.h)
	grant, err := p.h.eng.RunGrant(claim.RunToken)
	if err != nil {
		t.Fatal(err)
	}
	p.h.ok(p.h.eng.ProposeRunPlan(flow.WithRunGrant(ctx(), grant), grant.Actor, "", claim.RunID, "I1", []flow.SliceSpec{{Title: "slice 1", Repo: "acme/app", Approvers: []string{"rev"}}}, nil))
	revision := p.h.item("I1").ProposalRevision
	if p.h.item("I1").AutoApproval == nil || revision == 0 {
		t.Fatalf("the proposal was not approved automatically: %+v", p.h.item("I1"))
	}
	runs := p.runs()
	if len(runs) != 1 || runs["FF1"].Occurrence != fmt.Sprintf("plan-%d", revision) {
		t.Fatalf("runs after the automatic approval of revision %d = %+v", revision, runs)
	}
	if p.run() != 1 || len(p.lines("calls")) != 1 || !strings.Contains(p.lines("calls")[0], fmt.Sprintf("/read/plan_approved/plan-%d/", revision)) {
		t.Fatalf("provider calls = %v", p.lines("calls"))
	}
}

func TestFeatureFlagLegacyDeployStageRunsNothingWhileTheDeployFinishedPointRuns(t *testing.T) {
	legacy := flow.StageDeploy
	p := newFeatureFlagProvider(t, flow.PartialFeatureFlagSettings{
		Read:   flow.PartialFeatureFlagAction{Enabled: new(true), At: &legacy, Environments: &[]string{"staging"}},
		Change: flow.PartialFeatureFlagAction{Enabled: new(true), At: &legacy, Environments: &[]string{"staging"}},
	})
	p.h.ok(p.h.eng.SetReleaseSettings(ctx(), "operator", "", "default", flow.PartialReleaseSettings{Deploy: new(true)}))
	deploy := func(ref, id string) {
		t.Helper()
		p.item(ref)
		approveFeatureFlagItem(p.h, id, 1)
		p.h.ok(p.h.eng.PRMerged(ctx(), "github", "", p.h.claimAndApprove(), ""))
		if got := p.h.itemStatus(id); got != flow.ItemDeploying {
			t.Fatalf("%s is %s, want deploying", id, got)
		}
		p.h.ok(p.h.eng.RecordDeploy(ctx(), "pat", "", id, "", ""))
	}
	deploy("ACME-1", "I1")
	if p.run() != 0 || len(p.runs()) != 0 || len(p.lines("calls")) != 0 {
		t.Fatalf("read and change at the stage name deploy ran at a deploy: runs %+v calls %v", p.runs(), p.lines("calls"))
	}
	p.h.ok(p.h.eng.SetFeatureFlagSettings(ctx(), "owner", "", "default", flow.PartialFeatureFlagSettings{Read: flow.PartialFeatureFlagAction{At: new(flow.FeatureFlagAtDeployFinished)}}))
	deploy("ACME-2", "I2")
	runs := p.runs()
	if len(runs) != 1 || runs["FF1"].Point != flow.FeatureFlagAtDeployFinished || runs["FF1"].ItemID != "I2" || runs["FF1"].Request.Action != flow.FeatureFlagRead {
		t.Fatalf("runs after the deploy_finished deploy = %+v", runs)
	}
	if p.run() != 1 || len(p.lines("calls")) != 1 || !strings.Contains(p.lines("calls")[0], "/read/deploy_finished/") {
		t.Fatalf("the deploy_finished read did not reach the provider: %v", p.lines("calls"))
	}
	p.wantNoSecret()
}

func TestFeatureFlagConfirmFirstAsksAPersonBeforeTheProviderIsCalled(t *testing.T) {
	p := newFeatureFlagProvider(t, flow.PartialFeatureFlagSettings{
		Change: flow.PartialFeatureFlagAction{Enabled: new(true), At: new(flow.FeatureFlagAtPlanApproved), Environments: &[]string{"staging", "production"}},
	})
	p.item("ACME-1")
	approveFeatureFlagItem(p.h, "I1", 1)
	asks := p.openAsks(flow.AskDecide)
	if len(asks) != 1 || asks[0].Owner != "pat" || asks[0].Subject.ID != "I1" || !strings.Contains(asks[0].Question, "production") {
		t.Fatalf("production change asks = %+v", asks)
	}
	if p.run() != 1 || len(p.lines("calls")) != 1 || !strings.Contains(p.lines("calls")[0], `"environment":"staging"`) {
		t.Fatalf("calls before confirmation = %v", p.lines("calls"))
	}
	p.h.ok(p.h.eng.AddCollaborator(ctx(), "owner", "", "default", "pat"))
	p.h.cfg.SignIn = true
	p.h.eng = p.h.reload()
	_, err := p.h.eng.ResolveFlag(ctx(), "owner", "", asks[0].ID, "Confirm")
	wantCode(t, err, flow.CodeForbidden)
	p.h.ok(p.h.eng.ResolveFlag(ctx(), "pat", "", asks[0].ID, "Confirm"))
	p.h.cfg.SignIn = false
	p.h.eng = p.h.reload()
	if p.run() != 1 || len(p.lines("calls")) != 2 {
		t.Fatalf("the confirmed production change did not run: %v", p.lines("calls"))
	}
	if prod := p.runs()["FF2"]; !prod.Result.Succeeded() || prod.ConfirmedBy != "pat" || prod.Request.Environment != "production" {
		t.Fatalf("confirmed run = %+v", prod)
	}

	p.h.ok(p.h.eng.SetFeatureFlagSettings(ctx(), "owner", "", "default", flow.PartialFeatureFlagSettings{Change: flow.PartialFeatureFlagAction{Confirm: new(false)}}))
	p.item("ACME-2")
	approveFeatureFlagItem(p.h, "I2", 1)
	if len(p.openAsks(flow.AskDecide)) != 0 || p.run() != 2 || len(p.lines("calls")) != 4 {
		t.Fatalf("with confirm turned off explicitly a person was asked: calls %v", p.lines("calls"))
	}

	p.h.ok(p.h.eng.SetFeatureFlagSettings(ctx(), "owner", "", "default", flow.PartialFeatureFlagSettings{Change: flow.PartialFeatureFlagAction{Confirm: new(true), Environments: &[]string{"staging"}}}))
	p.item("ACME-3")
	approveFeatureFlagItem(p.h, "I3", 1)
	asks = p.openAsks(flow.AskDecide)
	if len(asks) != 1 || p.run() != 0 {
		t.Fatalf("confirm on did not hold the staging change: %+v", asks)
	}
	p.h.ok(p.h.eng.ResolveFlag(ctx(), "pat", "", asks[0].ID, "No, wait"))
	if p.run() != 1 || len(p.lines("calls")) != 4 {
		t.Fatal("a declined change reached the provider")
	}
	if declined := p.runs()["FF5"]; declined.Result.Succeeded() || !strings.Contains(declined.Result.Summary, "not confirmed") || len(p.openAsks(flow.AskDecide)) != 1 {
		t.Fatalf("declined run = %+v", declined)
	}
	p.wantNoSecret()
}

func TestFeatureFlagDependentsWaitHoldsDependentWorkUntilTheActionReports(t *testing.T) {
	for _, wait := range []bool{true, false} {
		p := newFeatureFlagProvider(t, flow.PartialFeatureFlagSettings{
			Read: flow.PartialFeatureFlagAction{Enabled: new(true), At: new(flow.FeatureFlagAtPlanApproved), Environments: &[]string{"staging"}, DependentsWait: new(wait)},
		})
		p.item("ACME-1")
		approveFeatureFlagItem(p.h, "I1", 1)
		_, err := p.h.eng.Claim(ctx(), "laptop", "", "laptop", "", "")
		if !wait {
			if err != nil {
				t.Fatalf("dependent work waited with dependents_wait off: %v", err)
			}
			continue
		}
		if flow.CodeOf(err) != flow.CodeNoWork {
			t.Fatalf("a slice was claimed while its feature_flag action was pending: %v", err)
		}
		_, err = p.h.eng.Claim(ctx(), "laptop", "", "laptop", "", "I1.1")
		if flow.CodeOf(err) != flow.CodeConflict || !strings.Contains(err.Error(), "held: waiting for feature_flag FF1 read") {
			t.Fatalf("the slice was claimed by ID while its feature_flag action was pending: %v", err)
		}
		var held flow.Slice
		p.h.eng.View(func(s *flow.State) { held = s.SliceView("I1.1") })
		if len(held.WaitsOnItems) != 0 || !strings.Contains(held.FeatureFlagHold, "waiting for feature_flag FF1 read") {
			t.Fatalf("held slice shows waits on items %+v, feature_flag hold %q", held.WaitsOnItems, held.FeatureFlagHold)
		}
		p.h.ok(p.h.eng.PausePublisher(ctx(), "owner", "", "default", "flags"))
		p.h.eng.View(func(s *flow.State) { held = s.SliceView("I1.1") })
		if held.FeatureFlagHold != "" {
			t.Fatalf("a paused provider still holds dependent work: %q", held.FeatureFlagHold)
		}
		p.h.ok(p.h.eng.ResumePublisher(ctx(), "owner", "", "default", "flags"))
		p.run()
		claim := p.h.claim("laptop")
		var brief api.Brief
		p.h.eng.View(func(s *flow.State) {
			brief = api.ExecutionBrief(claim, s.SliceView(claim.SliceID), nil, s.ItemView("I1"), s.Runs[claim.RunID].History)
		})
		text, err := json.Marshal(brief)
		if err != nil {
			t.Fatal(err)
		}
		p.wantNoSecret(string(text))
	}
}

func TestFeatureFlagGateIsCheckedAgainBeforeEachCallInARound(t *testing.T) {
	p := newFeatureFlagProvider(t, flow.PartialFeatureFlagSettings{
		Change: flow.PartialFeatureFlagAction{Enabled: new(true), At: new(flow.FeatureFlagAtPlanApproved), Environments: &[]string{"staging"}},
	})
	for _, id := range []string{"I1", "I2"} {
		p.item("ACME-" + id[1:])
		approveFeatureFlagItem(p.h, id, 1)
	}
	if len(p.runs()) != 2 {
		t.Fatalf("queued runs = %+v", p.runs())
	}
	command, calls := p.command(), 0
	turnOff := func(request []byte, credential string) ([]byte, error) {
		calls++
		p.h.ok(p.h.eng.SetFeatureFlagSettings(ctx(), "owner", "", "default", flow.PartialFeatureFlagSettings{Change: flow.PartialFeatureFlagAction{Enabled: new(false)}}))
		return command(request, credential)
	}
	provider := flow.FeatureFlagProvider{Name: "acme-flags", CredentialEnv: "ACME_FLAGS_TOKEN", Actions: flow.FeatureFlagActions}
	if reported, err := p.h.eng.RunFeatureFlags(ctx(), "flags-loop", "default", provider, featureFlagSecret, turnOff); err != nil || reported != 2 {
		t.Fatalf("round reported %d: %v", reported, err)
	}
	if second := p.runs()["FF2"]; calls != 1 || len(p.lines("calls")) != 1 || !strings.Contains(second.Refused, "is off") || second.Result.Succeeded() {
		t.Fatalf("an action switched off mid-round reached the provider: %d calls, %+v", calls, second)
	}
}

func TestFeatureFlagActionRunsOnceAcrossRetriesAndRestarts(t *testing.T) {
	p := newFeatureFlagProvider(t, flow.PartialFeatureFlagSettings{
		Change: flow.PartialFeatureFlagAction{Enabled: new(true), At: new(flow.FeatureFlagAtPlanApproved), Environments: &[]string{"staging"}},
	})
	p.item("ACME-1")
	approveFeatureFlagItem(p.h, "I1", 1)
	queued := p.runs()["FF1"]
	provider := flow.FeatureFlagProvider{Name: "acme-flags", CredentialEnv: "ACME_FLAGS_TOKEN", Actions: flow.FeatureFlagActions}
	cancelled, cancel := context.WithCancel(ctx())
	cancel()
	if _, err := p.h.eng.RunFeatureFlags(cancelled, "flags-loop", "default", provider, featureFlagSecret, p.command()); err == nil || p.runs()["FF1"].Result != nil {
		t.Fatalf("a cancelled round reported %+v: %v", p.runs()["FF1"].Result, err)
	}
	if first := flow.CallFeatureFlag(provider, queued.Request, featureFlagSecret, p.command()); !first.Succeeded() {
		t.Fatalf("first call = %+v", first)
	}
	p.h.eng = p.h.reload()
	if p.run() != 1 || len(p.lines("calls")) != 3 || len(p.lines("effects")) != 1 {
		t.Fatalf("the run interrupted before its report had %d calls and %d effects", len(p.lines("calls")), len(p.lines("effects")))
	}
	before := len(p.h.eng.EventsAfter(0, 100000))
	result := p.runs()["FF1"].Result
	replayed := p.h.ok(p.h.eng.ReportFeatureFlag(ctx(), "flags-loop", "metronome-feature-flag-FF1-report", "FF1", "acme-flags", *result, ""))
	if !replayed.Duplicate {
		t.Fatal("a retried report was not replayed by its request ID")
	}
	_, err := p.h.eng.ReportFeatureFlag(ctx(), "flags-loop", "another-request", "FF1", "acme-flags", *result, "")
	wantCode(t, err, flow.CodeConflict)
	p.h.eng = p.h.reload()
	for range 3 {
		p.h.ok(p.h.eng.Tick(ctx()))
		p.run()
	}
	if after := len(p.h.eng.EventsAfter(0, 100000)); after != before || len(p.runs()) != 1 || len(p.lines("effects")) != 1 {
		t.Fatalf("retries and restarts added %d events and %d effects", after-before, len(p.lines("effects")))
	}
}

func TestFeatureFlagFailureRaisesOneAskToTheOwner(t *testing.T) {
	p := newFeatureFlagProvider(t, flow.PartialFeatureFlagSettings{
		Change: flow.PartialFeatureFlagAction{Enabled: new(true), At: new(flow.FeatureFlagAtPlanApproved), Environments: &[]string{"staging"}},
	})
	p.timeout = time.Second
	modes := []struct{ mode, summary string }{
		{"refuse", "the provider refused the change"},
		{"garbage", "unreadable result"},
		{"mismatch", "result for another action"},
		{"slow", "timed out"},
		{"crash", "exit status 4"},
		{"leak", "holding its credential"},
		{"gate", "is off for this workstream"},
	}
	for i, c := range modes {
		ref := "ACME-" + string(rune('1'+i))
		p.item(ref)
		id := "I" + string(rune('1'+i))
		approveFeatureFlagItem(p.h, id, 1)
		p.mode(c.mode)
		if c.mode == "gate" {
			p.h.ok(p.h.eng.SetFeatureFlagSettings(ctx(), "owner", "", "default", flow.PartialFeatureFlagSettings{Change: flow.PartialFeatureFlagAction{Enabled: new(false)}}))
		}
		calls := len(p.lines("calls"))
		if p.run() != 1 {
			t.Fatalf("%s: nothing ran", c.mode)
		}
		var run flow.FeatureFlagRun
		for _, r := range p.runs() {
			if r.ItemID == id {
				run = r
			}
		}
		if run.Result == nil || run.Result.Succeeded() || !strings.Contains(run.Result.Summary, c.summary) || run.FailureFlag == "" {
			t.Fatalf("%s: recorded %+v", c.mode, run.Result)
		}
		if c.mode == "gate" && len(p.lines("calls")) != calls {
			t.Fatal("a refused action reached the provider")
		}
		var asks []flow.Flag
		for _, f := range p.openAsks(flow.AskDecide) {
			if f.Subject.ID == id {
				asks = append(asks, f)
			}
		}
		if len(asks) != 1 || asks[0].ID != run.FailureFlag || asks[0].Owner != "pat" || !strings.Contains(asks[0].Question, c.summary) {
			t.Fatalf("%s: asks = %+v", c.mode, asks)
		}
	}
	asks := len(p.openAsks(flow.AskDecide))
	p.h.eng = p.h.reload()
	p.run()
	for id := range p.runs() {
		_, err := p.h.eng.ReportFeatureFlag(ctx(), "flags-loop", "", id, "acme-flags", flow.FeatureFlagResult{Action: flow.FeatureFlagChange, Verdict: flow.VerdictFailed, Summary: "again"}, "")
		wantCode(t, err, flow.CodeConflict)
	}
	if got := len(p.openAsks(flow.AskDecide)); got != asks || asks != len(modes) {
		t.Fatalf("repeats changed the asks from %d to %d", asks, got)
	}
	refused := 0
	for _, run := range p.runs() {
		if run.Refused != "" {
			refused++
			if !strings.Contains(run.Refused, "is off") {
				t.Fatalf("refusal = %q", run.Refused)
			}
		}
	}
	if refused != 1 {
		t.Fatalf("refused runs = %d", refused)
	}
	p.wantNoSecret()
}

// confirmFirstItem queues a confirm-first change at I1's plan approval and returns its pending confirm ask.
func confirmFirstItem(t *testing.T, configure func(p *featureFlagProvider)) (*featureFlagProvider, flow.Flag) {
	t.Helper()
	p := newFeatureFlagProvider(t, flow.PartialFeatureFlagSettings{
		Change: flow.PartialFeatureFlagAction{Enabled: new(true), At: new(flow.FeatureFlagAtPlanApproved), Environments: &[]string{"staging"}, Confirm: new(true)},
	})
	if configure != nil {
		configure(p)
	}
	p.item("ACME-1")
	approveFeatureFlagItem(p.h, "I1", 1)
	asks := p.openAsks(flow.AskDecide)
	if len(asks) != 1 || p.runs()["FF1"].ConfirmFlag != asks[0].ID {
		t.Fatalf("confirm asks = %+v, runs = %+v", asks, p.runs())
	}
	return p, asks[0]
}

// wantConfirmationPending checks FF1 still waits on its open ask: nothing ran, nothing was declined, no failure ask.
func (p *featureFlagProvider) wantConfirmationPending(ask flow.Flag) {
	p.t.Helper()
	if p.run() != 0 || len(p.lines("calls")) != 0 {
		p.t.Fatalf("an unconfirmed action reached the provider: %v", p.lines("calls"))
	}
	run := p.runs()["FF1"]
	if run.Result != nil || run.ConfirmedBy != "" || run.FailureFlag != "" {
		p.t.Fatalf("the pending action was recorded: %+v", run)
	}
	confirms := map[string]bool{}
	for _, r := range p.runs() {
		confirms[r.ConfirmFlag] = true
	}
	open := false
	for _, f := range p.openAsks(flow.AskDecide) {
		open = open || f.ID == ask.ID
		if !confirms[f.ID] {
			p.t.Fatalf("an ask other than a confirmation was raised: %+v", f)
		}
	}
	if !open {
		p.t.Fatalf("the confirm ask %s was closed: %+v", ask.ID, p.h.engFlags())
	}
}

// wantConfirmedRun answers the pending ask confirm and checks the action then runs exactly once.
func (p *featureFlagProvider) wantConfirmedRun(ask flow.Flag) {
	p.t.Helper()
	p.h.ok(p.h.eng.ResolveFlag(ctx(), "pat", "", ask.ID, "confirm"))
	p.run()
	if run := p.runs()["FF1"]; run.Result == nil || !run.Result.Succeeded() || run.ConfirmedBy != "pat" || len(p.lines("effects")) != 1 {
		p.t.Fatalf("the confirmed action = %+v, effects %v", run, p.lines("effects"))
	}
	p.wantNoSecret()
}

func TestFeatureFlagConfirmationStaysPendingWhenADeployIsRecordedByHand(t *testing.T) {
	p, ask := confirmFirstItem(t, func(p *featureFlagProvider) {
		p.h.ok(p.h.eng.SetReleaseSettings(ctx(), "operator", "", "default", flow.PartialReleaseSettings{Deploy: new(true)}))
	})
	p.h.ok(p.h.eng.PRMerged(ctx(), "github", "", p.h.claimAndApprove(), ""))
	if got := p.h.itemStatus("I1"); got != flow.ItemDeploying {
		t.Fatalf("I1 is %s, want deploying", got)
	}
	p.h.ok(p.h.eng.RecordDeploy(ctx(), "pat", "", "I1", "", ""))
	p.wantConfirmationPending(ask)
	p.wantConfirmedRun(ask)
}

func TestFeatureFlagConfirmationStaysPendingWhenAReleaseIsSignedOff(t *testing.T) {
	p, ask := confirmFirstItem(t, func(p *featureFlagProvider) { p.h.finishAt(flow.ReleaseFinishRelease) })
	p.h.sharedRelease(checkoutRollout, "I1")
	p.h.mergeItem("I1", 30)
	if it := p.h.item("I1"); it.Status != flow.ItemAwaitingRelease || it.PlannedRelease != "REL1" {
		t.Fatalf("I1 = %s in %q, want it waiting on REL1", it.Status, it.PlannedRelease)
	}
	p.h.ok(p.h.eng.Tick(ctx()))
	p.h.rolloutThroughStep(3)
	wantEventTypes(t, p.h.ok(p.h.eng.SignOffPlannedRelease(ctx(), "grace", "", "REL1", "conversion is up", "")), flow.EvPlannedReleaseSignedOff, flow.EvReleaseDone)
	p.h.wantDone("I1")
	p.wantConfirmationPending(ask)
	p.wantConfirmedRun(ask)
}

// wantStoppedAsPlanWithdrawn checks FF1 was stopped without reaching the provider, its confirm ask closed, and no ask left.
func (p *featureFlagProvider) wantStoppedAsPlanWithdrawn(ask flow.Flag) {
	p.t.Helper()
	if p.run() != 0 || len(p.lines("calls")) != 0 || len(p.lines("effects")) != 0 {
		p.t.Fatalf("a withdrawn plan's action reached the provider: %v", p.lines("calls"))
	}
	run := p.runs()["FF1"]
	if run.Result == nil || run.Result.Succeeded() || !strings.Contains(run.Result.Summary, "the plan it was queued for was withdrawn") || run.ConfirmedBy != "" || run.FailureFlag != "" {
		p.t.Fatalf("the withdrawn plan's action = %+v", run.Result)
	}
	for _, f := range p.h.engFlags() {
		if f.ID == ask.ID && (!f.Closed || f.Answer != "plan withdrawn") {
			p.t.Fatalf("the confirm ask = %+v", f)
		}
	}
	if asks := p.openAsks(flow.AskDecide); len(asks) != 0 {
		p.t.Fatalf("withdrawing the plan left or raised asks %+v", asks)
	}
	if n := p.reportedEvents(); n != 1 {
		p.t.Fatalf("reported events = %d, want one", n)
	}
	p.wantNoSecret()
}

func TestFeatureFlagConfirmationStopsWhenThePlanIsSentBackAndTheItemCanBePlannedAgain(t *testing.T) {
	p, ask := confirmFirstItem(t, nil)
	p.h.ok(p.h.eng.SendBackPlan(ctx(), "pat", "", "I1", "Needs more detail"))
	p.wantStoppedAsPlanWithdrawn(ask)
	// The item is claimable for planning again: no ask on it blocks the claim, and the next approval queues its own action.
	p.h.ok(p.h.eng.ClaimPlan(ctx(), "planner", "", "laptop", "", "I1"))
	p.h.ok(p.h.eng.ProposePlan(ctx(), "planner", "", "I1", []flow.SliceSpec{{Title: "slice 1", Repo: "acme/app", Approvers: []string{"rev"}}}, ""))
	p.h.ok(p.h.eng.ApprovePlan(ctx(), "pat", "", "I1", intp(1)))
	second := p.runs()["FF2"]
	if len(p.runs()) != 2 || second.ConfirmFlag == "" || second.Result != nil {
		t.Fatalf("the second approval did not queue its own confirmed action: %+v", p.runs())
	}
	p.wantNoSecret()
}

func TestFeatureFlagConfirmedActionNotYetRunStopsWhenThePlanIsSentBack(t *testing.T) {
	p, ask := confirmFirstItem(t, nil)
	p.h.ok(p.h.eng.ResolveFlag(ctx(), "pat", "", ask.ID, "confirm"))
	p.h.ok(p.h.eng.SendBackPlan(ctx(), "pat", "", "I1", "Needs more detail"))
	run := p.runs()["FF1"]
	if run.Result == nil || run.Result.Succeeded() || !strings.Contains(run.Result.Summary, "withdrawn") || p.run() != 0 || len(p.lines("calls")) != 0 {
		t.Fatalf("the confirmed action of a withdrawn plan = %+v, calls %v", run.Result, p.lines("calls"))
	}
}

func TestFeatureFlagConfirmationOfAnotherPointSurvivesAPlanSendBack(t *testing.T) {
	p := newFeatureFlagProvider(t, flow.PartialFeatureFlagSettings{
		Change: flow.PartialFeatureFlagAction{Enabled: new(true), At: new(flow.FeatureFlagAtSliceMerged), Environments: &[]string{"staging"}, Confirm: new(true)},
	})
	p.item("ACME-1")
	approveFeatureFlagItem(p.h, "I1", 1)
	if len(p.runs()) != 0 {
		t.Fatalf("approval queued %+v", p.runs())
	}
	p.h.ok(p.h.eng.SendBackPlan(ctx(), "pat", "", "I1", "Needs more detail"))
	if len(p.runs()) != 0 || p.reportedEvents() != 0 {
		t.Fatalf("a send-back touched actions of another point: %+v", p.runs())
	}
}

func TestFeatureFlagConfirmationStopsAsDroppedWhenTheItemIsDropped(t *testing.T) {
	for name, drop := range map[string]func(p *featureFlagProvider){
		"slice": func(p *featureFlagProvider) { p.h.ok(p.h.eng.DropSlice(ctx(), "pat", "", "I1.1", "not needed")) },
	} {
		t.Run(name, func(t *testing.T) {
			p, ask := confirmFirstItem(t, nil)
			drop(p)
			if got := p.h.itemStatus("I1"); got != flow.ItemDropped {
				t.Fatalf("I1 is %s, want dropped", got)
			}
			if p.run() != 0 || len(p.lines("calls")) != 0 {
				t.Fatalf("a dropped item's action reached the provider: %v", p.lines("calls"))
			}
			run := p.runs()["FF1"]
			if run.Result == nil || run.Result.Succeeded() || !strings.Contains(run.Result.Summary, "item I1 was dropped") ||
				strings.Contains(run.Result.Summary, "declined") || run.ConfirmedBy != "" || run.FailureFlag != "" {
				t.Fatalf("the dropped action = %+v", run.Result)
			}
			for _, f := range p.h.engFlags() {
				if f.ID == ask.ID && (!f.Closed || f.Answer != "item dropped") {
					t.Fatalf("the confirm ask = %+v", f)
				}
			}
			if asks := p.openAsks(flow.AskDecide); len(asks) != 0 {
				t.Fatalf("dropping the item raised asks %+v", asks)
			}
			reported := 0
			for _, event := range p.h.eng.EventsAfter(0, 100000) {
				if event.Type == flow.EvFeatureFlagReported {
					reported++
				}
			}
			if reported != 1 {
				t.Fatalf("reported events = %d, want one", reported)
			}
			p.h.ok(p.h.eng.Tick(ctx()))
			if p.run() != 0 || len(p.lines("calls")) != 0 {
				t.Fatal("a stopped action ran on a later round")
			}
			p.wantNoSecret()
		})
	}
}

func queueUnconfirmedFeatureFlag(t *testing.T) *featureFlagProvider {
	t.Helper()
	p := newFeatureFlagProvider(t, flow.PartialFeatureFlagSettings{
		Change: flow.PartialFeatureFlagAction{Enabled: new(true), At: new(flow.FeatureFlagAtPlanApproved), Environments: &[]string{"staging"}, Confirm: new(false)},
	})
	p.item("ACME-1")
	approveFeatureFlagItem(p.h, "I1", 1)
	if run := p.runs()["FF1"]; run.ConfirmFlag != "" || run.Result != nil {
		t.Fatalf("queued action = %+v", run)
	}
	return p
}

func (p *featureFlagProvider) reportedEvents() int {
	reported := 0
	for _, event := range p.h.eng.EventsAfter(0, 100000) {
		if event.Type == flow.EvFeatureFlagReported {
			reported++
		}
	}
	return reported
}

func (p *featureFlagProvider) wantStoppedAsDropped() {
	p.t.Helper()
	p.h.ok(p.h.eng.DropSlice(ctx(), "pat", "", "I1.1", "not needed"))
	if got := p.h.itemStatus("I1"); got != flow.ItemDropped {
		p.t.Fatalf("I1 is %s, want dropped", got)
	}
	if p.run() != 0 || len(p.lines("calls")) != 0 || len(p.lines("effects")) != 0 {
		p.t.Fatalf("a dropped item's action reached the provider: %v", p.lines("calls"))
	}
	run := p.runs()["FF1"]
	if run.Result == nil || run.Result.Succeeded() || !strings.Contains(run.Result.Summary, "item I1 was dropped") || run.FailureFlag != "" {
		p.t.Fatalf("the dropped action = %+v", run.Result)
	}
	if asks := p.openAsks(flow.AskDecide); len(asks) != 0 {
		p.t.Fatalf("dropping the item left or raised asks %+v", asks)
	}
	if n := p.reportedEvents(); n != 1 {
		p.t.Fatalf("reported events = %d, want one", n)
	}
	p.h.ok(p.h.eng.Tick(ctx()))
	if p.run() != 0 || len(p.lines("calls")) != 0 {
		p.t.Fatal("a stopped action ran on a later round")
	}
	p.wantNoSecret()
}

func TestFeatureFlagActionNeedingNoConfirmationStopsWhenItsItemIsDropped(t *testing.T) {
	queueUnconfirmedFeatureFlag(t).wantStoppedAsDropped()
}

func TestFeatureFlagConfirmedActionNotYetRunStopsWhenItsItemIsDropped(t *testing.T) {
	p, ask := confirmFirstItem(t, nil)
	p.h.ok(p.h.eng.ResolveFlag(ctx(), "pat", "", ask.ID, "confirm"))
	if run := p.runs()["FF1"]; run.Result != nil || run.ConfirmFlag != ask.ID {
		t.Fatalf("the confirmed action reported before it ran: %+v", run)
	}
	p.wantStoppedAsDropped()
}

func TestFeatureFlagActionAlreadyCallingItsProviderReportsWhenItsItemIsDropped(t *testing.T) {
	p := queueUnconfirmedFeatureFlag(t)
	command := p.command()
	dropMidCall := func(request []byte, credential string) ([]byte, error) {
		p.h.ok(p.h.eng.DropSlice(ctx(), "pat", "", "I1.1", "not needed"))
		if run := p.runs()["FF1"]; run.Result != nil {
			t.Fatalf("dropping the item stopped an action its provider had started: %+v", run.Result)
		}
		return command(request, credential)
	}
	provider := flow.FeatureFlagProvider{Name: "acme-flags", CredentialEnv: "ACME_FLAGS_TOKEN", Actions: flow.FeatureFlagActions}
	if reported, err := p.h.eng.RunFeatureFlags(ctx(), "flags-loop", "default", provider, featureFlagSecret, dropMidCall); err != nil || reported != 1 {
		t.Fatalf("round reported %d: %v", reported, err)
	}
	if got := p.h.itemStatus("I1"); got != flow.ItemDropped {
		t.Fatalf("I1 is %s, want dropped", got)
	}
	run := p.runs()["FF1"]
	if run.Result == nil || !run.Result.Succeeded() || run.Result.Summary != "applied" || run.Provider != "acme-flags" {
		t.Fatalf("the started action reported %+v, want the provider's own result", run.Result)
	}
	if len(p.lines("calls")) != 1 || len(p.lines("effects")) != 1 || p.reportedEvents() != 1 {
		t.Fatalf("calls %v, effects %v, reported events %d", p.lines("calls"), p.lines("effects"), p.reportedEvents())
	}
	p.h.ok(p.h.eng.Tick(ctx()))
	if p.run() != 0 || len(p.lines("calls")) != 1 {
		t.Fatal("a reported action ran again")
	}
	p.wantNoSecret()
}

func TestFeatureFlagConfirmFirstActionNeverRunsWithoutConfirm(t *testing.T) {
	for _, c := range []struct {
		name, answer, summary string
		drop                  bool
	}{
		{name: "confirm", answer: "confirm"},
		{name: "decline", answer: "No, wait", summary: "declined by pat"},
		{name: "confirm-like", answer: "confirmed", summary: "declined by pat"},
		{name: "drop", drop: true, summary: "item I1 was dropped"},
	} {
		t.Run(c.name, func(t *testing.T) {
			p, ask := confirmFirstItem(t, nil)
			if p.run() != 0 || len(p.lines("calls")) != 0 {
				t.Fatal("the action ran before anyone answered")
			}
			if c.drop {
				p.h.ok(p.h.eng.DropSlice(ctx(), "pat", "", "I1.1", "not needed"))
			} else {
				p.h.ok(p.h.eng.ResolveFlag(ctx(), "pat", "", ask.ID, c.answer))
			}
			p.run()
			run := p.runs()["FF1"]
			if c.summary == "" {
				if len(p.lines("calls")) != 1 || !run.Result.Succeeded() || run.ConfirmedBy != "pat" {
					t.Fatalf("the confirmed action = %+v, calls %v", run, p.lines("calls"))
				}
				return
			}
			if len(p.lines("calls")) != 0 || run.Result == nil || run.Result.Succeeded() || run.ConfirmedBy != "" || !strings.Contains(run.Result.Summary, c.summary) {
				t.Fatalf("an action answered %q = %+v, calls %v", c.answer, run.Result, p.lines("calls"))
			}
			p.wantNoSecret()
		})
	}
}

func TestFeatureFlagUnsummarisedReadRaisesOneConfirmationForTheStep(t *testing.T) {
	p := newFeatureFlagProvider(t, flow.PartialFeatureFlagSettings{
		Read: flow.PartialFeatureFlagAction{Enabled: new(true), At: new(flow.FeatureFlagAtPlanApproved), Environments: &[]string{"staging", "production"}},
	})
	fake := newFakeFeatureFlags(flow.FeatureFlagActions...)
	fake.foreign["new-export"] = true
	runFake := func() int {
		reported, err := p.h.eng.RunFeatureFlags(ctx(), "flags-loop", "default", allFeatureFlagActions, featureFlagSecret, fake.run)
		p.h.ok(flow.Result{}, err)
		return reported
	}
	p.item("ACME-1")
	approveFeatureFlagItem(p.h, "I1", 1)
	if runFake() != 2 {
		t.Fatal("the two reads did not run")
	}
	confirmations := func() []flow.Flag {
		var out []flow.Flag
		for _, f := range p.openAsks(flow.AskDecide) {
			if f.Subject.ID == "I1" && strings.Contains(f.Question, flow.FeatureFlagUnsummarised) {
				out = append(out, f)
			}
		}
		return out
	}
	asks := confirmations()
	if len(asks) != 1 || asks[0].Owner != "pat" || len(p.openAsks(flow.AskDecide)) != 1 {
		t.Fatalf("confirmations = %+v, open asks = %+v", asks, p.openAsks(flow.AskDecide))
	}
	for id, run := range p.runs() {
		if run.Result == nil || !run.Result.Succeeded() || run.Result.State != flow.FeatureFlagUnsummarised || run.StepFlag != asks[0].ID || run.FailureFlag != "" {
			t.Fatalf("%s recorded %+v (result %+v)", id, run, run.Result)
		}
	}
	p.h.eng = p.h.reload()
	if runFake() != 0 || len(confirmations()) != 1 || p.runs()["FF2"].StepFlag != asks[0].ID {
		t.Fatal("replay or a later round changed the step's confirmation")
	}
	_, err := p.h.eng.ReportFeatureFlag(ctx(), "flags-loop", "", "FF1", "acme-flags", flow.FeatureFlagResult{Action: flow.FeatureFlagRead, Verdict: flow.VerdictDone, State: "on", Targeting: flow.FeatureFlagTargetingForeign}, "")
	wantCode(t, err, flow.CodeConflict)
	if len(confirmations()) != 1 {
		t.Fatal("a repeated report added an ask")
	}

	delete(fake.foreign, "new-export")
	fake.states["new-export"] = "on"
	p.item("ACME-2")
	approveFeatureFlagItem(p.h, "I2", 1)
	if runFake() != 2 {
		t.Fatal("the reads of a summarisable flag did not run")
	}
	for _, f := range p.openAsks(flow.AskDecide) {
		if f.Subject.ID == "I2" {
			t.Fatalf("a summarisable read raised %+v", f)
		}
	}
}

func TestFeatureFlagBadAudiencesSettingLeavesUntargetedActionsRunning(t *testing.T) {
	for name, text := range badFeatureFlagAudiences {
		t.Run(name, func(t *testing.T) {
			p := newFeatureFlagProvider(t, flow.PartialFeatureFlagSettings{
				Read: flow.PartialFeatureFlagAction{Enabled: new(true), At: new(flow.FeatureFlagAtPlanApproved), Environments: &[]string{"staging", "production"}},
			})
			p.h.ok(p.h.eng.SetPublisher(ctx(), "owner", "", "default", "flags", flow.PublisherPatch{SourcePatch: flow.SourcePatch{Params: &map[string]string{"project": "web", "audiences": text}}}))
			fake := newFakeFeatureFlags(flow.FeatureFlagActions...)
			fake.states["new-export"] = "on"
			p.item("ACME-1")
			approveFeatureFlagItem(p.h, "I1", 1)
			reported, err := p.h.eng.RunFeatureFlags(ctx(), "flags-loop", "default", allFeatureFlagActions, featureFlagSecret, fake.run)
			p.h.ok(flow.Result{}, err)
			if reported != 2 || len(fake.calls) != 2 {
				t.Fatalf("reported %d, calls %+v", reported, fake.calls)
			}
			for id, run := range p.runs() {
				if run.Result == nil || !run.Result.Succeeded() || run.FailureFlag != "" {
					t.Fatalf("%s, a read naming no audience, recorded %+v", id, run.Result)
				}
			}
			if asks := p.openAsks(flow.AskDecide); len(asks) != 0 {
				t.Fatalf("a bad audiences setting raised %+v", asks)
			}
		})
	}
}

func TestFeatureFlagRolloutPlanNamesItsVariations(t *testing.T) {
	h := newHarness(t, nil)
	rollout := &flow.RolloutPlan{Flag: "new-export", Variations: []string{"off", "csv", "xlsx"}}
	h.ok(h.eng.SyncBacklog(ctx(), "test", "", "", []flow.BacklogItem{{Ref: "ACME-1", Title: "Export", Owner: "pat", Rollout: rollout}}))
	if got := h.item("I1").Rollout; got == nil || strings.Join(got.Variations, ",") != "off,csv,xlsx" {
		t.Fatalf("rollout = %+v", got)
	}
	h.eng = h.reload()
	if got := h.item("I1").Rollout; got == nil || strings.Join(got.Variations, ",") != "off,csv,xlsx" {
		t.Fatalf("replayed rollout = %+v", got)
	}
	for _, variations := range [][]string{{"on"}, {"on", "on"}, {"on", ""}} {
		_, err := h.eng.SyncBacklog(ctx(), "test", "", "", []flow.BacklogItem{{Ref: "ACME-2", Title: "Export", Owner: "pat", Rollout: &flow.RolloutPlan{Flag: "f", Variations: variations}}})
		wantCode(t, err, flow.CodeInvalid)
	}
}

func TestFeatureFlagRolloutVariationLimitMatchesTheCreateRequest(t *testing.T) {
	h := newHarness(t, nil)
	// 50 two-byte characters is 100 bytes: the most a create request takes.
	widest := strings.Repeat("é", 50)
	rollout := &flow.RolloutPlan{Flag: "new-export", Variations: []string{"off", widest}}
	h.ok(h.eng.SyncBacklog(ctx(), "test", "", "", []flow.BacklogItem{{Ref: "ACME-1", Title: "Export", Owner: "pat", Rollout: rollout}}))
	got := h.item("I1").Rollout
	if got == nil || len(got.Variations) != 2 || got.Variations[1] != widest {
		t.Fatalf("rollout = %+v", got)
	}
	request := flow.FeatureFlagRequest{Action: flow.FeatureFlagCreate, IdempotencyKey: "I1/create", Key: got.Flag, Variations: got.Variations}
	if err := request.Validate(); err != nil {
		t.Fatalf("create request from an accepted rollout: %v", err)
	}
	// 51 two-byte characters is 51 characters but 102 bytes: the request refuses
	// it, so intake must too.
	over := strings.Repeat("é", 51)
	if err := (flow.FeatureFlagRequest{Action: flow.FeatureFlagCreate, IdempotencyKey: "I2/create", Key: "f", Variations: []string{"off", over}}).Validate(); err == nil {
		t.Fatal("create request accepted a 102-byte variation")
	}
	_, err := h.eng.SyncBacklog(ctx(), "test", "", "", []flow.BacklogItem{{Ref: "ACME-2", Title: "Export", Owner: "pat", Rollout: &flow.RolloutPlan{Flag: "f", Variations: []string{"off", over}}}})
	wantCode(t, err, flow.CodeInvalid)
}
