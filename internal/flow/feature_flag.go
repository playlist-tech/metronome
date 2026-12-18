package flow

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

type FeatureFlagAction string

const (
	FeatureFlagCreate  FeatureFlagAction = "create"
	FeatureFlagRead    FeatureFlagAction = "read"
	FeatureFlagChange  FeatureFlagAction = "change"
	FeatureFlagArchive FeatureFlagAction = "archive"

	VerdictUnsupported AdapterVerdict = "unsupported"

	maxFeatureFlagVariations = 20
	maxFeatureFlagEvidence   = 10
	maxFeatureFlagAudiences  = 20

	// Targeting a provider reports for a read or change: only targeting Metronome added, targeting someone else
	// added, or a change that would edit a group (such as a segment) in the flag system.
	FeatureFlagTargetingAdded   = "added"
	FeatureFlagTargetingForeign = "foreign"
	FeatureFlagTargetingSegment = "segment"

	// FeatureFlagUnsummarised is the state a read reports when targeting someone else added prevents a summary.
	FeatureFlagUnsummarised = "cannot be summarised as audience and percentage"
)

var FeatureFlagActions = []FeatureFlagAction{FeatureFlagCreate, FeatureFlagRead, FeatureFlagChange, FeatureFlagArchive}

var featureFlagCredentialEnv = regexp.MustCompile(`^[A-Z_][A-Z0-9_]{0,127}$`)

// FeatureFlagProvider is an operator-registered provider: the actions it supports, the environment variable naming its
// credential, and its settings mapping each rollout audience name to a group that already exists in the flag system.
type FeatureFlagProvider struct {
	Name          string              `json:"name"`
	CredentialEnv string              `json:"credential_env,omitempty"`
	Actions       []FeatureFlagAction `json:"actions"`
	Audiences     map[string]string   `json:"audiences,omitempty"`
}

// FeatureFlagChangeSpec either turns a flag on or off, or gives one variation to a named audience at a percentage.
type FeatureFlagChangeSpec struct {
	On         *bool  `json:"on,omitempty"`
	Variation  string `json:"variation,omitempty"`
	Audience   string `json:"audience,omitempty"`
	Group      string `json:"group,omitempty"`
	Percentage int    `json:"percentage,omitempty"`
}

type FeatureFlagRequest struct {
	Action         FeatureFlagAction      `json:"action"`
	IdempotencyKey string                 `json:"idempotency_key"`
	Key            string                 `json:"key"`
	Project        string                 `json:"project,omitempty"`
	Environment    string                 `json:"environment,omitempty"`
	Variations     []string               `json:"variations,omitempty"`
	Change         *FeatureFlagChangeSpec `json:"change,omitempty"`
}

type FeatureFlagResult struct {
	Action    FeatureFlagAction `json:"action"`
	Verdict   AdapterVerdict    `json:"verdict"`
	Summary   string            `json:"summary,omitempty"`
	State     string            `json:"state,omitempty"`
	Targeting string            `json:"targeting,omitempty"`
	Link      string            `json:"link,omitempty"`
	Evidence  []string          `json:"evidence,omitempty"`
	Audiences []string          `json:"audiences,omitempty"`
}

func (a FeatureFlagAction) known() bool { return slices.Contains(FeatureFlagActions, a) }

func checkFeatureFlagText(name, text string, limit int) error {
	if len(text) > limit || !deployLineText(text) {
		return fail(CodeInvalid, "feature_flag %s must be single-line text without control characters of at most %d bytes", name, limit)
	}
	if HoldsRunToken(text) {
		return fail(CodeInvalid, "feature_flag %s must not contain a run credential", name)
	}
	return nil
}

func (p FeatureFlagProvider) Validate() error {
	if strings.TrimSpace(p.Name) == "" {
		return fail(CodeInvalid, "a feature_flag provider needs a name")
	}
	if err := checkFeatureFlagText("provider name", p.Name, 100); err != nil {
		return err
	}
	if p.CredentialEnv != "" && !featureFlagCredentialEnv.MatchString(p.CredentialEnv) {
		return fail(CodeInvalid, "feature_flag provider %s must name its credential by an environment variable such as ACME_FLAGS_TOKEN", p.Name)
	}
	if len(p.Actions) == 0 {
		return fail(CodeInvalid, "feature_flag provider %s must support at least one action", p.Name)
	}
	for i, action := range p.Actions {
		if !action.known() {
			return fail(CodeInvalid, "feature_flag action must be create, read, change or archive")
		}
		if slices.Contains(p.Actions[:i], action) {
			return fail(CodeInvalid, "feature_flag provider %s lists %s twice", p.Name, action)
		}
	}
	return checkFeatureFlagAudiences("feature_flag provider "+p.Name, p.Audiences)
}

