package cli_test

import (
	"encoding/json"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
)

func cycleTimesJSON(t *testing.T, l *clienv.CycleTimeLog, args ...string) api.CycleTimesReport {
	t.Helper()
	var report api.CycleTimesReport
	if err := json.Unmarshal([]byte(l.OK("operator", append([]string{"cycle-times", "--json"}, args...)...)), &report); err != nil {
		t.Fatal(err)
	}
	return report
}

func TestCycleTimesCLIReturnsWhatTheAPIReadReturns(t *testing.T) {
	l := clienv.SeedCycleTimeLog(t)
	client := l.Client()
	period := func(start, end time.Time) []string {
		return []string{"--start", start.Format(time.RFC3339), "--end", end.Format(time.RFC3339)}
	}
	cases := map[string][]string{
		"all":        nil,
		"workstream": {"--workstream", "default"},
		"period":     period(l.Merged[0], l.Merged[2]),
		"late":       period(l.Merged[3], l.Merged[4].Add(time.Second)),
		"start only": {"--start", l.Merged[1].Format(time.RFC3339)},
	}
	for name, args := range cases {
		query := url.Values{}
		for i := 0; i < len(args); i += 2 {
			query.Set(strings.TrimPrefix(args[i], "--"), args[i+1])
		}
		var served api.CycleTimesReport
		if err := client.Get(t.Context(), "/v1/board/cycle-times?"+query.Encode(), &served); err != nil {
			t.Fatal(name, err)
		}
		if got := cycleTimesJSON(t, l, args...); !reflect.DeepEqual(got, served) {
			t.Fatalf("%s: CLI %+v, API %+v", name, got, served)
		}
	}

	all := cycleTimesJSON(t, l)
	if len(all.Workstreams) != 2 {
		t.Fatalf("workstreams = %+v", all.Workstreams)
	}
	acme, def := all.Workstreams[0], all.Workstreams[1]
	want := api.CycleTimeMedians{TotalSeconds: 27 * 60, WaitingOnCISeconds: 4 * 60, WaitingForReviewerSeconds: 20 * 60, WaitingForMergeSeconds: 3 * 60}
	if def.Workstream != "default" || def.Medians == nil || *def.Medians != want || def.Counts.Measured != 3 || def.Counts.Excluded != 1 || def.Counts.Unreadable[flow.EvChecksCompleted] != 1 {
		t.Fatalf("default = %+v %+v", def, def.Medians)
	}
	if acme.Workstream != "acme" || acme.Medians != nil || acme.Counts.Excluded != 1 || acme.Counts.Missing[flow.EvPROpened] != 1 {
		t.Fatalf("acme = %+v", acme)
	}
}

func TestCycleTimesCLIPrintsATableAndRefusesBadPeriods(t *testing.T) {
	l := clienv.SeedCycleTimeLog(t)
	text := l.OK("operator", "cycle-times")
	lines := strings.Split(strings.TrimSpace(text), "\n")
	if lines[0] != "merged from open to open" {
		t.Fatalf("text output:\n%s", text)
	}
	header := strings.Join(strings.Fields(lines[1]), " ")
	if header != "WORKSTREAM MEASURED EXCLUDED TOTAL WAITING ON CI FIXING FAILED CHECKS REWORK RUNS RERUNS FIXING REVIEW FEEDBACK FIXING BASE CONFLICTS WAITING FOR REVIEWER WAITING FOR MERGE OTHER REVIEW ROUNDS BASE CONFLICTS" {
		t.Fatalf("header = %q", header)
	}
	acmeRow := strings.Fields(lines[2])
	dashes := 0
	for _, cell := range acmeRow {
		if cell == "-" {
			dashes++
		}
	}
	if len(acmeRow) == 0 || acmeRow[0] != "acme" || dashes != 12 {
		t.Fatalf("acme placeholder row = %q, want acme with 12 dash cells, got %d", lines[2], dashes)
	}
	if got := strings.Fields(lines[3])[0:6]; strings.Join(got, " ") != "default 3 1 1620s 240s 0s" {
		t.Fatalf("default row = %q", lines[3])
	}
	if !strings.Contains(text, "acme: 1 excluded, missing pr_opened") || !strings.Contains(text, "default: 1 excluded, unreadable checks_completed") {
		t.Fatalf("excluded report missing:\n%s", text)
	}
	if strings.Contains(strings.ToLower(text), "waste") {
		t.Fatalf("output names a part waste:\n%s", text)
	}
	if out, code := l.Run("operator", "cycle-times", "--start", "yesterday"); code == 0 || !strings.Contains(out, "RFC 3339") {
		t.Fatalf("bad start: %d %s", code, out)
	}
	if out, code := l.Run("operator", "cycle-times", "--workstream", "nope"); code == 0 || !strings.Contains(out, "unknown workstream") {
		t.Fatalf("unknown workstream: %d %s", code, out)
	}
}
