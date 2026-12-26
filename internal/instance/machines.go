package instance

import (
	"fmt"
	"slices"
	"strings"
	"unicode"

	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/oidc"
	"github.com/jystringfellow/metronome/internal/validation"
)

type Machine struct {
	Issuer      string         `json:"issuer"`
	Audience    string         `json:"audience"`
	Subject     string         `json:"subject"`
	Runner      string         `json:"runner"`
	Workstreams []string       `json:"workstreams"`
	Stages      []string       `json:"stages,omitempty"`
	Grants      []MachineGrant `json:"grants,omitempty"`
}

type MachineGrant struct {
	Action  string   `json:"action"`
	Sources []string `json:"sources,omitempty"`
}

func (m Machine) Scope() flow.MachineScope {
	scope := flow.MachineScope{Workstreams: slices.Clone(m.Workstreams), Stages: slices.Clone(m.Stages), Grants: map[string][]string{}}
	for _, grant := range m.Grants {
		scope.Grants[grant.Action] = slices.Clone(grant.Sources)
	}
	return scope
}

func (a *Auth) MachineScopes() map[string]flow.MachineScope {
	if a == nil || len(a.Machines) == 0 {
		return nil
	}
	scopes := make(map[string]flow.MachineScope, len(a.Machines))
	for _, m := range a.Machines {
		scopes[m.Runner] = m.Scope()
	}
	return scopes
}

func blankOrUnsafe(value string) bool {
	return strings.TrimSpace(value) == "" || strings.TrimSpace(value) != value || strings.ContainsFunc(value, unicode.IsControl)
}

func (a *Auth) checkMachines(issues *validation.Issues) {
	runners := map[string]bool{}
	for index, m := range a.Machines {
		path := validation.Path("machines", index)
		add := func(field string, err error) bool {
			return issues.Add("auth."+validation.Path(path, field), err)
		}
		if !oidc.ValidIssuer(m.Issuer) && add("issuer", fmt.Errorf("auth machine issuer must be a valid HTTPS issuer (HTTP allowed on loopback)")) {
			return
		}
		switch {
		case blankOrUnsafe(m.Audience):
			if add("audience", fmt.Errorf("auth machine audience must not be blank or contain control characters")) {
				return
			}
		case m.Issuer == a.Issuer && m.Audience == a.Audience:
			if add("audience", fmt.Errorf("auth machine audience must differ from auth audience when the machine issuer is the sign-in issuer")) {
				return
			}
		case m.Audience == a.BoardClientID:
			if add("audience", fmt.Errorf("auth machine audience must differ from board_client_id")) {
				return
			}
		}
		if _, err := oidc.ParseSubjectPattern(m.Subject); err != nil && add("subject", fmt.Errorf("auth machine %w", err)) {
			return
		}
		switch {
		case m.Runner == "" || !flow.ValidIdentity(m.Runner) || !flow.ValidActor(m.Runner):
			if add("runner", fmt.Errorf("auth machine runner must be a valid identity")) {
				return
			}
		case runners[m.Runner]:
			if add("runner", fmt.Errorf("auth machine runner %q is listed more than once", m.Runner)) {
				return
			}
		}
		runners[m.Runner] = true
		if len(m.Workstreams) == 0 && add("workstreams", fmt.Errorf("auth machine must list at least one workstream")) {
			return
		}
		seen := map[string]bool{}
		for i, ws := range m.Workstreams {
			if (!flow.ValidWorkstreamName(ws) || seen[ws]) && add(validation.Path("workstreams", i), fmt.Errorf("auth machine has an invalid or duplicate workstream %q", ws)) {
				return
			}
			seen[ws] = true
		}
		seen = map[string]bool{}
		for i, stage := range m.Stages {
			if (!slices.Contains(flow.MachineStages, stage) || seen[stage]) && add(validation.Path("stages", i), fmt.Errorf("auth machine stages must be distinct values of %s", strings.Join(flow.MachineStages, ", "))) {
				return
			}
			seen[stage] = true
		}
		seen = map[string]bool{}
		for i, grant := range m.Grants {
			grantPath := validation.Path("grants", i)
			if (!slices.Contains(flow.MachineGrants, grant.Action) || seen[grant.Action]) && add(validation.Path(grantPath, "action"), fmt.Errorf("auth machine grants must be distinct values of %s", strings.Join(flow.MachineGrants, ", "))) {
				return
			}
			seen[grant.Action] = true
			switch {
			case grant.Action == flow.GrantPushFindings && len(grant.Sources) == 0:
				if add(validation.Path(grantPath, "sources"), fmt.Errorf("auth machine %s grant must name at least one watcher source", flow.GrantPushFindings)) {
					return
				}
			case grant.Action != flow.GrantPushFindings && len(grant.Sources) != 0:
				if add(validation.Path(grantPath, "sources"), fmt.Errorf("auth machine %s grant takes no sources", grant.Action)) {
					return
				}
			}
			sources := map[string]bool{}
			for j, source := range grant.Sources {
				if (!flow.ValidWorkstreamName(source) || sources[source]) && add(validation.Path(grantPath, "sources", j), fmt.Errorf("auth machine grant has an invalid or duplicate source %q", source)) {
					return
				}
				sources[source] = true
			}
		}
	}
}
