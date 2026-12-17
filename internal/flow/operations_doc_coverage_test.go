package flow

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// Closed set: known event types that predate this check and that docs/operations.md did not name.
// Do not add newly introduced event types here; describe them in docs/operations.md instead.
var eventTypesWithoutOperationsNote = []string{
	"amend_approved",
	"amend_cancelled",
	"amend_declined",
	"amend_parked",
	"amend_proposed",
	"amend_queued",
	"amend_started",
	"approval_withdrawn",
	"auto_merge_attempted",
	"auto_merge_failed",
	"auto_merge_hold_cancelled",
	"auto_merge_hold_expired",
	"auto_merge_hold_started",
	"auto_merge_succeeded",
	"auto_merge_unknown",
	"auto_merge_veto_cleared",
	"auto_merge_vetoed",
	"base_red_cleared",
	"base_red_raised",
	"base_wait_ended",
	"base_wait_seen",
	"branch_update_refused",
	"branch_update_requested",
	"checks_completed",
	"checks_rerun_requested",
	"criteria_pr_synced",
	"criteria_revised",
	"deploy_fix_forward",
	"deploy_recorded",
	"deploy_reported",
	"deploy_revert",
	"deploy_run_again_accepted",
	"deploy_started",
	"dispatch_tokens_recorded",
	"feature_flag_refused",
	"flag_cleanup_filed",
	"flag_resolved",
	"flag_timed_out",
	"flow_findings_held",
	"heartbeat",
	"item_assigned",
	"item_awaits_release",
	"item_done",
	"item_handed_off",
	"item_handoff_taken_back",
	"item_parked",
	"item_prs_observed",
	"item_restored",
	"item_rollout_updated",
	"item_shelved",
	"item_source_adopted",
	"item_unassigned",
	"item_unlisted",
	"merge_hold_lifted",
	"merge_hold_set",
	"person_setting_set",
	"plan_approved",
	"plan_auto_approved",
	"plan_decided",
	"plan_declined",
	"plan_dropped",
	"plan_proposed",
	"plan_sent_back",
	"plan_started",
	"planned_release_abandoned",
	"planned_release_created",
	"planned_release_joined",
	"planned_release_signed_off",
	"planned_release_started",
	"pr_adopted",
	"pr_approvals_recorded",
	"pr_approved",
	"pr_changes_requested",
	"pr_merged",
	"pr_opened",
	"pr_ready_for_review",
	"pr_rework_requested",
	"pr_routed",
	"promotion_failure_cleared",
	"promotion_failure_recorded",
	"publisher_advanced",
	"refine_accepted",
	"refine_decided",
	"refine_sent_back",
	"refine_started",
	"release_done",
	"release_fix_forward",
	"release_proposed",
	"release_slot_taken",
	"review_command_recorded",
	"review_commands_tracked",
	"review_hold_cleared",
	"review_hold_recorded",
	"review_replies_posted",
	"review_replies_submitted",
	"rework_cleared",
	"rework_fixed",
	"rework_guarded",
	"rework_merged",
	"rework_stopped",
	"rollout_advanced",
	"rollout_resumed",
	"rollout_slot_taken",
	"rollout_step_reported",
	"rollout_step_woken",
	"rule_added",
	"rule_matches_notified",
	"rule_removed",
	"rule_shared",
	"rule_unshared",
	"run_token_issued",
	"runner_checked_in",
	"slack_delivery",
	"slack_digest_sent",
	"slice_parked",
	"tick_request_bound",
	"triage_ask_cleared",
	"triage_ask_recorded",
	"workstream_access_approved",
	"workstream_access_declined",
	"workstream_access_requested",
	"workstream_access_withdrawn",
	"workstream_adopt_label_set",
	"workstream_created",
	"workstream_dispatcher_cancel_recorded",
	"workstream_dispatcher_removed",
	"workstream_dispatcher_set",
	"workstream_dispatcher_tuned",
	"workstream_dispatcher_update_pending",
	"workstream_feature_flag_set",
	"workstream_flow_health_set",
	"workstream_limits_set",
	"workstream_member_added",
	"workstream_member_removed",
	"workstream_merge_set",
	"workstream_owner_added",
	"workstream_owner_on_claim_set",
	"workstream_owner_removed",
	"workstream_owners_seeded",
	"workstream_plan_gate_set",
	"workstream_refine_confirm_set",
	"workstream_repos_set",
	"workstream_review_set",
	"workstream_run_as_set",
	"workstream_settings_inherited",
	"workstream_source_removed",
	"workstream_source_set",
}

