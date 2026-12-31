package cli_test

import (
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/cli"
	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
)

func TestServeRestartWithChangedDefaultsWritesNoEvents(t *testing.T) {
	dir := t.TempDir()
	config, db := filepath.Join(dir, "config.json"), filepath.Join(dir, "tracker.db")
	const declared = `"version":1,"actor":"owner","workstreams":[{"name":"team","review":{"changes_requested":true,"hold_ask_after":"0"},
		"merge":{"on_conflict":"rework","land_older_first":false,"hold_timeout":"90m"},"limits":{"execute":5},"plan_gate":{"approval":"human_from_tier","human_from_tier":2}}]`
	clienv.WriteServeConfig(t, config, `{`+declared+`}`)
	client, stop := clienv.StartConfiguredReleaseService(t, db, config)
	clienv.CreateRuntimeWorkstream(t, client)
	stop()
	client, stop = clienv.StartConfiguredReleaseService(t, db, config)
	before := clienv.WorkstreamViews(t, client)
	stop()

	clienv.WriteServeConfig(t, config, `{`+declared+`,"workstream_defaults":{
		"review":{"ready_requires":"complete_activity","promote_drafts":"checks_green","resolve":"bots","changes_requested":false,"fix_command":"/example fix","quiet_period":"1m","hold_ask_after":"30m","trust":["acme"],
			"trusted_bots":["example-bot"],"required_ai_reviewers":["acme-bot"],"fallback_approvers":["team"],
			"reply_footer":"Example reply.","pr_footer":"Example PR."},
		"merge":{"on_conflict":"ignore","on_behind":"ignore","on_red_after_approval":"rework","update_behind":"always","land_older_first":true,"hold_timeout":"300m"},
		"release":{"claim_tiers":"none"},"plan_gate":{"approval":"never"},
		"limits":{"ready":11,"plan":4,"execute":6,"review":9,"release":3}}}`)
	var called bool
	var firstSeq, lastSeq int64
	restore := cli.SetInstanceAppliedHook(func(engineStart, applied int64) {
		called, firstSeq, lastSeq = true, engineStart, applied
	})
	defer restore()
	client, stop = clienv.StartConfiguredReleaseService(t, db, config)
	after := clienv.WorkstreamViews(t, client)
	text := clienv.WorkstreamList(t, client)
	stop()
	if !called || firstSeq == 0 || firstSeq != lastSeq {
		t.Fatalf("instance apply hook called=%v, event sequence %d → %d", called, firstSeq, lastSeq)
	}
	if len(before) != 3 || len(after) != 3 {
		t.Fatal(before, after)
	}
	for index, ws := range after {
		want := before[index]
		want.Review = flow.ReviewSettings{ReadyRequires: flow.ReadyRequiresCompleteActivity, PromoteDrafts: flow.PromoteDraftsChecksGreen, Resolve: flow.ResolveBots, Command: "/example fix", QuietSeconds: 60, HoldAskAfterSeconds: 1800, Trust: "logins", Logins: []string{"acme"},
			TrustedBots: []string{"example-bot"}, RequiredAIReviewers: []string{"acme-bot"}, FallbackApprovers: []string{"team"},
			ReplyFooter: "Example reply.", PRFooter: "Example PR."}
		beforeTimeout := "4h0m0s"
		if want.Name == "team" {
			beforeTimeout = "1h30m0s"
		}
		if want.Merge.LandOlderFirst || want.Merge.HoldTimeout != beforeTimeout {
			t.Fatal(want)
		}
		want.Merge = flow.DefaultMergeSettings()
		want.Merge.OnConflict, want.Merge.OnBehind, want.Merge.OnRedAfterApproval, want.Merge.UpdateBehind = "ignore", "ignore", "rework", "always"
		want.Merge.LandOlderFirst, want.Merge.HoldTimeout = true, "5h0m0s"
		want.Review.ReopenCap = flow.DefaultReopenCap
		want.Release = flow.ReleaseSettings{ClaimTiers: "none", DeployRetryLimit: flow.DefaultDeployRetryLimit}
		want.PlanGate = flow.PlanGate{Approval: "never"}
		want.Limits = flow.StageLimits{Ready: 11, Plan: 4, Execute: 6, Review: 9, Release: 3}
		want.Sources = maps.Clone(want.Sources)
		if want.Name == "team" {
			want.Review.ChangesRequested = true
			want.Review.HoldAskAfterSeconds = 0
			want.Merge.OnConflict = "rework"
			want.Merge.LandOlderFirst, want.Merge.HoldTimeout = false, "1h30m0s"
			want.PlanGate = flow.PlanGate{Approval: "human_from_tier", HumanFromTier: 2}
			want.Limits.Execute = 5
		}
		var inherited []string
		for field := range want.Sources {
			if slices.Contains([]string{"merge.auto_tiers", "merge.approvers", "merge.auto_merge_delay", "merge.land_before_dependents", "merge.classic_protection", "merge.on_red_before_approval", "merge.on_optional_red", "merge.rework_run_cap", "merge.rework_budget", "merge.rework_budget_window", "release.slice_gate", "release.deploy", "release.deploy_retry_limit", "release.deploy_auto_run_again", "release.finish", "release.rollout_person_tiers", "release.cleanup_soak", "release.cleanup_to_top", "release.manual", "review.approval_covers_bot_summaries", "review.ai_reviewer_aliases", "review.ai_reviewer_check_runs", "review.approval_checks", "review.ci_command_prefixes", "review.no_findings_patterns", "review.promotion_failures", "review.promotion_failure_ask_after", "review.reopen_cap", "review.resolved_replies", "stages", "limits.refine"}, field) || strings.HasPrefix(field, "flow_health.") || strings.HasPrefix(field, "feature_flag.") || strings.HasPrefix(field, "branch_check.") || strings.HasPrefix(field, "recommendation.") || strings.HasPrefix(field, "routing.") {
				want.Sources[field] = flow.SettingSourceBuiltIn
				continue
			}
			if want.Name == "team" && slices.Contains([]string{"review.changes_requested", "review.hold_ask_after", "merge.on_conflict", "merge.land_older_first", "merge.hold_timeout", "plan_gate.approval", "limits.execute"}, field) {
				want.Sources[field] = flow.SettingSourceWorkstream
			} else {
				want.Sources[field] = flow.SettingSourceDefaults
				inherited = append(inherited, field)
			}
		}
		if !reflect.DeepEqual(ws, want) {
			t.Fatalf("%s after restart:\n got %+v\nwant %+v", ws.Name, ws, want)
		}
		slices.Sort(inherited)
		if !slices.Contains(strings.Split(text, "\n"), ws.Name+" from defaults: "+strings.Join(inherited, ", ")) {
			t.Fatal(text)
		}
	}
}
