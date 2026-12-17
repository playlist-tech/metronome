package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
)

func TestPrepareRunCreatesAnEmptyHeadFilePerAttemptForExecuteOnly(t *testing.T) {
	isolateSkillCache(t)
	a := app{out: io.Discard, errOut: io.Discard, client: &api.Client{BaseURL: "http://example.com"}}
	var previous string
	for range 2 {
		files, env, cleanup, err := a.prepareRun(t.Context(), serverClosureBrief("execute"), runOptions{})
		if err != nil {
			t.Fatal(err)
		}
		path := skillEnvMap(env)["METRONOME_HEAD_FILE"]
		if path != filepath.Join(files.dir, "head") || !filepath.IsAbs(path) || path == previous {
			t.Fatalf("head file %q in %q", path, files.dir)
		}
		if data, err := os.ReadFile(path); err != nil || len(data) != 0 {
			t.Fatalf("head file not empty: %q %v", data, err)
		}
		if err := os.WriteFile(path, []byte(strings.Repeat("ab", 20)), 0o600); err != nil {
			t.Fatal(err)
		}
		previous = path
		cleanup()
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatal("head file outlived the run's temp dir", err)
		}
	}
	for _, stage := range []string{"plan", "release"} {
		_, env, cleanup, err := a.prepareRun(t.Context(), serverClosureBrief(stage), runOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := skillEnvMap(env)["METRONOME_HEAD_FILE"]; ok {
			t.Fatalf("%s run received a head file", stage)
		}
		cleanup()
	}
}

func TestReadHead(t *testing.T) {
	full := strings.Repeat("ab", 20)
	cases := []struct {
		name, content, want string
		missing, warned     bool
	}{
		{"valid sha", full + "\n", full, false, false},
		{"sha-256", strings.Repeat("0f", 32), strings.Repeat("0f", 32), false, false},
		{"empty file", "", "", false, false},
		{"missing file", "", "", true, false},
		{"abbreviated sha", "abcdef1", "", false, true},
		{"not hexadecimal", strings.Repeat("zz", 20), "", false, true},
		{"two lines", full + "\n" + full, "", false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "head")
			if !tc.missing {
				if err := os.WriteFile(path, []byte(tc.content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			var errOut bytes.Buffer
			a := app{errOut: &errOut}
			if got := a.readHead(path); got != tc.want {
				t.Fatalf("got %q want %q", got, tc.want)
			}
			if warned := strings.Contains(errOut.String(), "METRONOME_HEAD_FILE"); warned != tc.warned {
				t.Fatalf("warning %v, output %q", warned, errOut.String())
			}
		})
	}
}

func submitBodies(t *testing.T) (*httptest.Server, *[]api.SubmitRequest) {
	t.Helper()
	var bodies []api.SubmitRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body api.SubmitRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		bodies = append(bodies, body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("{}"))
	}))
	t.Cleanup(server.Close)
	return server, &bodies
}

func TestCloseAfterExitSubmitsTheReportedHead(t *testing.T) {
	full := strings.Repeat("ab", 20)
	for _, tc := range []struct{ name, head string }{{"reported", full}, {"omitted", ""}} {
		t.Run(tc.name, func(t *testing.T) {
			server, bodies := submitBodies(t)
			a := app{now: time.Now, out: io.Discard, errOut: io.Discard, client: &api.Client{BaseURL: server.URL}}
			b := serverClosureBrief("execute")
			result := runResult{head: tc.head}
			if err := a.closeAfterExit(t.Context(), b, "example", "example/branch", "", b.Claim.LeaseUntil, nil, &result, ""); err != nil {
				t.Fatal(err)
			}
			if len(*bodies) != 1 || (*bodies)[0].Branch != "example/branch" || (*bodies)[0].Head != tc.head {
				t.Fatalf("submitted %+v", *bodies)
			}
		})
	}
}
