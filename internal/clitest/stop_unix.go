//go:build unix

package clitest

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func serverStopHelper(args []string) (int, error) {
	mode, dir := args[0], args[1]
	write := func(name, value string) error { return os.WriteFile(filepath.Join(dir, name), []byte(value), 0600) }
	if mode == "descendant" || mode == "escaped" {
		signal.Ignore(syscall.SIGTERM)
		if err := write("descendant", strconv.Itoa(os.Getpid())); err != nil {
			return 99, err
		}
		time.Sleep(12 * time.Second)
		return 0, nil
	}
	signals := make(chan os.Signal, 10)
	signal.Notify(signals, syscall.SIGTERM)
	defer signal.Stop(signals)
	switch os.Getenv("METRONOME_STAGE") {
	case "plan":
		if err := os.WriteFile(os.Getenv("METRONOME_PLAN_FILE"), []byte(`[{"title":"Example","repo":"acme/app"}]`), 0600); err != nil {
			return 99, err
		}
	case "release":
		if err := os.WriteFile(os.Getenv("METRONOME_RELEASE_FILE"), []byte(`{"outcome":"released","summary":"Verified","evidence":"https://example.com/release"}`), 0600); err != nil {
			return 99, err
		}
	default:
		if err := os.WriteFile(os.Getenv("METRONOME_BRANCH_FILE"), []byte("example/branch"), 0600); err != nil {
			return 99, err
		}
	}
	if strings.Contains(mode, "tree") || mode == "pipe" || mode == "ignore-pipe" {
		descendant := "descendant"
		if mode == "escaped-tree" {
			descendant = "escaped"
		}
		cmd := exec.Command(os.Args[0], "server-stop-helper", descendant, dir)
		if mode != "redirected-tree" {
			cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		}
		if mode == "escaped-tree" {
			cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		}
		if err := cmd.Start(); err != nil {
			return 99, err
		}
		deadline := time.Now().Add(5 * time.Second)
		for !FileExists(filepath.Join(dir, "descendant")) {
			if time.Now().After(deadline) {
				_ = cmd.Process.Kill()
				_ = cmd.Wait()
				return 99, fmt.Errorf("descendant not ready")
			}
			time.Sleep(time.Millisecond)
		}
	}
	if err := write("ready", strconv.Itoa(os.Getpid())); err != nil {
		return 99, err
	}
	if mode == "ignore-tree" || mode == "ignore-pipe" {
		time.Sleep(12 * time.Second)
		return 0, nil
	}
	select {
	case <-signals:
		file, err := os.OpenFile(filepath.Join(dir, "signals"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			return 99, err
		}
		_, err = file.WriteString("TERM\n")
		_ = file.Close()
		if err != nil {
			return 99, err
		}
		// Exercise cleanup and a nonzero trap exit after the delivered stop.
		select {
		case <-signals:
			_ = write("repeated", "TERM")
		case <-time.After(25 * time.Millisecond):
		}
		return 7, write("cleaned", "yes")
	case <-time.After(12 * time.Second):
		return 99, fmt.Errorf("no stop received")
	}
}
