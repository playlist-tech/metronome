package instance

import (
	"strings"
	"testing"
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
