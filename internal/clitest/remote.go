package clitest

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
)

func fakeRemoteStatus(dir string) (int, error) {
	path := func(name string) string { return filepath.Join(dir, name) }
	data, _ := os.ReadFile(path("polls"))
	count, _ := strconv.Atoi(string(data))
	if err := os.WriteFile(path("polls"), []byte(strconv.Itoa(count+1)), 0600); err != nil {
		return 0, err
	}
	if os.Getenv("METRONOME_TASK") != "T1" {
		return 0, fmt.Errorf("missing task ref")
	}
	if err := os.WriteFile(path("identity"), []byte(os.Getenv("METRONOME_RUN_AS")), 0600); err != nil {
		return 0, err
	}
	if FileExists(path("trap")) {
		return RunHelper([]string{"trap", path("ready"), path("signal")})
	}
	if FileExists(path("fail-exit")) {
		return 3, nil
	}
	state, err := os.ReadFile(path(fmt.Sprintf("state-%d", count+1)))
	if os.IsNotExist(err) {
		state, err = os.ReadFile(path("state"))
	}
	if os.IsNotExist(err) {
		state, err = []byte("running"), nil
	}
	if err != nil {
		return 0, err
	}
	if report, err := os.ReadFile(path("release")); err == nil {
		if err := os.WriteFile(os.Getenv("METRONOME_RELEASE_FILE"), report, 0600); err != nil {
			return 0, err
		}
	}
	if string(state) == "succeeded" {
		if plan, err := os.ReadFile(path("plan")); err == nil {
			if err := os.WriteFile(os.Getenv("METRONOME_PLAN_FILE"), plan, 0600); err != nil {
				return 0, err
			}
		}
		if branch, err := os.ReadFile(path("branch")); err == nil {
			if err := os.WriteFile(os.Getenv("METRONOME_BRANCH_FILE"), branch, 0600); err != nil {
				return 0, err
			}
		}
	}
	fmt.Println(string(state))
	return 0, nil
}
