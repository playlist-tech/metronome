package cli_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
)

const rankRuleScript = `test "$METRONOME_STAGE" = backlog && test "$METRONOME_ITEM_ID" = "$1" && test -s "$METRONOME_BRIEF" || exit 9
if grep -q '"outage"' "$METRONOME_BRIEF"; then
  printf '{"verdict":"done","rank":1,"reason":"rule: outage label ranks first"}' > "$METRONOME_RANK_FILE"
else
  printf '{"verdict":"done","rank":50,"reason":"rule: unlabelled work ranks last"}' > "$METRONOME_RANK_FILE"
fi`

func rankBacklog(e *env, tiers ...int) {
	e.T.Helper()
	var items []flow.BacklogItem
	for i, tier := range tiers {
		item := flow.BacklogItem{Ref: "ACME-" + string(rune('1'+i)), Title: "item", Owner: "pat", PredictedTier: &tier}
		if i == 0 {
			item.Labels = []string{"outage"}
		}
		items = append(items, item)
	}
	e.OK("pat", "backlog", "sync", e.File("backlog.json", api.BacklogRequest{Items: items}))
}

func itemByID(e *env, id string) flow.Item {
	e.T.Helper()
	for _, it := range e.Board().Items {
		if it.ID == id {
			return it
		}
	}
	e.T.Fatalf("no item %s", id)
	return flow.Item{}
}

func TestRuleScriptRanksThroughTheRunnerContract(t *testing.T) {
	e := clienv.NewEnv(t)
	rankBacklog(e, 1, 0)
	out := e.OK("pat", "backlog", "rank", "I1", "--by", "rule", "--", "sh", "-c", rankRuleScript, "sh", "I1")
	if !strings.Contains(out, flow.EvItemRanked) {
		t.Fatal(out)
	}
	e.OK("pat", "backlog", "rank", "I2", "--by", "rule", "--", "sh", "-c", rankRuleScript, "sh", "I2")
	first, second := itemByID(e, "I1"), itemByID(e, "I2")
	if first.Rank != 1 || first.Ranking.By != flow.RankByRule || first.Ranking.Reason != "rule: outage label ranks first" || first.Ranking.ConfirmedBy != flow.RankAutoConfirmed {
		t.Fatalf("I1 ranking = %+v", first.Ranking)
	}
	if second.Rank != 50 || second.Ranking.Reason != "rule: unlabelled work ranks last" {
		t.Fatalf("I2 ranking = %+v", second.Ranking)
	}
	if out, code := e.Run("pat", "backlog", "rank", "I2", "--by", "rule", "--", "sh", "-c", "exit 3"); code == 0 || !strings.Contains(out, "prioritizer exited 3; nothing ranked") {
		t.Fatalf("failing rule: %d %s", code, out)
	}
	if out, code := e.Run("pat", "backlog", "rank", "I2", "--by", "rule", "--", "true"); code == 0 || !strings.Contains(out, "wrote no result") {
		t.Fatalf("silent rule: %d %s", code, out)
	}
	if itemByID(e, "I2").Rank != 50 {
		t.Fatal("a failed prioritizer changed the rank")
	}
}

func TestPrioritizerKeepsTheNoCredentialsMarker(t *testing.T) {
	t.Setenv("METRONOME_CREDENTIALS", "inherited")
	e := clienv.NewEnv(t)
	rankBacklog(e, 1)
	script := `test "${METRONOME_TOKEN-unset}:${METRONOME_CREDENTIALS-}" = unset:none || exit 9
printf '{"verdict":"done","rank":1,"reason":"rule: marker kept"}' > "$METRONOME_RANK_FILE"`
	e.OK("pat", "backlog", "rank", "I1", "--by", "rule", "--", "sh", "-c", script)
	if it := itemByID(e, "I1"); it.Ranking.Reason != "rule: marker kept" {
		t.Fatalf("ranking = %+v", it.Ranking)
	}
}

func TestPrioritizerEnvironmentCarriesTheNoCredentialsMarker(t *testing.T) {
	// The invoking shell has no marker of its own.
	t.Setenv("METRONOME_CREDENTIALS", "")
	os.Unsetenv("METRONOME_CREDENTIALS")
	t.Setenv("METRONOME_UNRELATED", "dropped")
	e := clienv.NewEnv(t)
	rankBacklog(e, 1)
	envFile := filepath.Join(t.TempDir(), "prioritizer.env")
	script := `env > "$1"
printf '{"verdict":"done","rank":1,"reason":"rule: env printed"}' > "$METRONOME_RANK_FILE"`
	e.OK("pat", "backlog", "rank", "I1", "--by", "rule", "--", "sh", "-c", script, "sh", envFile)
	data, err := os.ReadFile(envFile)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(data), "\n")
	if !slices.Contains(lines, "METRONOME_CREDENTIALS=none") {
		t.Fatalf("prioritizer environment lacks METRONOME_CREDENTIALS=none:\n%s", data)
	}
	for _, line := range lines {
		if strings.HasPrefix(line, "METRONOME_UNRELATED=") {
			t.Fatalf("prioritizer environment leaks %q", line)
		}
	}
}

