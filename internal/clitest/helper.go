package clitest

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

type Runner func(ctx context.Context, args []string, out, errOut io.Writer, stdin io.Reader, notionBaseURL string) int

var runner Runner

func cliRun(ctx context.Context, args []string, out, errOut io.Writer) int {
	return runner(ctx, args, out, errOut, nil, "")
}

type HelperEnvironment struct {
	Vars  map[string]string
	Brief string
}

func RunHelper(args []string) (int, error) {
	for len(args) > 0 {
		switch args[0] {
		case "race-options":
			fmt.Fprintln(os.Stdout, os.Getenv("GORACE"))
			return 0, nil
		case "server-stop-helper":
			return serverStopHelper(args[1:])
		case "metronome":
			return cliRun(context.Background(), args[1:], os.Stdout, os.Stderr), nil
		case "notion-metronome":
			return runner(context.Background(), args[1:], os.Stdout, os.Stderr, nil, os.Getenv("METRONOME_TEST_NOTION_URL")), nil
		case "paired-metronome":
			return pairedMetronome(args[1:])
		case "fake-gh", "fake-az":
			return fakeConnectorProvider(args[0], args[1:])
		case "run-token":
			return runWithClaimToken(args[1])
		case "report":
			return cliRun(context.Background(), []string{"report", os.Getenv("METRONOME_RUN_ID"), "--note", "started"}, os.Stdout, os.Stderr), nil
		case "remote-submit":
			if _, err := RunHelper([]string{"env", filepath.Join(args[1], "env.json")}); err != nil {
				return 0, err
			}
			return 0, json.NewEncoder(os.Stdout).Encode(map[string]any{"task": "T1", "status": []string{os.Args[0], "remote-status", args[1]}, "extra": 1})
		case "remote-status":
			return fakeRemoteStatus(args[1])
		case "env":
			vars := make(map[string]string)
			for _, entry := range os.Environ() {
				key, value, _ := strings.Cut(entry, "=")
				if strings.HasPrefix(key, "METRONOME_") {
					vars[key] = value
				}
			}
			brief, err := os.ReadFile(vars["METRONOME_BRIEF"])
			if err != nil {
				return 0, err
			}
			data, err := json.Marshal(HelperEnvironment{Vars: vars, Brief: string(brief)})
			if err != nil {
				return 0, err
			}
			if err := os.WriteFile(args[1], data, 0o600); err != nil {
				return 0, err
			}
			args = args[2:]
		case "branch":
			if err := os.WriteFile(os.Getenv("METRONOME_BRANCH_FILE"), []byte(args[1]+"\n"), 0o600); err != nil {
				return 0, err
			}
			args = args[2:]
		case "plan":
			if err := os.WriteFile(os.Getenv("METRONOME_PLAN_FILE"), []byte(args[1]), 0o600); err != nil {
				return 0, err
			}
			args = args[2:]
		case "release-report":
			if err := os.WriteFile(os.Getenv("METRONOME_RELEASE_FILE"), []byte(args[1]), 0o600); err != nil {
				return 0, err
			}
			args = args[2:]
		case "refine-decision":
			if err := os.WriteFile(os.Getenv("METRONOME_REFINE_FILE"), []byte(args[1]), 0o600); err != nil {
				return 0, err
			}
			args = args[2:]
		case "ask-file":
			if err := os.WriteFile(os.Getenv("METRONOME_ASK_FILE"), []byte(args[1]), 0o600); err != nil {
				return 0, err
			}
			args = args[2:]
		case "ask":
			code := cliRun(context.Background(), []string{"--server", os.Getenv("METRONOME_URL"), "--as", os.Getenv("METRONOME_ACTOR"), "ask", "--run", os.Getenv("METRONOME_RUN_ID"), "--type", "answer", "--question", args[1]}, os.Stdout, os.Stderr)
			if code != 0 {
				return code, nil
			}
			args = args[2:]
		case "file-output":
			for _, file := range []*os.File{os.Stdout, os.Stderr} {
				info, err := file.Stat()
				if err != nil || !info.Mode().IsRegular() {
					return 0, fmt.Errorf("runner output is not a direct file")
				}
			}
			args = args[1:]
		case "remove":
			if err := os.Remove(os.Getenv("METRONOME_BRANCH_FILE")); err != nil {
				return 0, err
			}
			args = args[1:]
		case "exit":
			return strconv.Atoi(args[1])
		case "stdout":
			fmt.Fprintln(os.Stdout, strings.Join(args[1:], " "))
			return 0, nil
		case "wait":
			if err := os.WriteFile(args[1], nil, 0o600); err != nil {
				return 0, err
			}
			deadline := time.Now().Add(15 * time.Second)
			for !FileExists(args[2]) {
				if time.Now().After(deadline) {
					return 0, fmt.Errorf("timed out waiting for release")
				}
				time.Sleep(5 * time.Millisecond)
			}
			args = args[3:]
		case "trap":
			signals := make(chan os.Signal, 1)
			signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
			defer signal.Stop(signals)
			if err := os.WriteFile(args[1], nil, 0o600); err != nil {
				return 0, err
			}
			select {
			case sig := <-signals:
				return 7, os.WriteFile(args[2], []byte(sig.String()), 0o600)
			case <-time.After(15 * time.Second):
				return 0, fmt.Errorf("timed out waiting for signal")
			}
		default:
			return 0, fmt.Errorf("unknown helper verb %q", args[0])
		}
	}
	return 0, nil
}

// helperWatchdog bounds a test that re-execs the test binary. Under -race on
// darwin a forked child can stall before exec, leaving cmd.Start blocked in
// syscall.forkExec where no context reaches it; without this the package hangs
// until go test's 10m timeout. The bound is far above the slowest test.
const helperWatchdog = 2 * time.Minute

var helperWatched sync.Map

func Helper(t testing.TB, args ...string) []string {
	t.Helper()
	if _, armed := helperWatched.LoadOrStore(t, true); !armed {
		name := t.Name()
		timer := time.AfterFunc(helperWatchdog, func() {
			buf := make([]byte, 1<<24)
			buf = buf[:runtime.Stack(buf, true)]
			fmt.Fprintf(os.Stderr, "%s: still running %s after arming the helper-subprocess watchdog; goroutines:\n%s\n", name, helperWatchdog, buf)
			fmt.Fprintf(os.Stderr, "FAIL\t%s exceeded helper watchdog %s\n", name, helperWatchdog)
			os.Exit(1)
		})
		t.Cleanup(func() {
			timer.Stop()
			helperWatched.Delete(t)
		})
	}
	t.Setenv("METRONOME_TEST_HELPER", "1")
	t.Setenv("GORACE", os.Getenv("GORACE")+" atexit_sleep_ms=0")
	return append([]string{os.Args[0]}, args...)
}

func FileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func Main(m *testing.M, run Runner) {
	runner = run
	if os.Getenv("METRONOME_TEST_HELPER") == "1" {
		code, err := RunHelper(os.Args[1:])
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(99)
		}
		os.Exit(code)
	}
	if err := os.Setenv("GORACE", strings.TrimSpace(os.Getenv("GORACE")+" atexit_sleep_ms=0")); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}
