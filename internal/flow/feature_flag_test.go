package flow_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
)

type fakeFeatureFlags struct {
	supports []flow.FeatureFlagAction
	leak     func(result *flow.FeatureFlagResult, credential string)
	output   []byte
	err      error
	calls    []flow.FeatureFlagRequest
	effects  int
	seen     map[string]fakeFeatureFlagCall
	states   map[string]string
	// audiences holds the audiences a read reports serving, beside its people-facing state.
	audiences map[string][]string
	// foreign holds flags carrying targeting someone else added; segment makes a change report a segment edit.
	foreign   map[string]bool
	segment   bool
	targeting map[string]string
	created   map[string][]string
}

type fakeFeatureFlagCall struct {
	body   string
	output []byte
}

func newFakeFeatureFlags(supports ...flow.FeatureFlagAction) *fakeFeatureFlags {
	return &fakeFeatureFlags{supports: supports, seen: map[string]fakeFeatureFlagCall{}, states: map[string]string{}, audiences: map[string][]string{}, foreign: map[string]bool{}, targeting: map[string]string{}, created: map[string][]string{}}
}

func (f *fakeFeatureFlags) run(body []byte, credential string) ([]byte, error) {
	var request flow.FeatureFlagRequest
	if err := json.Unmarshal(body, &request); err != nil {
		return nil, err
	}
	f.calls = append(f.calls, request)
	if f.err != nil || f.output != nil {
		return f.output, f.err
	}
	result := flow.FeatureFlagResult{Action: request.Action, Verdict: flow.VerdictDone, Link: "https://flags.example.com/acme/" + request.Key}
	if previous, ok := f.seen[request.IdempotencyKey]; ok {
		if previous.body == string(body) {
			return previous.output, nil
		}
		result.Verdict, result.Summary, result.Link = flow.VerdictFailed, "idempotency key "+request.IdempotencyKey+" was used with different arguments", ""
		return json.Marshal(result)
	}
	if !slices.Contains(f.supports, request.Action) {
		return json.Marshal(flow.UnsupportedFeatureFlag("acme-flags", request.Action))
	}
	switch request.Action {
	case flow.FeatureFlagCreate:
		f.effects++
		f.states[request.Key] = "off"
		f.created[request.Key] = request.Variations
		result.Summary = "created " + request.Key
	case flow.FeatureFlagRead:
		result.State, result.Audiences = f.states[request.Key], f.audiences[request.Key]
		if f.foreign[request.Key] {
			result.State, result.Targeting = "rules by another team", flow.FeatureFlagTargetingForeign
		}
	case flow.FeatureFlagChange:
		if c := request.Change; c.Audience != "" {
			// The fake reports, without applying, a change that would touch targeting it did not add or a segment.
			if f.foreign[request.Key] || f.segment {
				result.Targeting = map[bool]string{true: flow.FeatureFlagTargetingSegment, false: flow.FeatureFlagTargetingForeign}[f.segment]
				return json.Marshal(result)
			}
			f.targeting[request.Key+"/"+request.Environment+"/"+c.Group] = fmt.Sprintf("%s@%d", c.Variation, c.Percentage)
			result.Targeting = flow.FeatureFlagTargetingAdded
		}
		f.effects++
		f.states[request.Key] = "changed in " + request.Environment
		result.Summary = "changed " + request.Key
	case flow.FeatureFlagArchive:
		f.effects++
		f.states[request.Key] = "archived"
		result.Summary = "archived " + request.Key
	}
	if f.leak != nil {
		f.leak(&result, credential)
	}
	output, err := json.Marshal(result)
	f.seen[request.IdempotencyKey] = fakeFeatureFlagCall{body: string(body), output: output}
	return output, err
}

var allFeatureFlagActions = flow.FeatureFlagProvider{Name: "acme-flags", CredentialEnv: "ACME_FLAGS_TOKEN", Actions: flow.FeatureFlagActions}

func turnOn() *flow.FeatureFlagChangeSpec { return &flow.FeatureFlagChangeSpec{On: new(true)} }

