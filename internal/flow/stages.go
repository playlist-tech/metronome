package flow

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

const (
	StageBacklog = "backlog"
	StageRefine  = "refine"
	StagePlan    = "plan"
	StageExecute = "execute"
	StageTest    = "test"
	StageReview  = "review"
	StageDeploy  = "deploy"
	StageRelease = "release"

	EvWorkstreamStagesSet = "workstream_stages_set"
	EvStageSkipped        = "stage_skipped"

	SkipCriteriaPresent = "present"
	SkipCriteriaNone    = "none"

	maxStageSkipRules = 20
)

var StageVocabulary = []string{StageBacklog, StageRefine, StagePlan, StageExecute, StageTest, StageReview, StageDeploy, StageRelease}

var DefaultStages = []string{StagePlan, StageExecute, StageReview, StageRelease}

var requiredStages = []string{StagePlan, StageExecute, StageReview}

var SkippableStages = []string{StageRefine, StageTest, StageRelease}

type StageSkipRule struct {
	Stage    string `json:"stage"`
	MaxTier  *int   `json:"max_tier,omitempty"`
	Label    string `json:"label,omitempty"`
	Criteria string `json:"criteria,omitempty"`
}

type StageSkip struct {
	Stage string        `json:"stage"`
	Rule  StageSkipRule `json:"rule"`
}

type workstreamStages struct {
	Workstream string          `json:"workstream"`
	Stages     []string        `json:"stages"`
	Skips      []StageSkipRule `json:"stage_skips,omitempty"`
}

type stageSkipped struct {
	ItemID     string        `json:"item_id"`
	Workstream string        `json:"workstream"`
	Stage      string        `json:"stage"`
	Rule       StageSkipRule `json:"rule"`
	Reason     string        `json:"reason"`
}

func NormaliseStages(stages []string) ([]string, error) {
	chosen := map[string]bool{}
	for _, stage := range stages {
		name := strings.ToLower(strings.TrimSpace(stage))
		if !slices.Contains(StageVocabulary, name) {
			return nil, fail(CodeInvalid, "unknown stage %q: stages are %s", stage, strings.Join(StageVocabulary, ", "))
		}
		chosen[name] = true
	}
	for _, stage := range requiredStages {
		if !chosen[stage] {
			return nil, fail(CodeInvalid, "stages must include plan, execute and review")
		}
	}
	normal := []string{}
	for _, stage := range StageVocabulary {
		if chosen[stage] && stage != StageBacklog {
			normal = append(normal, stage)
		}
	}
	return normal, nil
}

func NormaliseStageSkips(rules []StageSkipRule, stages []string) ([]StageSkipRule, error) {
	if len(rules) > maxStageSkipRules {
		return nil, fail(CodeInvalid, "at most %d stage skip rules", maxStageSkipRules)
	}
	var normal []StageSkipRule
	for _, rule := range rules {
		rule.Stage = strings.ToLower(strings.TrimSpace(rule.Stage))
		rule.Label = strings.TrimSpace(rule.Label)
		if rule.Label != "" {
			label, err := NormaliseLabel(rule.Label)
			if err != nil {
				return nil, fail(CodeInvalid, "stage skip rule for %s: label %s", rule.Stage, err.(*Error).Message)
			}
			rule.Label = label
		}
		if !slices.Contains(SkippableStages, rule.Stage) {
			return nil, fail(CodeInvalid, "stage skip rule for %q: only refine, test and release can be skipped", rule.Stage)
		}
		if !slices.Contains(stages, rule.Stage) {
			return nil, fail(CodeInvalid, "stage skip rule for %s: the workstream does not use %s", rule.Stage, rule.Stage)
		}
		if rule.MaxTier == nil && rule.Label == "" && rule.Criteria == "" {
			return nil, fail(CodeInvalid, "stage skip rule for %s needs max_tier, label or criteria", rule.Stage)
		}
		if rule.MaxTier != nil {
			if *rule.MaxTier < 0 || *rule.MaxTier > 3 {
				return nil, fail(CodeInvalid, "stage skip rule for %s: max_tier must be 0 to 3", rule.Stage)
			}
			tier := *rule.MaxTier
			rule.MaxTier = &tier
		}
		if rule.Criteria != "" && rule.Criteria != SkipCriteriaPresent && rule.Criteria != SkipCriteriaNone {
			return nil, fail(CodeInvalid, "stage skip rule for %s: criteria must be present or none", rule.Stage)
		}
		normal = append(normal, rule)
	}
	return normal, nil
}

