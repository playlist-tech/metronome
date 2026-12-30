package github

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
)

// CheckRulesPath is the per-repository rule source, read from the repository's default branch.
const CheckRulesPath = ".metronome/checks.json"

const (
	maxCheckRules     = 100
	maxCheckRuleBytes = 64 << 10
)

var checkRuleID = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// CheckProvider is the check-provider role. It reports each check at a head (RequiredChecks sets the snapshot's
// CheckReports) and each failing required check's base-branch result, and it acts on one re-run request at a head.
// The tracker alone decides what follows from the reports.
type CheckProvider interface {
	RequiredCheckReader
	BaseCheckReader
	RerunChecks(ctx context.Context, req RerunRequest) error
}

var _ CheckProvider = GH{}

// RerunRequest asks a provider to re-run the named failing required checks at a head. Re-requesting a head whose
// checks are already re-running has no further effect.
type RerunRequest struct {
	Repo    string
	HeadSHA string
	Checks  []flow.CheckReport
	Scope   RerunScope
}

// CheckRules is a repository's deterministic check rules. Only the repository decides them: they are read from its
// default branch, so a pull request can propose a change but its own head never applies one.
type CheckRules struct {
	FailureSignatures []FailureSignatureRule `json:"failure_signatures"`
}

// FailureSignatureRule matches a failing check by name and, optionally, by its outcome (a check run's conclusion or
// a commit status's state). Log is an optional pattern whose first group names a failing test in the check's log.
type FailureSignatureRule struct {
	ID         string `json:"id"`
	Check      string `json:"check"`
	Conclusion string `json:"conclusion,omitempty"`
	Log        string `json:"log,omitempty"`
	log        *regexp.Regexp
}

func singleLine(text string) bool {
	return !strings.ContainsFunc(text, unicode.IsControl)
}