func TestFeatureFlagEachAction(t *testing.T) {
	fake := newFakeFeatureFlags(flow.FeatureFlagActions...)
	for _, step := range []struct {
		request flow.FeatureFlagRequest
		effects int
		state   string
	}{
		{flow.FeatureFlagRequest{Action: flow.FeatureFlagCreate, IdempotencyKey: "I1/create", Key: "new-export", Project: "acme", Variations: []string{"off", "csv", "xlsx"}}, 1, ""},
		{flow.FeatureFlagRequest{Action: flow.FeatureFlagRead, IdempotencyKey: "I1/read", Key: "new-export"}, 1, "off"},
		{flow.FeatureFlagRequest{Action: flow.FeatureFlagChange, IdempotencyKey: "I1/change", Key: "new-export", Environment: "staging", Change: &flow.FeatureFlagChangeSpec{Variation: "csv", Audience: "beta", Percentage: 25}}, 2, ""},
		{flow.FeatureFlagRequest{Action: flow.FeatureFlagArchive, IdempotencyKey: "I1/archive", Key: "new-export"}, 3, ""},
	} {
		t.Run(string(step.request.Action), func(t *testing.T) {
			result := flow.CallFeatureFlag(mappedFeatureFlags, step.request, "s3cret", fake.run)
			if !result.Succeeded() || result.Action != step.request.Action || result.State != step.state {
				t.Fatalf("result = %+v", result)
			}
			if fake.effects != step.effects {
				t.Fatalf("effects = %d, want %d", fake.effects, step.effects)
			}
		})
	}
}

func TestFeatureFlagUnsupportedActionFailsWithoutEffect(t *testing.T) {
	readOnly := flow.FeatureFlagProvider{Name: "acme-flags", Actions: []flow.FeatureFlagAction{flow.FeatureFlagRead}}
	fake := newFakeFeatureFlags(flow.FeatureFlagRead)
	result := flow.CallFeatureFlag(readOnly, flow.FeatureFlagRequest{Action: flow.FeatureFlagCreate, IdempotencyKey: "I1/create", Key: "new-export"}, "", fake.run)
	if result.Succeeded() || result.Verdict != flow.VerdictUnsupported || result.Validate() != nil || !strings.Contains(result.Summary, "acme-flags") || !strings.Contains(result.Summary, "create") {
		t.Fatalf("declared subset result = %+v", result)
	}
	if len(fake.calls) != 0 || fake.effects != 0 {
		t.Fatalf("provider was called %d times with %d effects", len(fake.calls), fake.effects)
	}

	result = flow.CallFeatureFlag(allFeatureFlagActions, flow.FeatureFlagRequest{Action: flow.FeatureFlagArchive, IdempotencyKey: "I1/archive", Key: "new-export"}, "", fake.run)
	if result.Succeeded() || result.Verdict != flow.VerdictUnsupported || !strings.Contains(result.Summary, "archive") {
		t.Fatalf("adapter-side result = %+v", result)
	}
	if len(fake.calls) != 1 || fake.calls[0].Action != flow.FeatureFlagArchive || fake.effects != 0 {
		t.Fatalf("calls = %+v effects = %d", fake.calls, fake.effects)
	}
}

func TestFeatureFlagRepeatedRequestHasOneEffect(t *testing.T) {
	fake := newFakeFeatureFlags(flow.FeatureFlagActions...)
	request := flow.FeatureFlagRequest{Action: flow.FeatureFlagChange, IdempotencyKey: "I1/step-1", Key: "new-export", Environment: "production", Change: turnOn()}
	first := flow.CallFeatureFlag(allFeatureFlagActions, request, "", fake.run)
	second := flow.CallFeatureFlag(allFeatureFlagActions, request, "", fake.run)
	if !first.Succeeded() || !slices.Equal(first.Evidence, second.Evidence) || first.Summary != second.Summary || first.Link != second.Link {
		t.Fatalf("first = %+v second = %+v", first, second)
	}
	if fake.effects != 1 || len(fake.calls) != 2 {
		t.Fatalf("effects = %d calls = %d, want 1 effect from 2 calls", fake.effects, len(fake.calls))
	}
}

