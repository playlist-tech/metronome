package cli_test

import (
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/clitest/clienv"
)

func TestCLIWorkstreamSetRoutingRejectsUnknownKeyAndCombinedFlags(t *testing.T) {
	e := clienv.NewEnv(t)
	if out, code := e.Run("operator", "workstream", "set", "default", "--routing", `{"mode":"on","kind":["decide"]}`); code != 2 || !strings.Contains(out, `unknown field "kind"`) {
		t.Fatalf("unknown key: %d %s", code, out)
	}
	if out, code := e.Run("operator", "workstream", "set", "default", "--routing", `{"mode":"on"}`, "--ready", "3"); code != 2 || !strings.Contains(out, "--routing cannot be combined with other settings") {
		t.Fatalf("combined: %d %s", code, out)
	}
}