func TestRunnerRankAboveTheTierWaitsForAPerson(t *testing.T) {
	e := clienv.NewEnv(t)
	rankBacklog(e, 3, 1)
	runner := filepath.Join(e.Dir, "runner.sh")
	script := `#!/bin/sh
test "$METRONOME_STAGE" = backlog || exit 9
printf '{"verdict":"done","rank":2,"reason":"model: high customer impact","evidence":["https://example.com/analysis/7"]}' > "$METRONOME_RANK_FILE"
`
	if err := os.WriteFile(runner, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	out := e.OK("pat", "backlog", "rank", "I1", "--by", "runner", "--", runner)
	if !strings.Contains(out, flow.EvItemRankProposed) || !strings.Contains(out, "waits for a person to confirm") {
		t.Fatal(out)
	}
	if it := itemByID(e, "I1"); it.Rank != 1 || it.PendingRank == nil || it.PendingRank.Evidence[0] != "https://example.com/analysis/7" || it.PendingRank.By != flow.RankByRunner {
		t.Fatalf("pending = %+v %+v", it.Ranking, it.PendingRank)
	}
	e.OK("pat", "backlog", "confirm-rank", "I1")
	if it := itemByID(e, "I1"); it.Rank != 2 || it.PendingRank != nil || it.Ranking.ConfirmedBy != "pat" || it.Ranking.Reason != "model: high customer impact" {
		t.Fatalf("confirmed = %+v", it.Ranking)
	}

	e.OK("pat", "backlog", "rank", "I2", "--by", "runner", "--", runner)
	if it := itemByID(e, "I2"); it.Rank != 2 || it.Ranking.ConfirmedBy != flow.RankAutoConfirmed {
		t.Fatalf("tier 1 runner rank = %+v", it.Ranking)
	}

	failed := `printf '{"verdict":"failed","reason":"model unavailable"}' > "$METRONOME_RANK_FILE"`
	if out, code := e.Run("pat", "backlog", "rank", "I2", "--by", "runner", "--", "sh", "-c", failed); code == 0 || !strings.Contains(out, "prioritizer failed: model unavailable") {
		t.Fatalf("failed verdict: %d %s", code, out)
	}
	unknown := `printf '{"verdict":"done","rank":1,"reason":"x","score":9}' > "$METRONOME_RANK_FILE"`
	if out, code := e.Run("pat", "backlog", "rank", "I2", "--by", "runner", "--", "sh", "-c", unknown); code == 0 || !strings.Contains(out, "known fields") {
		t.Fatalf("unknown field: %d %s", code, out)
	}
}

func TestPersonRankAndConfirmTierFromTheCLI(t *testing.T) {
	e := clienv.NewEnv(t)
	e.OK("pat", "workstream", "create", "example")
	e.OK("pat", "workstream", "set", "example", "--rank-confirm-above", "-1")
	e.OK("pat", "backlog", "sync", "--workstream", "example", e.File("backlog.json", api.BacklogRequest{Items: []flow.BacklogItem{{Ref: "ACME-1", Title: "item", Owner: "pat"}}}))
	for _, stream := range e.Board().Workstreams {
		if stream.Name == "example" && stream.RankConfirmAbove != -1 {
			t.Fatalf("confirm tier = %d", stream.RankConfirmAbove)
		}
	}
	e.OK("pat", "backlog", "rank", "I1", "--by", "rule", "--", "sh", "-c", `printf '{"verdict":"done","rank":4,"reason":"rule"}' > "$METRONOME_RANK_FILE"`)
	if it := itemByID(e, "I1"); it.PendingRank == nil {
		t.Fatal("tier -1 did not ask a person")
	}
	e.OK("pat", "backlog", "rank", "I1", "--rank", "3", "--reason", "agreed in planning", "--evidence", "https://example.com/notes/1")
	if it := itemByID(e, "I1"); it.Rank != 3 || it.Ranking.By != flow.RankByPerson || it.Ranking.ConfirmedBy != "pat" || it.PendingRank != nil {
		t.Fatalf("person rank = %+v %+v", it.Ranking, it.PendingRank)
	}
	if out, code := e.Run("pat", "backlog", "rank", "I1", "--rank", "3"); code == 0 || !strings.Contains(out, "needs a reason") {
		t.Fatalf("reasonless rank: %d %s", code, out)
	}
}