func TestFeatureFlagReusedKeyWithOtherArgumentsIsRefused(t *testing.T) {
	fake := newFakeFeatureFlags(flow.FeatureFlagActions...)
	request := flow.FeatureFlagRequest{Action: flow.FeatureFlagChange, IdempotencyKey: "I1/step-1", Key: "new-export", Environment: "production", Change: turnOn()}
	if result := flow.CallFeatureFlag(allFeatureFlagActions, request, "", fake.run); !result.Succeeded() {
		t.Fatalf("first = %+v", result)
	}
	request.Environment = "staging"
	result := flow.CallFeatureFlag(allFeatureFlagActions, request, "", fake.run)
	if result.Succeeded() || result.Verdict != flow.VerdictFailed || !strings.Contains(result.Summary, "different arguments") {
		t.Fatalf("reused key = %+v", result)
	}
	if fake.effects != 1 {
		t.Fatalf("effects = %d, want 1", fake.effects)
	}
}

func TestFeatureFlagCredentialNeverReachesResult(t *testing.T) {
	const secret = "acme-secret-7f3a9"
	for _, test := range []struct {
		name   string
		leak   func(*flow.FeatureFlagResult, string)
		output []byte
		err    error
	}{
		{name: "summary", leak: func(r *flow.FeatureFlagResult, c string) { r.Summary = "token " + c }},
		{name: "state", leak: func(r *flow.FeatureFlagResult, c string) { r.State = c }},
		{name: "link", leak: func(r *flow.FeatureFlagResult, c string) { r.Link = "https://flags.example.com/?token=" + c }},
		{name: "evidence", leak: func(r *flow.FeatureFlagResult, c string) { r.Evidence = []string{"https://flags.example.com/" + c} }},
		{name: "audiences", leak: func(r *flow.FeatureFlagResult, c string) { r.Audiences = []string{"beta", c} }},
		{name: "unreadable output", output: []byte("token " + secret)},
		{name: "command error", err: errors.New("exit 1: bad token " + secret + "\nretry")},
	} {
		t.Run(test.name, func(t *testing.T) {
			fake := newFakeFeatureFlags(flow.FeatureFlagActions...)
			fake.leak, fake.output, fake.err = test.leak, test.output, test.err
			var sent []byte
			var given string
			run := func(body []byte, credential string) ([]byte, error) {
				sent, given = body, credential
				return fake.run(body, credential)
			}
			result := flow.CallFeatureFlag(allFeatureFlagActions, flow.FeatureFlagRequest{Action: flow.FeatureFlagCreate, IdempotencyKey: "I1/create", Key: "new-export"}, secret, run)
			encoded, err := json.Marshal(result)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(encoded), secret) {
				t.Fatalf("result holds the credential: %s", encoded)
			}
			if result.Succeeded() || result.Verdict != flow.VerdictFailed || result.Validate() != nil {
				t.Fatalf("result = %+v", result)
			}
			if given != secret || strings.Contains(string(sent), secret) {
				t.Fatalf("credential given %q, request %s", given, sent)
			}
		})
	}
}

func TestFeatureFlagReadAudiencesAreBoundedLikeEvidence(t *testing.T) {
	runToken := flow.RunTokenPrefix + "R1_" + strings.Repeat("a", 43)
	tooMany := make([]string, 21)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("audience-%d", i)
	}
	encodedTooMany, _ := json.Marshal(tooMany)
	for name, audiences := range map[string]string{
		"empty entry":       `["beta",""]`,
		"blank entry":       `["beta","  "]`,
		"multi-line":        `["beta\ninternal"]`,
		"control char":      `["beta\u0007"]`,
		"run credential":    `["` + runToken + `"]`,
		"too long":          `["` + strings.Repeat("a", 201) + `"]`,
		"too many":          string(encodedTooMany),
		"repeated":          `["beta","Beta "]`,
		"everyone twice":    `["everyone","100%"]`,
		"not a string list": `"beta"`,
	} {
		t.Run(name, func(t *testing.T) {
			output := `{"action":"read","verdict":"done","state":"beta at 25%","audiences":` + audiences + `}`
			if result := flow.FeatureFlagResultFrom("acme-flags", flow.FeatureFlagRead, []byte(output)); result.Succeeded() || result.Verdict != flow.VerdictFailed || len(result.Audiences) != 0 {
				t.Fatalf("result = %+v, want it failed", result)
			}
		})
	}
	if result := flow.FeatureFlagResultFrom("acme-flags", flow.FeatureFlagRead, []byte(`{"action":"read","verdict":"done","audiences":["beta"]}`)); result.Succeeded() {
		t.Fatalf("a done read with audiences but no state = %+v, want it failed", result)
	}
	output := `{"action":"read","verdict":"done","state":"internal at 100%, beta at 25%","audiences":["internal","beta"]}`
	if result := flow.FeatureFlagResultFrom("acme-flags", flow.FeatureFlagRead, []byte(output)); !result.Succeeded() || result.State != "internal at 100%, beta at 25%" || !slices.Equal(result.Audiences, []string{"internal", "beta"}) {
		t.Fatalf("valid read = %+v", result)
	}
	if result := flow.FeatureFlagResultFrom("acme-flags", flow.FeatureFlagRead, []byte(`{"action":"read","verdict":"done","state":"on","audiences":["internal"],"targeting":"foreign"}`)); !result.Succeeded() || result.State != flow.FeatureFlagUnsummarised || result.Audiences != nil {
		t.Fatalf("foreign read = %+v, want it unsummarised with no audiences", result)
	}
}

