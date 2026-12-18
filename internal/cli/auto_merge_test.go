package cli_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
)

func TestMergeVetoClearRefusesMergedSliceCLI(t *testing.T) {
	e := clienv.NewEnv(t)
	clienv.ApprovedItem(e, flow.BacklogItem{Ref: "EX-1", Title: "Example", Owner: "pat", PredictedTier: clienv.Intp(1)}, []flow.SliceSpec{{Title: "Example", Repo: "acme/app"}})
	e.OK("runner", "next", "--runner", "runner")
	e.OK("runner", "submit", "R1", "--branch", "example-branch")
	e.OK("github", "github", "pr-opened", "--slice", "I1.1", "--repo", "acme/app", "--number", "7", "--head", "head")
	e.OK("github", "github", "checks", "--slice", "I1.1", "--head", "head", "--success")
	e.OK("github", "github", "ready-for-review", "--slice", "I1.1")
	e.OK("github", "github", "approved", "--slice", "I1.1", "--head", "head", "--by", "reviewer")
	e.OK("pat", "merge", "veto", "I1.1", "--reason", "Please revise")
	e.OK("github", "github", "merged", "--slice", "I1.1", "--repo", "acme/app", "--number", "7", "--head", "merged-head", "--by", "pat")
	before := e.Board()
	if len(before.Slices) != 1 || before.Slices[0].Status != flow.SliceMerged || before.Slices[0].AutoMergeVeto != nil {
		t.Fatal("merge did not clear the veto", before.Slices)
	}
	transport := e.HTTP.Transport
	status := 0
	e.HTTP.Transport = clienv.RoundTripFunc(func(req *http.Request) (*http.Response, error) {
		resp, err := transport.RoundTrip(req)
		if err == nil && req.URL.Path == "/v1/slices/I1.1/auto-merge/veto/clear" {
			status = resp.StatusCode
		}
		return resp, err
	})
	for _, key := range []string{"clear-merged-1", "clear-merged-2"} {
		status = 0
		output, code := e.Run("pat", "--request-id", key, "merge", "veto", "--clear", "I1.1")
		if code != 1 || status != http.StatusConflict || !strings.Contains(output, "PR already merged") {
			t.Fatal("merged clear should refuse", code, status, output)
		}
		if !reflect.DeepEqual(before, e.Board()) {
			t.Fatal("refused clear changed the board")
		}
	}
}

func TestMergeVetoCLI(t *testing.T) {
	for _, args := range [][]string{{"merge", "veto", "I1.1", "--reason", "Please revise"}, {"merge", "veto", "--reason", "Please revise", "I1.1"}, {"merge", "veto", "--clear", "I1.1"}, {"merge", "veto", "I1.1", "--clear"}} {
		t.Run(args[2], func(t *testing.T) {
			env := clienv.NewEnv(t)
			var path string
			var body map[string]string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				path = r.URL.Path
				data, _ := io.ReadAll(r.Body)
				if len(data) > 0 && string(data) != "null" {
					if err := json.Unmarshal(data, &body); err != nil {
						t.Fatal(err)
					}
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"events":[]}`))
			}))
			defer server.Close()
			env.URL = server.URL
			env.HTTP = server.Client()
			output, code := env.Run("pat", args...)
			if code != 0 {
				t.Fatal(output, code)
			}
			clear := false
			for _, arg := range args {
				clear = clear || arg == "--clear"
			}
			want := "/v1/slices/I1.1/auto-merge/veto"
			if clear {
				want += "/clear"
			} else if !reflect.DeepEqual(body, map[string]string{"reason": "Please revise"}) {
				t.Fatal(body)
			}
			if path != want {
				t.Fatal(path, want)
			}
		})
	}
	for _, args := range [][]string{{"merge", "veto", "--clear", "I1.1", "--reason", ""}, {"merge", "veto", "I1.1", "--reason", "", "--reason", "text"}, {"merge"}, {"merge", "veto"}, {"merge", "veto", "I1.1"}, {"merge", "veto", "--clear", "I1.1", "--reason", "no"}, {"merge", "veto", "I1.1", "I1.2", "--reason", "no"}, {"merge", "veto", "--reason"}} {
		if output, code := clienv.NewEnv(t).Run("pat", args...); code != 2 {
			t.Fatal(args, output, code)
		}
	}
}
