package cli

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/instance"
	"github.com/jystringfellow/metronome/internal/store"
)

func TestInstanceConfigWorkstreamStages(t *testing.T) {
	ctx := t.Context()
	cfg, err := instance.Parse(strings.NewReader(`{"version":1,"workstreams":[
		{"name":"full","stages":["refine","plan","execute","test","review","deploy","release"],"stage_skips":[{"stage":"test","criteria":"none"}]},
		{"name":"lean","stages":["plan","execute","review"]},
		{"name":"plain"}
	]}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []struct{ config, want string }{
		{`{"name":"team","stages":["plan","execute","review","ship"]}`, `unknown stage "ship"`},
		{`{"name":"team","stages":["plan","review"]}`, "must include plan, execute and review"},
		{`{"name":"team","stage_skips":[{"stage":"test","max_tier":1}]}`, "stage_skips needs stages"},
		{`{"name":"team","stages":["plan","execute","review"],"stage_skips":[{"stage":"test","max_tier":1}]}`, "does not use test"},
	} {
		if _, err := instance.Parse(strings.NewReader(`{"version":1,"workstreams":[` + bad.config + `]}`)); err == nil || !strings.Contains(err.Error(), bad.want) {
			t.Fatalf("%s: %v", bad.config, err)
		}
	}

	engine, err := flow.NewEngine(ctx, flow.DefaultConfig(), store.NewMemory(), nil)
	if err != nil {
		t.Fatal(err)
	}
	apply := func(c instance.Config) string {
		t.Helper()
		var out bytes.Buffer
		service := app{client: &api.Client{BaseURL: "http://example.com", Actor: "pat", HTTP: api.LocalHTTP(api.Handler(engine))}, out: &out}
		if err := service.applyInstance(ctx, c); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	out := apply(cfg)
	if !strings.Contains(out, "config: workstream full stages set") || !strings.Contains(out, "config: workstream lean stages set") || strings.Contains(out, "plain stages set") {
		t.Fatalf("apply output:\n%s", out)
	}
	engine.View(func(st *flow.State) {
		if got := st.Workstreams["full"]; !slices.Equal(got.Stages(), []string{"refine", "plan", "execute", "test", "review", "deploy", "release"}) || len(got.StageSkips) != 1 {
			t.Fatalf("full = %v %v", got.Stages(), got.StageSkips)
		}
		if got := st.Workstreams["lean"].Stages(); !slices.Equal(got, []string{"plan", "execute", "review"}) {
			t.Fatalf("lean = %v", got)
		}
		if got := st.Workstreams["plain"]; got.OwnStages != nil || !slices.Equal(got.Stages(), flow.DefaultStages) {
			t.Fatalf("plain = %v", got.Stages())
		}
	})
	if out := apply(cfg); !strings.Contains(out, "config: workstream full unchanged") {
		t.Fatalf("reapply output:\n%s", out)
	}
}