func TestFeatureFlagUnreadableOrInvalidResultIsFailed(t *testing.T) {
	for name, output := range map[string]string{
		"empty":              ``,
		"truncated":          `{"action":"read","verdict":"done"`,
		"two results":        `{"action":"read","verdict":"done","state":"on"}{"action":"read","verdict":"done","state":"on"}`,
		"stray brace":        `{"action":"read","verdict":"done","state":"on"}}`,
		"stray bracket":      `{"action":"read","verdict":"done","state":"on"}]`,
		"bracket then value": `{"action":"read","verdict":"done","state":"on"}] {"action":"read","verdict":"done","state":"on"}`,
		"trailing value":     `{"action":"read","verdict":"done","state":"on"} 1`,
		"unknown field":      `{"action":"read","verdict":"done","state":"on","extra":1}`,
		"unknown verdict":    `{"action":"read","verdict":"ok","state":"on"}`,
		"other action":       `{"action":"archive","verdict":"done"}`,
		"read no state":      `{"action":"read","verdict":"done"}`,
		"multi-line":         `{"action":"read","verdict":"done","state":"on\noff"}`,
		"relative link":      `{"action":"read","verdict":"done","state":"on","link":"/flags/new-export"}`,
		"link with user":     `{"action":"read","verdict":"done","state":"on","link":"https://pat:pw@flags.example.com/"}`,
		"failed no why":      `{"action":"read","verdict":"failed"}`,
	} {
		t.Run(name, func(t *testing.T) {
			result := flow.FeatureFlagResultFrom("acme-flags", flow.FeatureFlagRead, []byte(output))
			if result.Succeeded() || result.Verdict != flow.VerdictFailed || result.Action != flow.FeatureFlagRead || result.Validate() != nil {
				t.Fatalf("result = %+v", result)
			}
		})
	}
	if result := flow.FeatureFlagResultFrom("acme-flags", flow.FeatureFlagRead, []byte(`{"action":"read","verdict":"done","state":"on","link":"https://flags.example.com/new-export"}`)); !result.Succeeded() {
		t.Fatalf("valid result = %+v", result)
	}
	if result := flow.FeatureFlagResultFrom("acme-flags", flow.FeatureFlagRead, []byte("{\"action\":\"read\",\"verdict\":\"done\",\"state\":\"on\"}\n")); !result.Succeeded() {
		t.Fatalf("valid result with trailing newline = %+v", result)
	}
}

func TestFeatureFlagInvalidRequestNeverRuns(t *testing.T) {
	for name, request := range map[string]flow.FeatureFlagRequest{
		"no idempotency key": {Action: flow.FeatureFlagRead, Key: "new-export"},
		"unknown action":     {Action: "delete", IdempotencyKey: "k", Key: "new-export"},
		"one variation":      {Action: flow.FeatureFlagCreate, IdempotencyKey: "k", Key: "new-export", Variations: []string{"on"}},
		"change without env": {Action: flow.FeatureFlagChange, IdempotencyKey: "k", Key: "new-export", Change: turnOn()},
		"change both kinds":  {Action: flow.FeatureFlagChange, IdempotencyKey: "k", Key: "new-export", Environment: "staging", Change: &flow.FeatureFlagChangeSpec{On: new(true), Audience: "beta"}},
		"percentage over":    {Action: flow.FeatureFlagChange, IdempotencyKey: "k", Key: "new-export", Environment: "staging", Change: &flow.FeatureFlagChangeSpec{Variation: "on", Audience: "beta", Percentage: 101}},
	} {
		t.Run(name, func(t *testing.T) {
			fake := newFakeFeatureFlags(flow.FeatureFlagActions...)
			result := flow.CallFeatureFlag(allFeatureFlagActions, request, "", fake.run)
			if result.Succeeded() || result.Verdict != flow.VerdictFailed || len(fake.calls) != 0 {
				t.Fatalf("result = %+v calls = %d", result, len(fake.calls))
			}
		})
	}
	if err := (flow.FeatureFlagProvider{Name: "acme-flags", CredentialEnv: "acme token", Actions: flow.FeatureFlagActions}).Validate(); err == nil {
		t.Fatal("a credential that is not an environment variable name was accepted")
	}
}