func (rule StageSkipRule) String() string {
	var conditions []string
	if rule.MaxTier != nil {
		conditions = append(conditions, fmt.Sprintf("tier at most %d", *rule.MaxTier))
	}
	if rule.Label != "" {
		conditions = append(conditions, "label "+rule.Label)
	}
	switch rule.Criteria {
	case SkipCriteriaPresent:
		conditions = append(conditions, "acceptance criteria present")
	case SkipCriteriaNone:
		conditions = append(conditions, "no acceptance criteria")
	}
	return strings.Join(conditions, ", ")
}

func (rule StageSkipRule) matches(it *Item, tier int, tierKnown bool) bool {
	if rule.MaxTier != nil && (!tierKnown || tier > *rule.MaxTier) {
		return false
	}
	if rule.Label != "" && !slices.ContainsFunc(it.Labels, func(label string) bool { return strings.EqualFold(label, rule.Label) }) {
		return false
	}
	switch rule.Criteria {
	case SkipCriteriaPresent:
		return len(it.Criteria) > 0
	case SkipCriteriaNone:
		return len(it.Criteria) == 0
	}
	return true
}

func equalStageSkipRule(left, right StageSkipRule) bool {
	return left.Stage == right.Stage && left.Label == right.Label && left.Criteria == right.Criteria &&
		(left.MaxTier == nil) == (right.MaxTier == nil) && (left.MaxTier == nil || *left.MaxTier == *right.MaxTier)
}

func (ws Workstream) Stages() []string {
	if ws.OwnStages != nil {
		return slices.Clone(ws.OwnStages)
	}
	return slices.Clone(DefaultStages)
}

func (ws Workstream) UsesStage(stage string) bool {
	if stage == StageBacklog {
		return true
	}
	if ws.OwnStages != nil {
		return slices.Contains(ws.OwnStages, stage)
	}
	return slices.Contains(DefaultStages, stage)
}

func (s *State) usesStage(workstream, stage string) bool {
	ws := s.Workstreams[workstream]
	if ws == nil {
		return slices.Contains(DefaultStages, stage) || stage == StageBacklog
	}
	return ws.UsesStage(stage)
}

func (it Item) Skipped(stage string) bool {
	return slices.ContainsFunc(it.SkippedStages, func(skip StageSkip) bool { return skip.Stage == stage })
}

func (e *Engine) SetWorkstreamStages(ctx context.Context, actor, requestID, workstream string, stages []string, skips []StageSkipRule) (Result, error) {
	return e.manage(ctx, actor, requestID, workstream, func(d *decider, ws *Workstream) error {
		normal, err := NormaliseStages(stages)
		if err != nil {
			return err
		}
		rules, err := NormaliseStageSkips(skips, normal)
		if err != nil {
			return err
		}
		if ws.UsesStage(StageRelease) && !slices.Contains(normal, StageRelease) {
			for _, it := range d.s.Items {
				if it.Workstream == workstream && (it.Status == ItemAwaitingRelease || it.Status == ItemReleasing || it.HoldsRelease) {
					if ctx.Value(instanceConfigKey{}) == true {
						d.note("workstream %s keeps its stages: item %s is in or waiting for Release, so Release stays on until a restart after it finishes", workstream, it.ID)
						return nil
					}
					return fail(CodeConflict, "item %s is in or waiting for Release; finish or drop it before turning Release off", it.ID)
				}
			}
		}
		if ws.UsesStage(StageRefine) && !slices.Contains(normal, StageRefine) {
			for _, it := range d.s.Items {
				if it.Workstream == workstream && it.Status == ItemRefining {
					if ctx.Value(instanceConfigKey{}) == true {
						d.note("workstream %s keeps its stages: item %s is in Refine, so Refine stays on until a restart after it leaves", workstream, it.ID)
						return nil
					}
					return fail(CodeConflict, "item %s is in Refine; finish refining or drop it (refine drop ITEM) before turning Refine off", it.ID)
				}
			}
		}
		if ws.OwnStages == nil || !slices.Equal(ws.OwnStages, normal) || !slices.EqualFunc(ws.StageSkips, rules, equalStageSkipRule) {
			d.emit(EvWorkstreamStagesSet, workstreamStages{Workstream: workstream, Stages: normal, Skips: rules})
		}
		return nil
	})
}