// ParseCheckRules strictly decodes a repository's check rules: one JSON object with no unknown fields.
func ParseCheckRules(data []byte) (CheckRules, error) {
	if len(data) > maxCheckRuleBytes {
		return CheckRules{}, fmt.Errorf("%s is larger than %d bytes", CheckRulesPath, maxCheckRuleBytes)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var rules CheckRules
	if err := decoder.Decode(&rules); err != nil {
		return CheckRules{}, fmt.Errorf("decode %s: %w", CheckRulesPath, err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return CheckRules{}, fmt.Errorf("%s holds more than one JSON value", CheckRulesPath)
	}
	if len(rules.FailureSignatures) > maxCheckRules {
		return CheckRules{}, fmt.Errorf("%s has more than %d failure signatures", CheckRulesPath, maxCheckRules)
	}
	seen := map[string]bool{}
	for index := range rules.FailureSignatures {
		rule := &rules.FailureSignatures[index]
		rule.Check = strings.TrimSpace(rule.Check)
		rule.Conclusion = strings.ToUpper(strings.TrimSpace(rule.Conclusion))
		switch {
		case !checkRuleID.MatchString(rule.ID):
			return CheckRules{}, fmt.Errorf("failure signature %d: id must be 1 to 64 lower-case letters, digits or dashes", index+1)
		case seen[rule.ID]:
			return CheckRules{}, fmt.Errorf("failure signature %q is listed twice", rule.ID)
		case rule.Check == "" || len(rule.Check) > 200 || !singleLine(rule.Check):
			return CheckRules{}, fmt.Errorf("failure signature %q: check must be one line of at most 200 bytes", rule.ID)
		case len(rule.Conclusion) > 40 || strings.ContainsFunc(rule.Conclusion, func(char rune) bool { return char != '_' && (char < 'A' || char > 'Z') }):
			return CheckRules{}, fmt.Errorf("failure signature %q: conclusion must be a check conclusion or status state", rule.ID)
		case len(rule.Log) > 500 || !singleLine(rule.Log):
			return CheckRules{}, fmt.Errorf("failure signature %q: log must be one line of at most 500 bytes", rule.ID)
		}
		seen[rule.ID] = true
		if rule.Log == "" {
			continue
		}
		pattern, err := regexp.Compile("(?m)" + rule.Log)
		if err != nil {
			return CheckRules{}, fmt.Errorf("failure signature %q: log: %w", rule.ID, err)
		}
		if pattern.NumSubexp() < 1 {
			return CheckRules{}, fmt.Errorf("failure signature %q: log needs a group naming the failing test", rule.ID)
		}
		rule.log = pattern
	}
	return rules, nil
}

// Match names the first failure-signature rule matching a failing check and its outcome, or "".
func (rules CheckRules) Match(check, outcome string) string {
	for _, rule := range rules.FailureSignatures {
		if rule.Check == check && (rule.Conclusion == "" || rule.Conclusion == strings.ToUpper(outcome)) {
			return rule.ID
		}
	}
	return ""
}

// logPatterns returns the failing-test patterns the rules give for a check, in rule order.
func (rules CheckRules) logPatterns(check string) []*regexp.Regexp {
	var patterns []*regexp.Regexp
	for _, rule := range rules.FailureSignatures {
		if rule.log != nil && rule.Check == check {
			patterns = append(patterns, rule.log)
		}
	}
	return patterns
}

// CheckRules reads the repository's check rules from CheckRulesPath on its default branch. A repository without the
// file has no rules; a file that cannot be read or decoded is an error.
func (g GH) CheckRules(ctx context.Context, repo string) (CheckRules, error) {
	if !ValidRepo(repo) {
		return CheckRules{}, errors.New("invalid GitHub repository")
	}
	data, err := g.call(ctx, repo, "api", "repos/"+repo+"/contents/"+CheckRulesPath)
	if err != nil {
		if strings.Contains(err.Error(), "HTTP 404") {
			return CheckRules{}, nil
		}
		return CheckRules{}, fmt.Errorf("read %s: %w", CheckRulesPath, err)
	}
	var file struct {
		Type, Encoding string
		Content        *string
	}
	if err := json.Unmarshal(data, &file); err != nil {
		return CheckRules{}, fmt.Errorf("read %s: %w", CheckRulesPath, err)
	}
	if file.Type != "file" || file.Encoding != "base64" || file.Content == nil {
		return CheckRules{}, fmt.Errorf("read %s: expected a base64-encoded file", CheckRulesPath)
	}
	content, err := base64.StdEncoding.DecodeString(*file.Content)
	if err != nil {
		return CheckRules{}, fmt.Errorf("read %s: %w", CheckRulesPath, err)
	}
	return ParseCheckRules(content)
}

// SetCheckReports records a provider's per-check reports on the snapshot and the failing required checks it reports
// it cannot re-run.
func (snap *Snapshot) SetCheckReports(reports []flow.CheckReport) {
	snap.CheckReports = reports
	snap.Unrerunnable = nil
	for _, report := range reports {
		if report.Required && report.State == flow.BaseCheckFailure && report.Rerun == flow.RerunNotCapable && report.Name != "" {
			snap.Unrerunnable = append(snap.Unrerunnable, report.Name)
		}
	}
	slices.Sort(snap.Unrerunnable)
	snap.Unrerunnable = slices.Compact(snap.Unrerunnable)
}

func (check checkObs) report(gating bool) flow.CheckReport {
	report := flow.CheckReport{Name: check.label(), Required: gating, State: string(check.result()),
		StartedAt: check.started, CompletedAt: check.completed}
	if check.typename == "StatusContext" || check.workflow == "" {
		report.Rerun, report.RerunReason = flow.RerunNotCapable, "not a GitHub Actions run"
	} else {
		report.Rerun, report.Actions = flow.RerunCapable, true
	}
	if report.State == flow.BaseCheckFailure {
		report.Signature = check.conclusion
		if check.typename == "StatusContext" {
			report.Signature = check.state
		}
	}
	return report
}

// applyCheckRules matches each failing required check against the repository's failure-signature rules. When the
// rules cannot be read, no failing check's signature can be classified, so each is reported unread.
func (snap *Snapshot) applyCheckRules(rules CheckRules, err error) {
	snap.CheckRulesErr = ""
	if err != nil {
		snap.CheckRulesErr = err.Error()
	}
	for index := range snap.CheckReports {
		report := &snap.CheckReports[index]
		if !report.Required || report.State != flow.BaseCheckFailure {
			continue
		}
		if err != nil {
			report.Signature, report.SignatureRule = "", ""
			continue
		}
		report.SignatureRule = rules.Match(report.Name, report.Signature)
	}
}

func (snap *Snapshot) failingReported() bool {
	return slices.ContainsFunc(snap.CheckReports, func(report flow.CheckReport) bool {
		return report.Required && report.State == flow.BaseCheckFailure
	})
}

func (snap *Snapshot) applyBaseReports() {
	for index := range snap.CheckReports {
		report := &snap.CheckReports[index]
		report.Base = ""
		if !snap.BaseBranchRead || !report.Required || report.State != flow.BaseCheckFailure {
			continue
		}
		for _, base := range snap.BaseBranchChecks {
			if base.Name == report.Name {
				report.Base = base.State
			}
		}
	}
}

// rerunDecision is the tracker's decision over the provider's reports of the head's failing required checks.
func (snap *Snapshot) rerunDecision() flow.RerunDecision {
	return flow.DecideRerun(snap.CheckReports)
}

// incompleteReport names what the provider could not report for the head's failing required checks: a failure
// signature, a re-run capability or a base-branch result. It is empty when the report is complete or when the
// required set itself was not read.
func (snap *Snapshot) incompleteReport() string {
	if !snap.ChecksRead || snap.HeadChecks != ChecksFailure {
		return ""
	}
	var parts []string
	if snap.CheckRulesErr != "" {
		parts = append(parts, "the failure-signature rules could not be read ("+mergeDetail(snap.CheckRulesErr)+")")
	} else if decision := snap.rerunDecision(); decision.Kind == flow.RerunDecisionIncomplete {
		parts = append(parts, decision.Reason)
	}
	if snap.BaseHold == baseHoldUnread {
		parts = append(parts, "the base-branch results could not be read")
	}
	return strings.Join(parts, "; ")
}

// actionsRunMissing reports a required scope with no GitHub Actions run to re-run, when no failing check is one the
// provider re-runs some other way.
func (snap *Snapshot) actionsRunMissing() bool {
	if !snap.RerunScope.Scoped || len(snap.RerunScope.Runs) > 0 {
		return false
	}
	return !slices.ContainsFunc(snap.CheckReports, func(report flow.CheckReport) bool {
		return report.Required && report.State == flow.BaseCheckFailure && report.Rerun == flow.RerunCapable && !report.Actions
	})
}

// RerunChecks is the GitHub Actions provider's re-run action: it re-runs the failed jobs of the head's failed required
// Actions runs. It reports every other check as not re-runnable, so a request naming one is refused.
func (g GH) RerunChecks(ctx context.Context, req RerunRequest) error {
	var other []string
	for _, check := range req.Checks {
		if !check.Actions {
			other = append(other, check.Name)
		}
	}
	if len(other) > 0 {
		return fmt.Errorf("the GitHub Actions provider cannot re-run %s: not GitHub Actions runs", strings.Join(other, ", "))
	}
	return g.RerunFailedChecks(ctx, req.Repo, req.HeadSHA, req.Scope)
}

func (snap *Snapshot) rerunTargets() []flow.CheckReport {
	var targets []flow.CheckReport
	for _, report := range snap.CheckReports {
		if report.Required && report.State == flow.BaseCheckFailure {
			targets = append(targets, report)
		}
	}
	return targets
}

// rerunChecks sends the tracker's re-run decision to the check provider. A source that only reports checks is
// re-run through the GitHub Actions merge actions.
func (p Poller) rerunChecks(ctx context.Context, snap *Snapshot) error {
	return p.requestRerun(ctx, RerunRequest{Repo: snap.Repo, HeadSHA: snap.HeadSHA, Checks: snap.rerunTargets(), Scope: snap.RerunScope})
}

func (p Poller) requestRerun(ctx context.Context, req RerunRequest) error {
	if provider, ok := p.Source.(CheckProvider); ok {
		return provider.RerunChecks(ctx, req)
	}
	if p.Merges == nil {
		return errors.New("GitHub merge actions unavailable")
	}
	return p.Merges.RerunFailedChecks(ctx, req.Repo, req.HeadSHA, req.Scope)
}

// incompleteWithholds reports whether the incomplete report holds back an automatic action at this head: a step the
// rework guard, merge step or failing-checks rework would take once the report is complete. It evaluates those
// paths with an unread base treated as read, since the unread base is part of the incomplete report. A red or
// still-running base already holds every one of those paths, so the report withholds nothing behind it.
func (p Poller) incompleteWithholds(ctx context.Context, sl flow.Slice, snap *Snapshot, settings flow.MergeSettings, res *PollResult) bool {
	if snap.BaseHold != "" && snap.BaseHold != baseHoldUnread {
		return false
	}
	complete := *snap
	if complete.BaseHold == baseHoldUnread {
		complete.BaseHold = ""
	}
	acts := func(kind string) bool { return kind != "" && kind != "wait" && kind != "unread" }
	now := p.now()
	if acts(ReworkGuardStep(sl, &complete, now).Kind) {
		return true
	}
	if sl.PR == nil || sl.PR.HeadSHA != complete.HeadSHA {
		return false
	}
	mergeable := !complete.Draft && !complete.unknown()
	if mergeable && acts(MergeStep(sl, &complete, settings, now, func() string { return p.observedBase(ctx, sl, snap, res) }).Kind) {
		return true
	}
	// Mirrors reconcile: a draft skips the re-run step and still queues checks-failed rework before approval.
	reworks := ((sl.Status == flow.SlicePROpen || sl.Status == flow.SliceInReview) && (complete.Draft || !complete.rerunsFirst(sl, settings))) ||
		(sl.Status == flow.SliceApproved && mergeable && settings.OnRedAfterApproval == "rework")
	if !reworks {
		return false
	}
	verdict, _ := complete.settle(sl)
	return verdict != flow.SettleWait
}

// checksIncomplete raises the tracker's one ask for a head whose failing required checks the provider reported
// incompletely while that report withholds an automatic action, and clears it once a complete report is read at that
// head. A round that withholds nothing while the report is still incomplete, such as a transient UNKNOWN
// mergeability, keeps the ask open so the head gets one ask.
func (p Poller) checksIncomplete(ctx context.Context, sl flow.Slice, snap *Snapshot, settings flow.MergeSettings, res *PollResult) {
	if snap == nil || snap.State != PROpen || !sl.MatchesPR(snap.Repo, snap.Number) {
		return
	}
	if snap.HeadSHA != sl.PR.HeadSHA && !sl.ReworkGuardHeld() {
		return
	}
	detail := snap.incompleteReport()
	prefix := fmt.Sprintf("github:%s:%s#%d:", sl.ID, snap.Repo, snap.Number)
	req := api.GitHubRequest{SliceID: sl.ID, Repo: snap.Repo, Number: snap.Number, HeadSHA: snap.HeadSHA}
	var action Action
	if detail != "" {
		ref := FormatPRRef(snap.Repo, snap.Number)
		if !slices.Contains(res.RequiredChecksUnavailable, ref) {
			res.RequiredChecksUnavailable = append(res.RequiredChecksUnavailable, ref)
		}
	}
	withheld := detail != "" && p.incompleteWithholds(ctx, sl, snap, settings, res)
	switch {
	case withheld:
		if sl.ChecksIncompleteAt(snap.HeadSHA) {
			return
		}
		req.Detail = mergeDetail(detail)
		action = Action{Event: "checks-incomplete", RequestID: fmt.Sprintf("%schecks-incomplete:%s:v%d", prefix, snap.HeadSHA, sl.Version), Request: req}
	case sl.ChecksIncompleteAt(snap.HeadSHA) && snap.ChecksRead && detail == "":
		action = Action{Event: "checks-complete", RequestID: fmt.Sprintf("%schecks-complete:%s:v%d", prefix, snap.HeadSHA, sl.Version), Request: req}
	default:
		return
	}
	var out flow.Result
	if p.postMergeAction(ctx, action, &out, res) {
		res.Recorded = append(res.Recorded, action)
	}
}