var mappedFeatureFlags = flow.FeatureFlagProvider{Name: "acme-flags", CredentialEnv: "ACME_FLAGS_TOKEN", Actions: flow.FeatureFlagActions,
	Audiences: map[string]string{"beta": "segment-beta-testers", "internal": "segment-staff"}}

func targetBeta(key string) flow.FeatureFlagRequest {
	return flow.FeatureFlagRequest{Action: flow.FeatureFlagChange, IdempotencyKey: key + "/beta", Key: key, Environment: "staging",
		Change: &flow.FeatureFlagChangeSpec{Variation: "csv", Audience: "beta", Percentage: 25}}
}

func TestFeatureFlagMatchedAudienceOnANewFlagNeedsNoPerson(t *testing.T) {
	fake := newFakeFeatureFlags(flow.FeatureFlagActions...)
	created := flow.CallFeatureFlag(mappedFeatureFlags, flow.FeatureFlagRequest{Action: flow.FeatureFlagCreate, IdempotencyKey: "I1/create", Key: "new-export", Variations: []string{"off", "csv", "xlsx", "pdf"}}, "", fake.run)
	if !created.Succeeded() || !slices.Equal(fake.created["new-export"], []string{"off", "csv", "xlsx", "pdf"}) {
		t.Fatalf("create with four variations = %+v, provider set up %v", created, fake.created["new-export"])
	}
	result := flow.CallFeatureFlag(mappedFeatureFlags, targetBeta("new-export"), "", fake.run)
	if !result.Succeeded() || result.Targeting != flow.FeatureFlagTargetingAdded {
		t.Fatalf("targeted change = %+v", result)
	}
	if got := fake.targeting["new-export/staging/segment-beta-testers"]; got != "csv@25" || fake.calls[1].Change.Group != "segment-beta-testers" {
		t.Fatalf("provider targeting = %v, request = %+v", fake.targeting, fake.calls[1].Change)
	}
	update := targetBeta("new-export")
	update.IdempotencyKey, update.Change.Percentage = "new-export/beta-50", 50
	if result := flow.CallFeatureFlag(mappedFeatureFlags, update, "", fake.run); !result.Succeeded() || fake.targeting["new-export/staging/segment-beta-testers"] != "csv@50" {
		t.Fatalf("updated targeting = %+v, %v", result, fake.targeting)
	}
}

func TestFeatureFlagUnknownAudienceFailsWithoutCallingTheProvider(t *testing.T) {
	fake := newFakeFeatureFlags(flow.FeatureFlagActions...)
	request := targetBeta("new-export")
	request.Change.Audience = "everyone-in-europe"
	result := flow.CallFeatureFlag(mappedFeatureFlags, request, "", fake.run)
	if result.Succeeded() || result.Verdict != flow.VerdictFailed || !strings.Contains(result.Summary, `no group mapped for audience "everyone-in-europe"`) || len(fake.calls) != 0 {
		t.Fatalf("unknown audience = %+v, calls = %d", result, len(fake.calls))
	}
	if result := flow.CallFeatureFlag(allFeatureFlagActions, targetBeta("new-export"), "", fake.run); result.Succeeded() || len(fake.calls) != 0 {
		t.Fatalf("a provider without audiences ran a targeted change: %+v", result)
	}
}

