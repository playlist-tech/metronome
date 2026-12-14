package instance

import (
	"strings"
	"testing"
)

func TestResolveInstanceConfig(t *testing.T) {
	cfg, err := Parse(strings.NewReader(`{"version":1,"workstream_defaults":{"review":{"resolve":"none"}},"workstreams":[{"name":"example","review":{"resolve":"bots"}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if got := cfg.WorkstreamDefaults.Review.Resolve; got == nil || *got != "none" {
		t.Fatalf("defaults resolve %v", got)
	}
	if review := cfg.Workstreams[0].Review; review == nil || review.Resolve == nil || *review.Resolve != "bots" {
		t.Fatal(review)
	}
	for _, invalid := range []string{`"some"`, `"ALL"`, `""`, `true`} {
		for _, doc := range []string{
			`{"version":1,"workstreams":[{"name":"example","review":{"resolve":` + invalid + `}}]}`,
			`{"version":1,"workstream_defaults":{"review":{"resolve":` + invalid + `}}}`,
		} {
			_, err := Parse(strings.NewReader(doc))
			if err == nil {
				t.Fatalf("accepted %s", doc)
			}
			if invalid != `true` && !strings.Contains(err.Error(), "review resolve must be all, bots or none") {
				t.Fatalf("%s: unclear error %v", doc, err)
			}
		}
	}
}