func TestOperationsDocCoversEventTypes(t *testing.T) {
	doc, err := os.ReadFile("../../docs/operations.md")
	if err != nil {
		t.Fatal(err)
	}
	known := knownEventTypeConstants(t)
	if len(known) == 0 {
		t.Fatal("no known event type constants found")
	}
	for _, problem := range operationsDocEventTypeProblems(known, string(doc), eventTypesWithoutOperationsNote) {
		t.Error(problem)
	}
}

func TestOperationsDocEventTypeProblems(t *testing.T) {
	known := []string{"old_event", "new_event"}
	fixed := []string{"old_event"}
	missing := operationsDocEventTypeProblems(known, "Nothing here mentions it, not even `new_event_held`.", fixed)
	if len(missing) != 1 || !strings.Contains(missing[0], `"new_event"`) || !strings.Contains(missing[0], "docs/operations.md") {
		t.Fatalf("undocumented event problems = %q", missing)
	}
	if problems := operationsDocEventTypeProblems(known, "Upgrade readers before writing `new_event`.", fixed); len(problems) != 0 {
		t.Fatalf("documented event problems = %q", problems)
	}
	if problems := operationsDocEventTypeProblems(known, "`new_event`", []string{"old_event", "gone_event"}); len(problems) != 1 || !strings.Contains(problems[0], `"gone_event"`) {
		t.Fatalf("stale fixed entry problems = %q", problems)
	}
	if problems := operationsDocEventTypeProblems(known, "`new_event` and `old_event`", fixed); len(problems) != 1 || !strings.Contains(problems[0], `"old_event"`) {
		t.Fatalf("documented fixed entry problems = %q", problems)
	}
}

// An event type is named when its value appears in docText with no letter, digit or underscore on either side,
// so `item_parked_held` does not name item_parked.
func operationsDocNamesEventType(docText, eventType string) bool {
	pattern := regexp.MustCompile(`(^|[^A-Za-z0-9_])` + regexp.QuoteMeta(eventType) + `($|[^A-Za-z0-9_])`)
	return pattern.MatchString(docText)
}

func operationsDocEventTypeProblems(knownTypes []string, docText string, fixedList []string) []string {
	known := map[string]bool{}
	for _, eventType := range knownTypes {
		known[eventType] = true
	}
	fixed := map[string]bool{}
	var problems []string
	for _, eventType := range fixedList {
		fixed[eventType] = true
		if !known[eventType] {
			problems = append(problems, fmt.Sprintf("pre-existing list names %q, which is not a known event type; remove it from the list in this test", eventType))
		}
		if operationsDocNamesEventType(docText, eventType) {
			problems = append(problems, fmt.Sprintf("event type %q is described in docs/operations.md; remove it from the pre-existing list in this test", eventType))
		}
	}
	for _, eventType := range knownTypes {
		if !fixed[eventType] && !operationsDocNamesEventType(docText, eventType) {
			problems = append(problems, fmt.Sprintf("event type %q is not described in docs/operations.md; add an upgrade/rollback note there (or, only for a type that predates this check, to the pre-existing list in this test)", eventType))
		}
	}
	return problems
}

func knownEventTypeConstants(t *testing.T) []string {
	t.Helper()
	packages, err := parser.ParseDir(token.NewFileSet(), ".", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	pkg := packages["flow"]
	if pkg == nil {
		t.Fatal("flow package not found")
	}
	seen := map[string]bool{}
	for _, file := range pkg.Files {
		for _, declaration := range file.Decls {
			group, ok := declaration.(*ast.GenDecl)
			if !ok || group.Tok != token.CONST {
				continue
			}
			for _, specification := range group.Specs {
				value := specification.(*ast.ValueSpec)
				for i, name := range value.Names {
					if i >= len(value.Values) || !strings.HasPrefix(name.Name, "Ev") {
						continue
					}
					literal, ok := value.Values[i].(*ast.BasicLit)
					if !ok || literal.Kind != token.STRING {
						continue
					}
					decoded, err := strconv.Unquote(literal.Value)
					if err != nil {
						t.Fatal(err)
					}
					if KnownEventType(decoded) {
						seen[decoded] = true
					}
				}
			}
		}
	}
	known := make([]string, 0, len(seen))
	for eventType := range seen {
		known = append(known, eventType)
	}
	sort.Strings(known)
	return known
}