func TestFeatureFlagChangeNeverAltersTargetingMetronomeDidNotAdd(t *testing.T) {
	fake := newFakeFeatureFlags(flow.FeatureFlagActions...)
	fake.foreign["old-export"] = true
	result := flow.CallFeatureFlag(mappedFeatureFlags, targetBeta("old-export"), "", fake.run)
	if result.Succeeded() || result.Verdict != flow.VerdictFailed || !strings.Contains(result.Summary, "targeting Metronome did not add") || fake.effects != 0 {
		t.Fatalf("foreign targeting change = %+v, effects = %d", result, fake.effects)
	}
	fake.segment = true
	result = flow.CallFeatureFlag(mappedFeatureFlags, targetBeta("new-export"), "", fake.run)
	if result.Succeeded() || !strings.Contains(result.Summary, "would edit a segment") || fake.effects != 0 {
		t.Fatalf("segment edit = %+v, effects = %d", result, fake.effects)
	}
	read := flow.CallFeatureFlag(mappedFeatureFlags, flow.FeatureFlagRequest{Action: flow.FeatureFlagRead, IdempotencyKey: "old/read", Key: "old-export", Environment: "staging"}, "", fake.run)
	if !read.Succeeded() || read.State != flow.FeatureFlagUnsummarised || read.Targeting != flow.FeatureFlagTargetingForeign {
		t.Fatalf("read of foreign targeting = %+v", read)
	}
	for name, output := range map[string]string{
		"targeting on archive": `{"action":"archive","verdict":"done","targeting":"added"}`,
		"segment on read":      `{"action":"read","verdict":"done","state":"on","targeting":"segment"}`,
		"unknown targeting":    `{"action":"change","verdict":"done","targeting":"mine"}`,
	} {
		action := flow.FeatureFlagAction(strings.Split(strings.Split(output, `"action":"`)[1], `"`)[0])
		if result := flow.FeatureFlagResultFrom("acme-flags", action, []byte(output)); result.Succeeded() {
			t.Fatalf("%s accepted: %+v", name, result)
		}
	}
}

// badFeatureFlagAudiences are audiences settings of the right shape that break the provider's audiences limits.
var badFeatureFlagAudiences = map[string]string{
	"21 names":    featureFlagAudiencesText(21),
	"empty group": `{"beta":" "}`,
	"empty name":  `{"":"segment-beta-testers"}`,
	"multi-line":  `{"be\nta":"segment-beta-testers"}`,
	"long group":  `{"beta":"` + strings.Repeat("g", 201) + `"}`,
}

// featureFlagAudiencesText is an audiences setting mapping n distinct names to one group.
func featureFlagAudiencesText(n int) string {
	names := make([]string, n)
	for i := range names {
		names[i] = fmt.Sprintf(`"a%d":"g"`, i)
	}
	return "{" + strings.Join(names, ",") + "}"
}

func TestFeatureFlagAudiencesSettingMapsEachNameOnce(t *testing.T) {
	audiences, err := flow.ParseFeatureFlagAudiences(`{"beta":"segment-beta-testers","internal":"segment-staff"}`)
	if err != nil || len(audiences) != 2 || audiences["beta"] != "segment-beta-testers" {
		t.Fatalf("audiences = %v, %v", audiences, err)
	}
	for _, text := range []string{`{"beta":"a","beta":"b"}`, `["beta"]`, `{"beta":1}`, `{"beta":"a"} {}`} {
		if _, err := flow.ParseFeatureFlagAudiences(text); err == nil {
			t.Fatalf("%s was accepted", text)
		}
	}
	// The setting is held to the provider's audiences limits when it is read, so it never reaches the provider.
	for name, text := range badFeatureFlagAudiences {
		if audiences, err := flow.ParseFeatureFlagAudiences(text); flow.CodeOf(err) != flow.CodeInvalid || audiences != nil {
			t.Fatalf("%s: %s = %v, %v", name, text, audiences, err)
		}
	}
	if audiences, err := flow.ParseFeatureFlagAudiences(featureFlagAudiencesText(20)); err != nil || len(audiences) != 20 {
		t.Fatalf("20 audiences = %v, %v", audiences, err)
	}
	if err := (flow.FeatureFlagProvider{Name: "acme-flags", Actions: flow.FeatureFlagActions, Audiences: map[string]string{"beta": ""}}).Validate(); err == nil {
		t.Fatal("an audience mapped to no group was accepted")
	}
}
