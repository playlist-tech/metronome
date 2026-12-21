package flow

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
)

const (
	EvWorkstreamFeatureFlagSet = "workstream_feature_flag_set"
	EvFeatureFlagRefused       = "feature_flag_refused"
	PublisherStageFeatureFlag  = "feature_flag"
	maxFeatureFlagEnvironments = 20
)

const (
	FeatureFlagAtPlanApproved    = "plan_approved"
	FeatureFlagAtSliceStarted    = "slice_started"
	FeatureFlagAtSliceMerged     = "slice_merged"
	FeatureFlagAtDeployFinished  = "deploy_finished"
	FeatureFlagAtRolloutStep     = "rollout_step"
	FeatureFlagAtReleaseFinished = "release_finished"
	FeatureFlagAtCleanupDeployed = "cleanup_deployed"
)

var FeatureFlagPoints = []string{FeatureFlagAtPlanApproved, FeatureFlagAtSliceStarted, FeatureFlagAtSliceMerged, FeatureFlagAtDeployFinished, FeatureFlagAtRolloutStep, FeatureFlagAtReleaseFinished}

// featureFlagStagePoints are the stage names at took before workflow points; they stay valid but name no point.
var featureFlagStagePoints = []string{StageRefine, StagePlan, StageExecute, StageTest, StageReview, StageDeploy, StageRelease}

func featureFlagPointsFor(action FeatureFlagAction) []string {
	if action == FeatureFlagArchive {
		return []string{FeatureFlagAtCleanupDeployed}
	}
	return FeatureFlagPoints
}

type FeatureFlagActionSettings struct {
	Enabled        bool     `json:"enabled"`
	At             string   `json:"at,omitempty"`
	Environments   []string `json:"environments,omitempty"`
	Confirm        bool     `json:"confirm"`
	DependentsWait bool     `json:"dependents_wait"`
}

type FeatureFlagSettings struct {
	Create       FeatureFlagActionSettings `json:"create"`
	Read         FeatureFlagActionSettings `json:"read"`
	Change       FeatureFlagActionSettings `json:"change"`
	Archive      FeatureFlagActionSettings `json:"archive"`
	ExposureWait bool                      `json:"exposure_wait"`
}

type PartialFeatureFlagAction struct {
	Enabled        *bool     `json:"enabled,omitempty"`
	At             *string   `json:"at,omitempty"`
	Environments   *[]string `json:"environments,omitempty"`
	Confirm        *bool     `json:"confirm,omitempty"`
	DependentsWait *bool     `json:"dependents_wait,omitempty"`
}

type PartialFeatureFlagSettings struct {
	Create       PartialFeatureFlagAction `json:"create,omitzero"`
	Read         PartialFeatureFlagAction `json:"read,omitzero"`
	Change       PartialFeatureFlagAction `json:"change,omitzero"`
	Archive      PartialFeatureFlagAction `json:"archive,omitzero"`
	ExposureWait *bool                    `json:"exposure_wait,omitempty"`
}

func (s *FeatureFlagSettings) action(action FeatureFlagAction) *FeatureFlagActionSettings {
	return pickFeatureFlagAction(action, &s.Create, &s.Read, &s.Change, &s.Archive)
}

func (p *PartialFeatureFlagSettings) action(action FeatureFlagAction) *PartialFeatureFlagAction {
	return pickFeatureFlagAction(action, &p.Create, &p.Read, &p.Change, &p.Archive)
}

func pickFeatureFlagAction[T any](action FeatureFlagAction, create, read, change, archive *T) *T {
	switch action {
	case FeatureFlagCreate:
		return create
	case FeatureFlagRead:
		return read
	case FeatureFlagChange:
		return change
	case FeatureFlagArchive:
		return archive
	}
	return nil
}

var featureFlagFields = func() []settingField[PartialFeatureFlagSettings, FeatureFlagSettings] {
	type P = PartialFeatureFlagSettings
	type V = FeatureFlagSettings
	var fields []settingField[P, V]
	for _, action := range FeatureFlagActions {
		prefix := "feature_flag." + string(action) + "."
		own := func(p *P) *PartialFeatureFlagAction { return p.action(action) }
		value := func(s *V) *FeatureFlagActionSettings { return s.action(action) }
		fields = append(fields,
			scalarSetting(prefix+"enabled", func(p *P) **bool { return &own(p).Enabled }, func(s *V) *bool { return &value(s).Enabled }),
			scalarSetting(prefix+"at", func(p *P) **string { return &own(p).At }, func(s *V) *string { return &value(s).At }),
			setting(prefix+"environments", func(p *P) **[]string { return &own(p).Environments }, func(s *V) *[]string { return &value(s).Environments }, slices.Equal[[]string]),
			scalarSetting(prefix+"confirm", func(p *P) **bool { return &own(p).Confirm }, func(s *V) *bool { return &value(s).Confirm }),
			scalarSetting(prefix+"dependents_wait", func(p *P) **bool { return &own(p).DependentsWait }, func(s *V) *bool { return &value(s).DependentsWait }),
		)
	}
	return append(fields, scalarSetting("feature_flag.exposure_wait", func(p *P) **bool { return &p.ExposureWait }, func(s *V) *bool { return &s.ExposureWait }))
}()

