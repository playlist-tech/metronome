//go:build !unix

package clienv

import "testing"

func CleanupStopHelpers(*testing.T, string) {}

func ProcessRunning(int) bool { return false }
