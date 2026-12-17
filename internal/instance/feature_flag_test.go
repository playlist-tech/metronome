package instance

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestFeatureFlagCredentialEnvIsDeclaredOnAPublishCommand(t *testing.T) {
	for _, c := range []struct {
		kind, env string
		ok        bool
	}{{"publish", "ACME_FLAGS_TOKEN", true}, {"dispatch", "ACME_FLAGS_TOKEN", false}, {"publish", "acme-token", false}, {"publish", "GH_TOKEN", false}} {
		_, err := (Config{Commands: []RegisteredCommand{{Name: "acme-flags", Kind: c.kind, Command: []string{"acme-flags"}, CredentialEnv: c.env}}}).LoopPolicy(nil)
		if (err == nil) != c.ok {
			t.Fatalf("%s %s: %v", c.kind, c.env, err)
		}
	}
	names := TokenEnvNames([]byte(`{"commands":[{"name":"acme-flags","kind":"publish","credential_env":"ACME_FLAGS_TOKEN"}]}`))
	if !slices.Contains(names, "ACME_FLAGS_TOKEN") {
		t.Fatalf("captured secret names = %v", names)
	}
}

func TestFeatureFlagCommandGivesOnlyItsCommandTheCredential(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the provider test command is a shell script")
	}
	dir := t.TempDir()
	script := filepath.Join(dir, "provider")
	body := "#!/bin/sh\nprintf '%s %s' \"$ACME_FLAGS_TOKEN\" \"$(cat \"$METRONOME_FEATURE_FLAG_REQUEST\")\" > \"$METRONOME_FEATURE_FLAG_FILE\"\n[ \"${SLOW:-}\" = \"\" ] || sleep 5\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	env := []string{"PATH=" + os.Getenv("PATH"), "ACME_FLAGS_TOKEN=ambient", "METRONOME_FEATURE_FLAG_FILE=/elsewhere"}
	output, err := FeatureFlagCommand(context.Background(), []string{script}, "ACME_FLAGS_TOKEN", env, 10*time.Second)([]byte(`{"action":"read"}`), "given")
	if err != nil || string(output) != `given {"action":"read"}` {
		t.Fatalf("output = %q, %v", output, err)
	}
	_, err = FeatureFlagCommand(context.Background(), []string{script}, "ACME_FLAGS_TOKEN", append(env, "SLOW=1"), 100*time.Millisecond)(nil, "given")
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("slow provider: %v", err)
	}
}