// checkFeatureFlagAudiences holds an audiences mapping to its limits: at most maxFeatureFlagAudiences names, each
// mapped to a group by name, both bounded single-line text. Provider validation and the audiences setting share it.
func checkFeatureFlagAudiences(owner string, audiences map[string]string) error {
	if len(audiences) > maxFeatureFlagAudiences {
		return fail(CodeInvalid, "%s maps at most %d audiences", owner, maxFeatureFlagAudiences)
	}
	for _, audience := range slices.Sorted(maps.Keys(audiences)) {
		if strings.TrimSpace(audience) == "" || strings.TrimSpace(audiences[audience]) == "" {
			return fail(CodeInvalid, "%s maps each audience to a group by name", owner)
		}
		if err := checkFeatureFlagText("audience", audience, 200); err != nil {
			return err
		}
		if err := checkFeatureFlagText("group", audiences[audience], 200); err != nil {
			return err
		}
	}
	return nil
}

// ParseFeatureFlagAudiences reads a provider's audiences setting, a JSON object naming each audience once with the
// group in the flag system it maps to. A setting that breaks the provider's audiences limits is refused here, so it
// never reaches a provider whose validation would then fail every action.
func ParseFeatureFlagAudiences(text string) (map[string]string, error) {
	if strings.TrimSpace(text) == "" {
		return nil, nil
	}
	decoder := json.NewDecoder(strings.NewReader(text))
	invalid := fail(CodeInvalid, "feature_flag audiences must be one JSON object mapping each audience name once to a group name")
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return nil, invalid
	}
	audiences := map[string]string{}
	for decoder.More() {
		key, err := decoder.Token()
		name, ok := key.(string)
		if err != nil || !ok {
			return nil, invalid
		}
		var group string
		if err := decoder.Decode(&group); err != nil {
			return nil, invalid
		}
		if _, seen := audiences[name]; seen {
			return nil, fail(CodeInvalid, "feature_flag audiences map %q twice", name)
		}
		audiences[name] = group
	}
	if token, err := decoder.Token(); err != nil || token != json.Delim('}') {
		return nil, invalid
	} else if _, err := decoder.Token(); err != io.EOF {
		return nil, invalid
	}
	if err := checkFeatureFlagAudiences("feature_flag audiences", audiences); err != nil {
		return nil, err
	}
	return audiences, nil
}

func (p FeatureFlagProvider) Supports(action FeatureFlagAction) bool {
	return slices.Contains(p.Actions, action)
}