var defaultFeatureFlagSettings FeatureFlagSettings

func (p PartialFeatureFlagSettings) Check() (string, error) {
	for _, action := range FeatureFlagActions {
		settings := p.action(action)
		prefix := "feature_flag." + string(action) + "."
		if at := settings.At; at != nil && *at != "" && !slices.Contains(featureFlagPointsFor(action), *at) && !slices.Contains(featureFlagStagePoints, *at) {
			return prefix + "at", fail(CodeInvalid, "feature_flag %s at must be one of %s", action, strings.Join(featureFlagPointsFor(action), ", "))
		}
		if settings.Environments != nil {
			if err := checkFeatureFlagEnvironments(action, *settings.Environments); err != nil {
				return prefix + "environments", err
			}
		}
	}
	return "", nil
}

func checkFeatureFlagEnvironments(action FeatureFlagAction, environments []string) error {
	if len(environments) > maxFeatureFlagEnvironments {
		return fail(CodeInvalid, "feature_flag %s lists more than %d environments", action, maxFeatureFlagEnvironments)
	}
	for i, environment := range environments {
		if !ValidWorkstreamName(environment) {
			return fail(CodeInvalid, "feature_flag %s environment %q must be lowercase letters, digits, dots, dashes or underscores", action, environment)
		}
		if slices.Contains(environments[:i], environment) {
			return fail(CodeInvalid, "feature_flag %s lists environment %q twice", action, environment)
		}
	}
	return nil
}

func (s FeatureFlagSettings) Validate() error {
	if err := s.validateActions(); err != nil {
		return err
	}
	if refusal := s.exposureWaitRefusal(); refusal != "" {
		return fail(CodeInvalid, "%s", refusal)
	}
	return nil
}

func (s FeatureFlagSettings) validateActions() error {
	for _, action := range FeatureFlagActions {
		settings := s.action(action)
		partial := PartialFeatureFlagSettings{}
		*partial.action(action) = PartialFeatureFlagAction{Enabled: &settings.Enabled, At: &settings.At, Environments: &settings.Environments}
		if _, err := partial.Check(); err != nil {
			return err
		}
		if settings.Enabled && settings.At == "" {
			return fail(CodeInvalid, "feature_flag %s is on and needs at, the workflow point where it runs", action)
		}
	}
	return nil
}

func (ws Workstream) FeatureFlagSettings() FeatureFlagSettings {
	return resolveSettings(featureFlagFields, defaultFeatureFlagSettings, ws.settingDefaults().FeatureFlag, ws.OwnFeatureFlag)
}

type featureFlagSettingsSet struct {
	Own        *[]string           `json:"own,omitempty"`
	Workstream string              `json:"workstream"`
	Settings   FeatureFlagSettings `json:"settings"`
}

func (e *Engine) SetFeatureFlagSettings(ctx context.Context, actor, requestID, workstream string, partial PartialFeatureFlagSettings) (Result, error) {
	return e.manage(ctx, actor, requestID, workstream, func(d *decider, ws *Workstream) error {
		before := ws.FeatureFlagSettings()
		settings, err := before.ApplyPartial(partial, ws.OwnFeatureFlag.ExposureWait)
		if err != nil {
			return err
		}
		if own, changed := settingsUpdate(featureFlagFields, ws.OwnFeatureFlag, partial, before, settings); changed {
			d.emit(EvWorkstreamFeatureFlagSet, featureFlagSettingsSet{Workstream: workstream, Settings: settings, Own: own})
		}
		return nil
	})
}

// ApplyPartial is the settings that result from layering partial over s, refused with the error the server gives when
// they are not valid together. ownWait is the exposure_wait the workstream sets itself, nil when it inherits it: the
// exposure_wait precondition is only enforced when the workstream's own value is on. It reads nothing but its
// arguments, so a caller holding the resolved settings can run the same validation SetFeatureFlagSettings runs.
func (s FeatureFlagSettings) ApplyPartial(partial PartialFeatureFlagSettings, ownWait *bool) (FeatureFlagSettings, error) {
	if _, err := partial.Check(); err != nil {
		return s, err
	}
	settings := resolveSettings(featureFlagFields, s, partial)
	if err := settings.validateActions(); err != nil {
		return s, err
	}
	if partial.ExposureWait != nil {
		ownWait = partial.ExposureWait
	}
	if ownWait != nil && *ownWait {
		if refusal := settings.exposureWaitRefusal(); refusal != "" {
			return s, fail(CodeInvalid, "%s", refusal)
		}
	}
	return settings, nil
}

