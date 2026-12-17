package clitest_test

import (
	"os/exec"
	"strings"
	"testing"
)

const supportPath = "github.com/jystringfellow/metronome/internal/clitest"

func goList(t *testing.T, args ...string) []string {
	t.Helper()
	cmd := exec.Command("go", append([]string{"list"}, args...)...)
	cmd.Dir = "../.."
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list %s: %v", strings.Join(args, " "), err)
	}
	return strings.Fields(string(out))
}

func isSupport(path string) bool {
	return path == supportPath || strings.HasPrefix(path, supportPath+"/")
}

func TestProductionPackagesDoNotImportTestSupport(t *testing.T) {
	var production []string
	for _, path := range goList(t, "-f", "{{.ImportPath}}", "./...") {
		if !isSupport(path) {
			production = append(production, path)
		}
	}
	if len(production) == 0 {
		t.Fatal("go list found no production packages")
	}
	for _, line := range goList(t, append([]string{"-deps", "-f", "{{.ImportPath}}"}, production...)...) {
		if isSupport(line) {
			t.Fatalf("production build depends on %s", line)
		}
	}
}
