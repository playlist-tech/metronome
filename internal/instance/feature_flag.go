package instance

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	FeatureFlagTimeout       = 2 * time.Minute
	maxFeatureFlagResultSize = 64 << 10
)

var featureFlagEnvKeys = []string{"METRONOME_STAGE", "METRONOME_FEATURE_FLAG_REQUEST", "METRONOME_FEATURE_FLAG_FILE"}

// FeatureFlagCommand runs a registered feature_flag provider once per request. Only this command receives the
// credential, under credentialEnv; its output is discarded and its result is read from METRONOME_FEATURE_FLAG_FILE.
func FeatureFlagCommand(ctx context.Context, command []string, credentialEnv string, env []string, timeout time.Duration) func(request []byte, credential string) ([]byte, error) {
	return func(request []byte, credential string) ([]byte, error) {
		if len(command) == 0 {
			return nil, errors.New("no provider command")
		}
		dir, err := os.MkdirTemp("", "metronome-feature-flag-")
		if err != nil {
			return nil, err
		}
		defer os.RemoveAll(dir)
		requestPath, resultPath := filepath.Join(dir, "request.json"), filepath.Join(dir, "result.json")
		if err := os.WriteFile(requestPath, request, 0o600); err != nil {
			return nil, err
		}
		runCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		cmd := exec.CommandContext(runCtx, command[0], command[1:]...)
		cmd.Env = append(slices.DeleteFunc(slices.Clone(env), func(entry string) bool {
			key, _, _ := strings.Cut(entry, "=")
			return key == credentialEnv || slices.Contains(featureFlagEnvKeys, key)
		}), "METRONOME_STAGE=feature_flag", "METRONOME_FEATURE_FLAG_REQUEST="+requestPath, "METRONOME_FEATURE_FLAG_FILE="+resultPath)
		if credentialEnv != "" {
			cmd.Env = append(cmd.Env, credentialEnv+"="+credential)
		}
		cmd.WaitDelay = 5 * time.Second
		if err := cmd.Run(); err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if errors.Is(runCtx.Err(), context.DeadlineExceeded) {
				return nil, fmt.Errorf("timed out after %s", timeout)
			}
			return nil, err
		}
		file, err := os.Open(resultPath)
		if err != nil {
			return nil, errors.New("wrote no result to $METRONOME_FEATURE_FLAG_FILE")
		}
		defer file.Close()
		data, err := io.ReadAll(io.LimitReader(file, maxFeatureFlagResultSize+1))
		if err != nil {
			return nil, err
		}
		if len(data) > maxFeatureFlagResultSize {
			return nil, fmt.Errorf("result is larger than %d bytes", maxFeatureFlagResultSize)
		}
		return data, nil
	}
}