func (d *decider) recordStageSkips(it *Item, tier int, tierKnown bool, stages ...string) {
	ws := d.s.Workstreams[it.Workstream]
	if ws == nil {
		return
	}
	for _, stage := range stages {
		if !ws.UsesStage(stage) || it.Skipped(stage) {
			continue
		}
		for _, rule := range ws.StageSkips {
			if rule.Stage == stage && rule.matches(it, tier, tierKnown) {
				d.emit(EvStageSkipped, stageSkipped{ItemID: it.ID, Workstream: it.Workstream, Stage: stage, Rule: rule, Reason: rule.String()})
				break
			}
		}
	}
}

func (s *State) applyWorkstreamStagesSet(p workstreamStages) error {
	ws := s.Workstreams[p.Workstream]
	if ws == nil {
		return errUnknown("workstream", p.Workstream)
	}
	normal, err := NormaliseStages(p.Stages)
	if err != nil {
		return err
	}
	rules, err := NormaliseStageSkips(p.Skips, normal)
	if err != nil {
		return err
	}
	ws.OwnStages, ws.StageSkips = normal, rules
	return nil
}

func (s *State) applyStageSkipped(p stageSkipped) error {
	it := s.Items[p.ItemID]
	if it == nil {
		return errUnknown("item", p.ItemID)
	}
	if !it.Skipped(p.Stage) {
		it.SkippedStages = append(it.SkippedStages, StageSkip{Stage: p.Stage, Rule: p.Rule})
	}
	return nil
}

func (v WorkstreamView) MarshalJSON() ([]byte, error) {
	type plain WorkstreamView
	return json.Marshal(struct {
		plain
		Limits map[string]int `json:"limits"`
		Usage  map[string]int `json:"usage"`
	}{plain(v), v.Limits.used(v.Stages), v.Usage.used(v.Stages)})
}

func (l StageLimits) used(stages []string) map[string]int {
	counts := map[string]int{"ready": l.Ready, StagePlan: l.Plan, StageExecute: l.Execute, StageReview: l.Review}
	if slices.Contains(stages, StageRefine) {
		counts[StageRefine] = l.Refine
	}
	if stages == nil || slices.Contains(stages, StageRelease) {
		counts[StageRelease] = l.Release
	}
	return counts
}

func ParseStageSkips(text string) ([]StageSkipRule, error) {
	rules := []StageSkipRule{}
	for _, part := range strings.Split(text, ";") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		stage, conditions, found := strings.Cut(part, ":")
		if !found {
			return nil, fail(CodeInvalid, "stage skip %q must be STAGE:CONDITION,...", part)
		}
		rule := StageSkipRule{Stage: strings.TrimSpace(stage)}
		for _, condition := range strings.Split(conditions, ",") {
			key, value, _ := strings.Cut(strings.TrimSpace(condition), "=")
			value = strings.TrimSpace(value)
			switch strings.TrimSpace(key) {
			case "max_tier":
				var tier int
				if _, err := fmt.Sscanf(value, "%d", &tier); err != nil || fmt.Sprint(tier) != value {
					return nil, fail(CodeInvalid, "stage skip %q: max_tier must be a number", part)
				}
				rule.MaxTier = &tier
			case "label":
				rule.Label = value
			case "criteria":
				rule.Criteria = value
			default:
				return nil, fail(CodeInvalid, "stage skip %q: conditions are max_tier, label and criteria", part)
			}
		}
		rules = append(rules, rule)
	}
	return rules, nil
}

func StageSkipsText(rules []StageSkipRule) string {
	parts := make([]string, 0, len(rules))
	for _, rule := range rules {
		parts = append(parts, rule.Stage+" when "+rule.String())
	}
	return strings.Join(parts, "; ")
}