func (ws *Workstream) featureFlagPublisher() *StoredPublisher {
	for _, name := range slices.Sorted(maps.Keys(ws.Publishers)) {
		if p := ws.Publishers[name]; p.Stage == PublisherStageFeatureFlag {
			return p
		}
	}
	return nil
}

func (ws *Workstream) featureFlagRefusal(provider string, request FeatureFlagRequest) string {
	bound := ws.featureFlagPublisher()
	if bound == nil || bound.Paused {
		return "no feature_flag provider is registered for this workstream"
	}
	if bound.Command != provider {
		return fmt.Sprintf("feature_flag provider %s is not the command bound to this workstream", provider)
	}
	settings := ws.FeatureFlagSettings()
	action := settings.action(request.Action)
	if !action.Enabled {
		return fmt.Sprintf("feature_flag %s is off for this workstream", request.Action)
	}
	if !slices.Contains(action.Environments, request.Environment) {
		return fmt.Sprintf("feature_flag %s is not allowed in environment %q: the workstream lists %s", request.Action, request.Environment, strings.Join(action.Environments, ", "))
	}
	return ""
}

// featureFlagRunRequest returns the request a queued action sends now and featureFlagRefusal for it. An action whose
// plan named no project takes the project bound to the workstream's provider at this moment; one whose plan named a
// project is refused unless it is that bound project, so a declaration never redirects the provider elsewhere.
func (ws *Workstream) featureFlagRunRequest(provider string, run FeatureFlagRun) (FeatureFlagRequest, string) {
	request := run.Request
	if refusal := ws.featureFlagRefusal(provider, request); refusal != "" {
		return request, refusal
	}
	project := ws.featureFlagPublisher().Params["project"]
	if !run.DeclaredProject {
		request.Project = project
	} else if request.Project != project {
		return request, fmt.Sprintf("feature_flag project %q is not the project %q bound to this workstream's provider", request.Project, project)
	}
	return request, ""
}

type featureFlagRefused struct {
	Workstream  string            `json:"workstream"`
	Provider    string            `json:"provider"`
	Action      FeatureFlagAction `json:"action"`
	Key         string            `json:"key"`
	Environment string            `json:"environment,omitempty"`
	Reason      string            `json:"reason"`
}

// CallWorkstreamFeatureFlag records and returns a refusal, without calling run, unless the workstream permits the action.
func (e *Engine) CallWorkstreamFeatureFlag(ctx context.Context, actor, requestID, workstream string, provider FeatureFlagProvider, request FeatureFlagRequest, credential string, run func(request []byte, credential string) ([]byte, error)) (FeatureFlagResult, error) {
	secrets := []string{credential}
	if err := request.Validate(); err != nil {
		return featureFlagFailed(request.Action, fmt.Sprintf("feature_flag request to %s refused: %v", provider.Name, err), secrets), nil
	}
	refusal := ""
	res, err := e.manage(ctx, actor, requestID, workstream, func(d *decider, ws *Workstream) error {
		if refusal = ws.featureFlagRefusal(provider.Name, request); refusal != "" {
			d.emit(EvFeatureFlagRefused, featureFlagRefused{Workstream: workstream, Provider: provider.Name, Action: request.Action, Key: request.Key, Environment: request.Environment, Reason: refusal})
		}
		return nil
	})
	if err != nil {
		return FeatureFlagResult{}, err
	}
	// A reused request ID replays its events without running the gate again, so the recorded refusal stands.
	if res.Duplicate {
		for _, ev := range res.Events {
			var p featureFlagRefused
			if ev.Type == EvFeatureFlagRefused && json.Unmarshal(ev.Data, &p) == nil {
				return featureFlagFailed(request.Action, p.Reason, secrets), nil
			}
		}
		return FeatureFlagResult{}, fail(CodeConflict, "request ID was already used by a different operation")
	}
	if refusal != "" {
		return featureFlagFailed(request.Action, refusal, secrets), nil
	}
	return CallFeatureFlag(provider, request, credential, run), nil
}

func (s *State) applyFeatureFlag(e Event) error {
	switch e.Type {
	case EvWorkstreamFeatureFlagSet:
		var p featureFlagSettingsSet
		if err := json.Unmarshal(e.Data, &p); err != nil {
			return err
		}
		ws := s.Workstreams[p.Workstream]
		if ws == nil {
			return errUnknown("workstream", p.Workstream)
		}
		if err := p.Settings.validateActions(); err != nil {
			return err
		}
		return replaySettings(featureFlagFields, &ws.OwnFeatureFlag, &ws.stored.featureFlag, defaultFeatureFlagSettings, p.Settings, p.Own)
	case EvFeatureFlagRefused:
		var p featureFlagRefused
		if err := json.Unmarshal(e.Data, &p); err != nil {
			return err
		}
		if s.Workstreams[p.Workstream] == nil {
			return errUnknown("workstream", p.Workstream)
		}
	}
	return nil
}
