package cli

import (
	"fmt"
	"strings"

	"github.com/jystringfellow/metronome/internal/validation"
)

const (
	remoteNudgeSecretEnv = "METRONOME_REMOTE_NUDGE_SECRET"
	minRemoteNudgeSecret = 16
)

func (a *app) loadRemoteNudgeSecret(startup *serveStartup, issues *validation.Issues) []byte {
	record := func(value string) {
		if strings.TrimSpace(value) == "" {
			return
		}
		startup.diagnosticSecrets = append(startup.diagnosticSecrets, value)
		for _, form := range diagnosticSecretForms(value) {
			if !containsSecret(a.envSecrets, form) {
				a.envSecrets = append(a.envSecrets, form)
			}
		}
		sortSecrets(a.envSecrets)
	}
	raw, field := "", remoteNudgeSecretEnv
	if delivered, ok := a.fileSecrets[remoteNudgeSecretEnv]; ok {
		raw, field = delivered, "--secret-file."+remoteNudgeSecretEnv
		record(raw)
	} else {
		direct, path := a.serveGetenv(remoteNudgeSecretEnv), a.serveGetenv(remoteNudgeSecretEnv+"_FILE")
		record(direct)
		record(path)
		if direct != "" && path != "" {
			issues.Add(remoteNudgeSecretEnv, fmt.Errorf("give exactly one of %s or %s_FILE", remoteNudgeSecretEnv, remoteNudgeSecretEnv))
			return nil
		}
		raw = direct
		if path != "" {
			field = remoteNudgeSecretEnv + "_FILE"
			data, err := readBoardSessionKeyFile(path)
			if err != nil {
				issues.Add(field, fmt.Errorf("cannot read %s_FILE", remoteNudgeSecretEnv))
				return nil
			}
			raw = string(data)
			record(raw)
		}
	}
	raw = strings.TrimRight(raw, "\r\n")
	if raw == "" {
		return nil
	}
	if len(raw) < minRemoteNudgeSecret {
		issues.Add(field, fmt.Errorf("%s must be at least %d bytes", remoteNudgeSecretEnv, minRemoteNudgeSecret))
		return nil
	}
	return []byte(raw)
}

func containsSecret(list []string, value string) bool {
	for _, item := range list {
		if item == value {
			return true
		}
	}
	return false
}
