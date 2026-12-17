package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const stream = `{"Action":"start","Package":"example.com/fast"}
{"Action":"run","Package":"example.com/fast","Test":"TestA"}
{"Action":"pass","Package":"example.com/fast","Test":"TestA","Elapsed":500}
{"Action":"output","Package":"example.com/fast","Output":"ok\n"}
{"Action":"pass","Package":"example.com/fast","Elapsed":12.5}
{"Action":"fail","Package":"example.com/slow","Elapsed":600.2}
{"Action":"skip","Package":"example.com/empty","Elapsed":0}
`

func TestParseKeepsOnlyPackageResults(t *testing.T) {
	times, err := parse(strings.NewReader("# a build line\n" + stream))
	if err != nil {
		t.Fatal(err)
	}
	want := []packageTime{
		{Package: "example.com/fast", Action: "pass", Elapsed: 12500 * time.Millisecond},
		{Package: "example.com/slow", Action: "fail", Elapsed: 600200 * time.Millisecond},
	}
	if len(times) != len(want) {
		t.Fatalf("times = %+v, want %+v", times, want)
	}
	for i := range want {
		if times[i] != want[i] {
			t.Fatalf("times[%d] = %+v, want %+v", i, times[i], want[i])
		}
	}
}

func TestRunFailsWhenAPackageExceedsTheLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.json")
	if err := os.WriteFile(path, []byte(stream), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := run([]string{"-input", path}, &stdout, &stderr); code != 1 {
		t.Fatalf("code = %d, stdout %q, stderr %q", code, stdout.String(), stderr.String())
	}
	if !strings.Contains(stderr.String(), "example.com/slow took 600.2s, over the 7m0s limit") || strings.Contains(stderr.String(), "example.com/fast") {
		t.Fatalf("stderr = %q", stderr.String())
	}
	if lines := strings.Split(strings.TrimSpace(stdout.String()), "\n"); len(lines) != 3 || !strings.Contains(lines[1], "example.com/slow") || !strings.Contains(lines[2], "example.com/fast") {
		t.Fatalf("stdout = %q", stdout.String())
	}
}

func TestRunPassesUnderTheLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.json")
	if err := os.WriteFile(path, []byte(stream), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := run([]string{"-input", path, "-limit", "11m"}, &stdout, &stderr); code != 0 {
		t.Fatalf("code = %d, stderr %q", code, stderr.String())
	}
}

func TestRunFailsWithoutPackageResults(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.json")
	if err := os.WriteFile(path, []byte(`{"Action":"pass","Package":"example.com/a","Test":"TestA","Elapsed":1}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := run([]string{"-input", path}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "no package results") {
		t.Fatalf("code = %d, stderr %q", code, stderr.String())
	}
}
