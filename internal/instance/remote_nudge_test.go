package instance

import (
	"strings"
	"testing"
	"time"
)

func TestRemoteNudgeSignatureHeaderRefusesReservedNames(t *testing.T) {
	for _, header := range []string{"Authorization", "authorization", "AUTHORIZATION", "X-Metronome-Board", "x-metronome-board"} {
		doc := `{"version":1,"remote_nudge":{"signature_header":"` + header + `"}}`
		_, err := Parse(strings.NewReader(doc))
		if err == nil || !strings.Contains(err.Error(), "remote_nudge.signature_header") {
			t.Fatalf("%s: %v", header, err)
		}
	}
	for _, header := range []string{"X-Signature-256", "X-Hub-Signature-256", "X-Authorization-Signature"} {
		cfg, err := Parse(strings.NewReader(`{"version":1,"remote_nudge":{"signature_header":"` + header + `"}}`))
		if err != nil {
			t.Fatalf("%s: %v", header, err)
		}
		if cfg.RemoteNudge == nil || cfg.RemoteNudge.SignatureHeader != header {
			t.Fatalf("%s: %+v", header, cfg.RemoteNudge)
		}
	}
}

func TestRemoteNudgeCheckEvery(t *testing.T) {
	for _, value := range []string{"0s", "-1s", "2m", "soon"} {
		_, err := Parse(strings.NewReader(`{"version":1,"remote_nudge":{"check_every":"` + value + `"}}`))
		if err == nil || !strings.Contains(err.Error(), "remote_nudge.check_every") {
			t.Fatalf("%s: %v", value, err)
		}
	}
	cfg, err := Parse(strings.NewReader(`{"version":1,"remote_nudge":{"check_every":"250ms"}}`))
	if err != nil || cfg.RemoteNudge.CheckInterval() != 250*time.Millisecond {
		t.Fatalf("250ms: %+v %v", cfg.RemoteNudge, err)
	}
	cfg, err = Parse(strings.NewReader(`{"version":1}`))
	if err != nil || cfg.RemoteNudge.CheckInterval() != 5*time.Second || DefaultRemoteNudgeCheck != 5*time.Second {
		t.Fatalf("default: %+v %v", cfg.RemoteNudge, err)
	}
}