func (r FeatureFlagRequest) Validate() error {
	if !r.Action.known() {
		return fail(CodeInvalid, "feature_flag action must be create, read, change or archive")
	}
	if strings.TrimSpace(r.IdempotencyKey) == "" || strings.TrimSpace(r.Key) == "" {
		return fail(CodeInvalid, "a feature_flag request needs an idempotency key and a flag key")
	}
	for _, field := range []struct {
		name, text string
		limit      int
	}{{"idempotency key", r.IdempotencyKey, 200}, {"key", r.Key, 200}, {"project", r.Project, 200}, {"environment", r.Environment, 100}} {
		if err := checkFeatureFlagText(field.name, field.text, field.limit); err != nil {
			return err
		}
	}
	if len(r.Variations) > 0 && r.Action != FeatureFlagCreate {
		return fail(CodeInvalid, "only create carries variations")
	}
	if len(r.Variations) == 1 || len(r.Variations) > maxFeatureFlagVariations {
		return fail(CodeInvalid, "create names no variations or between 2 and %d", maxFeatureFlagVariations)
	}
	for i, variation := range r.Variations {
		if strings.TrimSpace(variation) == "" || slices.Contains(r.Variations[:i], variation) {
			return fail(CodeInvalid, "feature_flag variations must be distinct and not empty")
		}
		if err := checkFeatureFlagText("variation", variation, 100); err != nil {
			return err
		}
	}
	if (r.Change != nil) != (r.Action == FeatureFlagChange) {
		return fail(CodeInvalid, "change, and only change, carries a change")
	}
	if r.Change == nil {
		return nil
	}
	if strings.TrimSpace(r.Environment) == "" {
		return fail(CodeInvalid, "a feature_flag change names one environment")
	}
	c := r.Change
	targeted := c.Variation != "" || c.Audience != "" || c.Percentage != 0
	if (c.On != nil) == targeted {
		return fail(CodeInvalid, "a feature_flag change either turns the flag on or off, or gives a variation to an audience at a percentage")
	}
	if targeted {
		if strings.TrimSpace(c.Variation) == "" || strings.TrimSpace(c.Audience) == "" || c.Percentage < 0 || c.Percentage > 100 {
			return fail(CodeInvalid, "a targeted feature_flag change needs a variation, an audience and a percentage from 0 to 100")
		}
		for _, field := range []struct {
			name, text string
			limit      int
		}{{"variation", c.Variation, 100}, {"audience", c.Audience, 200}, {"group", c.Group, 200}} {
			if err := checkFeatureFlagText(field.name, field.text, field.limit); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r FeatureFlagResult) Validate() error {
	if !r.Action.known() {
		return fail(CodeInvalid, "feature_flag action must be create, read, change or archive")
	}
	for _, field := range []struct {
		name, text string
		limit      int
	}{{"summary", r.Summary, 500}, {"state", r.State, 200}} {
		if err := checkFeatureFlagText(field.name, field.text, field.limit); err != nil {
			return err
		}
	}
	if err := checkDeployLink("link", r.Link); err != nil {
		return err
	}
	if len(r.Evidence) > maxFeatureFlagEvidence {
		return fail(CodeInvalid, "feature_flag evidence holds at most %d links", maxFeatureFlagEvidence)
	}
	for _, link := range r.Evidence {
		if link == "" {
			return fail(CodeInvalid, "feature_flag evidence links must not be empty")
		}
		if err := checkDeployLink("evidence", link); err != nil {
			return err
		}
	}
	if len(r.Audiences) > maxFeatureFlagAudiences {
		return fail(CodeInvalid, "feature_flag audiences holds at most %d names", maxFeatureFlagAudiences)
	}
	for i, audience := range r.Audiences {
		if strings.TrimSpace(audience) == "" {
			return fail(CodeInvalid, "feature_flag audiences must not be empty")
		}
		if err := checkFeatureFlagText("audience", audience, 200); err != nil {
			return err
		}
		for _, earlier := range r.Audiences[:i] {
			if exposureAudience(earlier) == exposureAudience(audience) {
				return fail(CodeInvalid, "feature_flag audiences lists %q twice", audience)
			}
		}
	}
	switch r.Targeting {
	case "", FeatureFlagTargetingAdded, FeatureFlagTargetingForeign:
		if r.Targeting != "" && r.Action != FeatureFlagRead && r.Action != FeatureFlagChange {
			return fail(CodeInvalid, "only read and change report targeting")
		}
	case FeatureFlagTargetingSegment:
		if r.Action != FeatureFlagChange {
			return fail(CodeInvalid, "only change reports a segment edit")
		}
	default:
		return fail(CodeInvalid, "feature_flag targeting must be added, foreign or segment")
	}
	switch r.Verdict {
	case VerdictDone:
		if r.Action == FeatureFlagRead && strings.TrimSpace(r.State) == "" {
			return fail(CodeInvalid, "a done read reports the flag's state")
		}
	case VerdictFailed, VerdictUnsupported:
		if strings.TrimSpace(r.Summary) == "" {
			return fail(CodeInvalid, "a %s verdict needs a summary naming what failed", r.Verdict)
		}
	default:
		return fail(CodeInvalid, "feature_flag verdict must be done, failed or unsupported")
	}
	return nil
}

// Succeeded is true only for a valid done result; failed, unsupported and invalid results all count as failed.
func (r FeatureFlagResult) Succeeded() bool {
	return r.Verdict == VerdictDone && r.Validate() == nil
}

func featureFlagFailed(action FeatureFlagAction, summary string, secrets []string) FeatureFlagResult {
	return FeatureFlagResult{Action: action, Verdict: VerdictFailed, Summary: redactFeatureFlagText(summary, secrets)}
}

func redactFeatureFlagText(text string, secrets []string) string {
	for _, secret := range secrets {
		if secret != "" {
			text = strings.ReplaceAll(text, secret, "[redacted]")
		}
	}
	text = strings.Map(func(char rune) rune {
		if unicode.IsControl(char) || char == '\u2028' || char == '\u2029' {
			return ' '
		}
		return char
	}, strings.ToValidUTF8(RedactRunTokens(text), "?"))
	if len(text) > 500 {
		text = strings.ToValidUTF8(text[:500], "")
	}
	return text
}

func featureFlagHolds(result FeatureFlagResult, secrets []string) bool {
	for _, secret := range secrets {
		if secret == "" {
			continue
		}
		for _, text := range append([]string{string(result.Action), string(result.Verdict), result.Summary, result.State, result.Targeting, result.Link}, slices.Concat(result.Evidence, result.Audiences)...) {
			if strings.Contains(text, secret) {
				return true
			}
		}
	}
	return false
}

// UnsupportedFeatureFlag is the result for an action the provider does not declare.
func UnsupportedFeatureFlag(provider string, action FeatureFlagAction) FeatureFlagResult {
	return FeatureFlagResult{Action: action, Verdict: VerdictUnsupported, Summary: redactFeatureFlagText(fmt.Sprintf("feature_flag provider %s does not support %s", provider, action), nil)}
}

// FeatureFlagResultFrom reads exactly one structured result from a provider's output; anything unreadable, invalid,
// for another action or holding a secret becomes a failed result without the secret.
func FeatureFlagResultFrom(provider string, action FeatureFlagAction, output []byte, secrets ...string) FeatureFlagResult {
	decoder := json.NewDecoder(bytes.NewReader(output))
	decoder.DisallowUnknownFields()
	var result FeatureFlagResult
	if err := decoder.Decode(&result); err != nil {
		return featureFlagFailed(action, fmt.Sprintf("feature_flag provider %s returned an unreadable result for %s", provider, action), secrets)
	} else if err := decoder.Decode(new(json.RawMessage)); err != io.EOF {
		return featureFlagFailed(action, fmt.Sprintf("feature_flag provider %s returned an unreadable result for %s", provider, action), secrets)
	}
	if featureFlagHolds(result, secrets) {
		return featureFlagFailed(action, fmt.Sprintf("feature_flag provider %s returned a result holding its credential for %s", provider, action), secrets)
	}
	if result.Action != action {
		return featureFlagFailed(action, fmt.Sprintf("feature_flag provider %s answered %s with a result for another action", provider, action), secrets)
	}
	if err := result.Validate(); err != nil {
		return featureFlagFailed(action, fmt.Sprintf("feature_flag provider %s returned an invalid result for %s: %v", provider, action, err), secrets)
	}
	return featureFlagTargetingChecked(provider, result, secrets)
}

// featureFlagTargetingChecked enforces that Metronome never alters targeting it did not add: a change that touched
// foreign targeting or a segment is failed, and a read blocked by foreign targeting reports it cannot be summarised.
func featureFlagTargetingChecked(provider string, result FeatureFlagResult, secrets []string) FeatureFlagResult {
	if result.Verdict != VerdictDone {
		return result
	}
	switch {
	case result.Action == FeatureFlagChange && result.Targeting == FeatureFlagTargetingForeign:
		return featureFlagFailed(result.Action, fmt.Sprintf("feature_flag provider %s change would alter targeting Metronome did not add", provider), secrets)
	case result.Action == FeatureFlagChange && result.Targeting == FeatureFlagTargetingSegment:
		return featureFlagFailed(result.Action, fmt.Sprintf("feature_flag provider %s change would edit a segment; Metronome never creates or edits one", provider), secrets)
	case result.Action == FeatureFlagRead && result.Targeting == FeatureFlagTargetingForeign:
		result.State, result.Audiences = FeatureFlagUnsummarised, nil
	}
	return result
}

// CallFeatureFlag sends one request to a provider through run, which alone receives the credential, and returns one result.
// An invalid request or an action the provider does not declare never reaches run.
func CallFeatureFlag(provider FeatureFlagProvider, request FeatureFlagRequest, credential string, run func(request []byte, credential string) ([]byte, error)) FeatureFlagResult {
	secrets := []string{credential}
	if err := provider.Validate(); err != nil {
		return featureFlagFailed(request.Action, err.Error(), secrets)
	}
	if err := request.Validate(); err != nil {
		return featureFlagFailed(request.Action, fmt.Sprintf("feature_flag request to %s refused: %v", provider.Name, err), secrets)
	}
	if !provider.Supports(request.Action) {
		return UnsupportedFeatureFlag(provider.Name, request.Action)
	}
	if c := request.Change; c != nil && c.Audience != "" {
		group, ok := provider.Audiences[c.Audience]
		if !ok {
			return featureFlagFailed(request.Action, fmt.Sprintf("feature_flag provider %s has no group mapped for audience %q; Metronome never creates one", provider.Name, c.Audience), secrets)
		}
		change := *c
		change.Group = group
		request.Change = &change
	}
	body, err := json.Marshal(request)
	if err != nil {
		return featureFlagFailed(request.Action, fmt.Sprintf("feature_flag request to %s could not be encoded", provider.Name), secrets)
	}
	output, err := run(body, credential)
	if err != nil {
		return featureFlagFailed(request.Action, fmt.Sprintf("feature_flag provider %s failed %s: %v", provider.Name, request.Action, err), secrets)
	}
	return FeatureFlagResultFrom(provider.Name, request.Action, output, secrets...)
}
