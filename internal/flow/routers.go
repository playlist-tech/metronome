package flow

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"time"
)

const (
	EvRouteSet     = "workstream_route_set"
	EvRouteRemoved = "workstream_route_removed"
	EvRoutePaused  = "workstream_route_paused"
	EvRouteResumed = "workstream_route_resumed"

	DefaultRouteEvery       = "1m"
	DefaultRouteBatch       = 10
	DefaultRouteConcurrency = 1
	DefaultRouteTimeout     = "2m"
	DefaultRouteMaxFailures = 5

	MaxRouteBatch       = 50
	MaxRouteConcurrency = 4
	MinRouteTimeout     = time.Second
	MaxRouteTimeout     = 30 * time.Minute
	MaxRouteMaxFailures = 20
)

// RouteSpec is a stored router: a command the operator registered with kind route, attached to a workstream as a
// stored loop. Storing one hands it no ask.
type RouteSpec struct {
	SourceSpec
	Batch       int    `json:"batch"`
	Concurrency int    `json:"concurrency"`
	Timeout     string `json:"timeout"`
	MaxFailures int    `json:"max_failures"`
}

func DefaultRouteSpec() RouteSpec {
	return RouteSpec{SourceSpec: SourceSpec{Every: DefaultRouteEvery}, Batch: DefaultRouteBatch, Concurrency: DefaultRouteConcurrency,
		Timeout: DefaultRouteTimeout, MaxFailures: DefaultRouteMaxFailures}
}

type RoutePatch struct {
	SourcePatch
	Batch       *int    `json:"batch,omitempty"`
	Concurrency *int    `json:"concurrency,omitempty"`
	Timeout     *string `json:"timeout,omitempty"`
	MaxFailures *int    `json:"max_failures,omitempty"`
}

func (p RoutePatch) Apply(spec *RouteSpec) {
	p.SourcePatch.apply(&spec.SourceSpec)
	assign(&spec.Batch, p.Batch)
	assign(&spec.Concurrency, p.Concurrency)
	assign(&spec.Timeout, p.Timeout)
	assign(&spec.MaxFailures, p.MaxFailures)
}

// Validate checks the router's bounds; the registered command and its params are checked against the instance file
// separately.
func (s RouteSpec) Validate() error {
	if s.Batch < 1 || s.Batch > MaxRouteBatch {
		return fail(CodeInvalid, "batch must be 1 to %d", MaxRouteBatch)
	}
	if s.Concurrency < 1 || s.Concurrency > MaxRouteConcurrency {
		return fail(CodeInvalid, "concurrency must be 1 to %d", MaxRouteConcurrency)
	}
	if timeout, err := time.ParseDuration(s.Timeout); err != nil || timeout < MinRouteTimeout || timeout > MaxRouteTimeout {
		return fail(CodeInvalid, "timeout must be a duration from %s to %s", MinRouteTimeout, MaxRouteTimeout)
	}
	if s.MaxFailures < 1 || s.MaxFailures > MaxRouteMaxFailures {
		return fail(CodeInvalid, "max_failures must be 1 to %d", MaxRouteMaxFailures)
	}
	if s.Watch != nil {
		return fail(CodeInvalid, "only a source can be a watcher")
	}
	return nil
}

func sameRoute(a, b RouteSpec) bool {
	return sameSource(a.SourceSpec, b.SourceSpec) && a.Batch == b.Batch && a.Concurrency == b.Concurrency && a.Timeout == b.Timeout &&
		a.MaxFailures == b.MaxFailures
}

type StoredRoute struct {
	RouteSpec
	Revision int64 `json:"revision"`
	Paused   bool  `json:"paused"`
}

type routeSet struct {
	Workstream string `json:"workstream"`
	RouteSpec
}

func (s *State) applyRoute(ev Event, ws *Workstream, ref loopRef) error {
	switch ev.Type {
	case EvRouteSet:
		var p routeSet
		if err := json.Unmarshal(ev.Data, &p); err != nil {
			return err
		}
		if ws.Routes == nil {
			ws.Routes = map[string]*StoredRoute{}
		}
		prior := ws.Routes[p.Name]
		ws.Routes[p.Name] = &StoredRoute{RouteSpec: p.RouteSpec, Revision: ev.Seq, Paused: prior != nil && prior.Paused}
	case EvRouteRemoved:
		delete(ws.Routes, ref.Name)
	case EvRoutePaused, EvRouteResumed:
		prior := ws.Routes[ref.Name]
		if prior == nil {
			return errUnknown("router", ref.Name)
		}
		next := *prior
		next.Paused = ev.Type == EvRoutePaused
		if ev.Type == EvRouteResumed {
			next.Revision = ev.Seq
		}
		ws.Routes[ref.Name] = &next
	}
	return nil
}

