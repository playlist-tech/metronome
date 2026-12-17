package cli_test

import (
	"bytes"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/clitest/clienv"
)

type recordingTransport struct {
	inner  http.RoundTripper
	bodies map[string][]string
}

func (r recordingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodPost && req.Body != nil {
		data, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		r.bodies[req.URL.Path] = append(r.bodies[req.URL.Path], string(data))
		req.Body = io.NopCloser(bytes.NewReader(data))
	}
	return r.inner.RoundTrip(req)
}

func TestAIReviewerCheckRunsFlag(t *testing.T) {
	e := clienv.NewEnv(t)
	bodies := map[string][]string{}
	e.HTTP = &http.Client{Transport: recordingTransport{inner: e.HTTP.Transport, bodies: bodies}}
	const path = "/v1/workstreams/default/review"
	for _, test := range []struct {
		value, body string
		on          bool
	}{{"on", `{"ai_reviewer_check_runs":true}`, true}, {"off", `{"ai_reviewer_check_runs":false}`, false}} {
		e.OK("operator", "workstream", "set", "default", "--ai-reviewer-check-runs", test.value)
		if got := bodies[path]; len(got) == 0 || strings.TrimSpace(got[len(got)-1]) != test.body {
			t.Fatalf("%s posted %q, want %s", test.value, got, test.body)
		}
		if view := e.Board().Workstreams[0]; view.Review.AIReviewerCheckRuns != test.on {
			t.Fatalf("%s: %+v", test.value, view.Review)
		}
		if list := e.OK("pat", "workstream", "list"); strings.Contains(list, "ai-reviewer-check-runs:on") != test.on {
			t.Fatalf("%s list:\n%s", test.value, list)
		}
	}
	if out, code := e.Run("operator", "workstream", "set", "default", "--ai-reviewer-check-runs", "yes"); code == 0 || !strings.Contains(out, "ai-reviewer-check-runs must be on or off") {
		t.Fatal(code, out)
	}
	if out := e.OK("pat", "help"); !strings.Contains(out, "--ai-reviewer-check-runs on|off") {
		t.Fatal(out)
	}
}
