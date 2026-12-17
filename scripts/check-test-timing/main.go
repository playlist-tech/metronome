package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"time"
)

const defaultLimit = 7 * time.Minute

type event struct {
	Action  string
	Package string
	Test    string
	Elapsed float64
}

type packageTime struct {
	Package string
	Action  string
	Elapsed time.Duration
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("check-test-timing", flag.ContinueOnError)
	flags.SetOutput(stderr)
	limit := flags.Duration("limit", defaultLimit, "fail when any package's elapsed time exceeds this")
	input := flags.String("input", "", "read a saved `go test -json` stream from this file instead of running go test")
	top := flags.Int("top", 10, "number of slowest packages to print")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	packages := flags.Args()
	if len(packages) == 0 {
		packages = []string{"./..."}
	}

	var times []packageTime
	testsFailed := false
	if *input != "" {
		f, err := os.Open(*input)
		if err != nil {
			fmt.Fprintln(stderr, "check-test-timing:", err)
			return 2
		}
		defer f.Close()
		times, err = parse(f)
		if err != nil {
			fmt.Fprintln(stderr, "check-test-timing:", err)
			return 2
		}
	} else {
		cmd := exec.Command("go", append([]string{"test", "-race", "-count=1", "-json"}, packages...)...)
		cmd.Stderr = stderr
		out, err := cmd.StdoutPipe()
		if err != nil {
			fmt.Fprintln(stderr, "check-test-timing:", err)
			return 2
		}
		if err := cmd.Start(); err != nil {
			fmt.Fprintln(stderr, "check-test-timing:", err)
			return 2
		}
		times, err = parse(out)
		if err != nil {
			fmt.Fprintln(stderr, "check-test-timing:", err)
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
			_, _ = io.Copy(io.Discard, out)
			_ = cmd.Wait()
			return 2
		}
		if err := cmd.Wait(); err != nil {
			var exit *exec.ExitError
			if !errors.As(err, &exit) {
				fmt.Fprintln(stderr, "check-test-timing:", err)
				return 2
			}
			testsFailed = true
		}
	}
	return report(times, *limit, *top, testsFailed, stdout, stderr)
}

func parse(r io.Reader) ([]packageTime, error) {
	var times []packageTime
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var e event
		if err := json.Unmarshal(line, &e); err != nil {
			return nil, fmt.Errorf("decode test event: %w", err)
		}
		if e.Test != "" || e.Package == "" {
			continue
		}
		if e.Action != "pass" && e.Action != "fail" {
			continue
		}
		times = append(times, packageTime{
			Package: e.Package,
			Action:  e.Action,
			Elapsed: time.Duration(e.Elapsed * float64(time.Second)),
		})
	}
	return times, scanner.Err()
}

func report(times []packageTime, limit time.Duration, top int, testsFailed bool, stdout, stderr io.Writer) int {
	if len(times) == 0 {
		fmt.Fprintln(stderr, "check-test-timing: no package results in the test output")
		return 1
	}
	sort.SliceStable(times, func(i, j int) bool { return times[i].Elapsed > times[j].Elapsed })
	fmt.Fprintf(stdout, "slowest packages (limit %s):\n", limit)
	for i, p := range times {
		if i == top {
			break
		}
		fmt.Fprintf(stdout, "  %8.1fs  %-4s  %s\n", p.Elapsed.Seconds(), p.Action, p.Package)
	}
	code := 0
	for _, p := range times {
		if p.Elapsed > limit {
			fmt.Fprintf(stderr, "check-test-timing: %s took %.1fs, over the %s limit\n", p.Package, p.Elapsed.Seconds(), limit)
			code = 1
		}
	}
	if testsFailed {
		fmt.Fprintln(stderr, "check-test-timing: go test failed")
		code = 1
	}
	return code
}