func (e *Engine) AddRoute(ctx context.Context, actor, requestID, ws string, spec RouteSpec) (Result, error) {
	return e.manage(ctx, actor, requestID, ws, func(d *decider, state *Workstream) error {
		if storedLoopExists(state, spec.Name) {
			return fail(CodeConflict, "a stored loop with this name already exists")
		}
		if spec.Every == "" {
			spec.Every = DefaultRouteEvery
		}
		return d.saveRoute(ws, spec, nil)
	})
}

func (e *Engine) SetRoute(ctx context.Context, actor, requestID, ws, name string, patch RoutePatch) (Result, error) {
	return e.manage(ctx, actor, requestID, ws, func(d *decider, state *Workstream) error {
		old := state.Routes[name]
		if old == nil {
			return errUnknown("router", name)
		}
		spec := old.RouteSpec
		spec.Params = maps.Clone(spec.Params)
		patch.Apply(&spec)
		return d.saveRoute(ws, spec, old)
	})
}

func (d *decider) saveRoute(ws string, spec RouteSpec, old *StoredRoute) error {
	if err := spec.Validate(); err != nil {
		return err
	}
	if err := d.validateLoop(ws, "route", &spec.SourceSpec); err != nil {
		return err
	}
	if old != nil && sameRoute(old.RouteSpec, spec) {
		return nil
	}
	d.emit(EvRouteSet, routeSet{Workstream: ws, RouteSpec: spec})
	return nil
}

// returnHeldAsks sends the asks a router still holds back to their owners, so none stays routed to a router that is
// gone or paused.
func (d *decider) returnHeldAsks(ws, name, reason string) {
	var held []*Flag
	for _, f := range d.s.Flags {
		if stream, _ := d.s.waitSubject(f.Subject); f.Routed != nil && !f.Closed && f.Routed.Router == name && stream == ws {
			held = append(held, f)
		}
	}
	slices.SortFunc(held, func(a, b *Flag) int { return strings.Compare(a.ID, b.ID) })
	for _, f := range held {
		d.emit(EvAskRouteReturned, askRouteReturned{Workstream: ws, Router: name, FlagID: f.ID, HandoffID: f.Routed.HandoffID, Token: f.Routed.token, Reason: reason})
	}
}

// ReleaseRoute returns every ask a router holds to its owner when the router's loop can no longer run: its command
// no longer resolves (unresolved) or it stopped after max_failures failed rounds (stopped). Like a pause, it does not
// retire the asks at their revision, so the router routes them again once it is fixed or resumed.
func (e *Engine) ReleaseRoute(ctx context.Context, actor, ws, name, reason string) (Result, error) {
	if _, scoped := ctx.Value(runGrantKey{}).(RunGrant); scoped {
		return Result{}, fail(CodeForbidden, "a run token cannot release a router's asks")
	}
	if !slices.Contains(routeReleaseKind, reason) {
		return Result{}, fail(CodeInvalid, "reason must be one of %s", strings.Join(routeReleaseKind, ", "))
	}
	return e.execute(ctx, actor, "", func(d *decider) error {
		state := d.s.Workstreams[ws]
		if state == nil || state.Routes[name] == nil {
			return errUnknown("router", name)
		}
		if actor != SystemActor && (actor == "" || !canContribute(d.s, d.cfg, state, actor)) {
			return fail(CodeForbidden, "%s may not release the asks of router %s; %s", actor, name, recommenderRoles)
		}
		d.returnHeldAsks(ws, name, reason)
		return nil
	})
}

func (e *Engine) RemoveRoute(ctx context.Context, actor, requestID, ws, name string) (Result, error) {
	return e.manage(ctx, actor, requestID, ws, func(d *decider, state *Workstream) error {
		if state.Routes[name] == nil {
			return errUnknown("router", name)
		}
		d.returnHeldAsks(ws, name, RouteReturnRemoved)
		d.emit(EvRouteRemoved, loopRef{Workstream: ws, Name: name})
		return nil
	})
}

func (e *Engine) PauseRoute(ctx context.Context, actor, requestID, ws, name string) (Result, error) {
	return e.manage(ctx, actor, requestID, ws, func(d *decider, state *Workstream) error {
		stored := state.Routes[name]
		if stored == nil {
			return errUnknown("router", name)
		}
		if !stored.Paused {
			d.returnHeldAsks(ws, name, RouteReturnPaused)
			d.emit(EvRoutePaused, loopRef{Workstream: ws, Name: name})
		}
		return nil
	})
}

// ResumeRoute resumes a paused router. On a running router it writes a new revision, which is how a loop stopped
// after repeated failures is started again.
func (e *Engine) ResumeRoute(ctx context.Context, actor, requestID, ws, name string) (Result, error) {
	return e.manage(ctx, actor, requestID, ws, func(d *decider, state *Workstream) error {
		if state.Routes[name] == nil {
			return errUnknown("router", name)
		}
		d.emit(EvRouteResumed, loopRef{Workstream: ws, Name: name})
		return nil
	})
}
