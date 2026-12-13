package cli_test

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/cli"
)

func TestSourceSetPatchesOrClearsWatcherSettings(t *testing.T) {
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		bodies = append(bodies, r.Method+" "+r.URL.Path+" "+strings.TrimSpace(string(raw)))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	run := func(want int, args ...string) string {
		t.Helper()
		var out, errOut bytes.Buffer
		if code := cli.Run(t.Context(), append([]string{"--server", srv.URL, "--as", "pat"}, args...), &out, &errOut); code != want {
			t.Fatalf("%v: exit %d != %d: %s%s", args, code, want, out.String(), errOut.String())
		}
		return out.String() + errOut.String()
	}

	run(0, "source", "set", "default", "checkout-watch", "--watch-rate-limit", "5")
	run(0, "source", "set", "default", "checkout-watch", "--no-watch")
	want := []string{
		`POST /v1/workstreams/default/sources/checkout-watch {"watch":{"rate_limit":5}}`,
		`POST /v1/workstreams/default/sources/checkout-watch {"no_watch":true}`,
	}
	if strings.Join(bodies, "\n") != strings.Join(want, "\n") {
		t.Fatalf("posted:\n%s\nwant:\n%s", strings.Join(bodies, "\n"), strings.Join(want, "\n"))
	}
	if out := run(2, "source", "set", "default", "checkout-watch", "--no-watch", "--watch-window", "1h"); !strings.Contains(out, "--no-watch cannot be used") {
		t.Fatal(out)
	}
	if out := run(2, "source", "add", "default", "checkout-watch", "--command", "watch", "--watch-rate-limit", "5"); !strings.Contains(out, "a watcher needs") {
		t.Fatal(out)
	}
	if out := run(2, "source", "add", "default", "checkout-watch", "--command", "watch", "--no-watch"); !strings.Contains(out, "no-watch") {
		t.Fatal(out)
	}
	if len(bodies) != 2 {
		t.Fatalf("refused commands posted: %v", bodies[2:])
	}
}
