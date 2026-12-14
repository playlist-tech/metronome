package api

import (
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/jystringfellow/metronome/internal/flow"
)

type CheckInRequest = flow.CheckInRequest

type RefineRunner struct {
	Name  string `json:"name"`
	Where string `json:"where"`
	Note  string `json:"note"`
}

func ago(d time.Duration) string {
	plural := func(n int, unit string) string {
		if n == 1 {
			return "1 " + unit + " ago"
		}
		return fmt.Sprintf("%d %ss ago", n, unit)
	}
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return plural(int(d/time.Minute), "minute")
	case d < 24*time.Hour:
		return plural(int(d/time.Hour), "hour")
	default:
		return plural(int(d/(24*time.Hour)), "day")
	}
}

func RefineRunners(runners flow.StageRunners, actor string, now time.Time) []RefineRunner {
	out := []RefineRunner{}
	type slots struct{ free, total int }
	cloud := map[string]*slots{}
	var cloudNames []string
	for _, dispatcher := range runners.Dispatchers {
		entry := cloud[dispatcher.Runner]
		if entry == nil {
			entry = &slots{}
			cloud[dispatcher.Runner] = entry
			cloudNames = append(cloudNames, dispatcher.Runner)
		}
		entry.free += dispatcher.Free
		if !dispatcher.Paused {
			entry.total += dispatcher.Concurrency
		}
	}
	slices.Sort(cloudNames)
	for _, name := range cloudNames {
		note := "Cloud dispatcher · paused"
		if entry := cloud[name]; entry.total > 0 {
			note = fmt.Sprintf("Cloud dispatcher · %d of %d slots free", entry.free, entry.total)
		}
		out = append(out, RefineRunner{Name: name, Where: "cloud", Note: note})
	}
	if actor == "" {
		return out
	}
	seen := map[string]bool{}
	for _, checkIn := range runners.CheckIns {
		if checkIn.Owner != actor || cloud[checkIn.Runner] != nil || seen[checkIn.Runner] {
			continue
		}
		seen[checkIn.Runner] = true
		since := max(0, now.Sub(checkIn.LastCheckIn))
		note := "Yours · checked in " + ago(since)
		if since >= flow.RunnerAwayAfter {
			note = "Yours · last checked in " + ago(since) + "; starts it the next time it runs"
		}
		out = append(out, RefineRunner{Name: checkIn.Runner, Where: "local", Note: note})
	}
	return out
}

func registerRunners(mux *routeMux, eng *flow.Engine) {
	mux.HandleFunc("POST /v1/runners/check-ins", command(func(r *http.Request, c call, req CheckInRequest) (flow.Result, error) {
		return eng.CheckIn(r.Context(), c.actor, c.requestID, req)
	}))
	mux.HandleFunc("GET /v1/workstreams/{name}/runners", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		stage := r.URL.Query().Get("stage")
		if stage == "" {
			stage = flow.StageExecute
		}
		runners, err := eng.StageRunners(r.PathValue("name"), stage)
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, runners)
	})
	mux.HandleFunc("GET /v1/board/refine-runners", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		ws := r.URL.Query().Get("workstream")
		if ws == "" {
			ws = flow.DefaultWorkstream
		}
		runners, err := eng.StageRunners(ws, flow.StageRefine)
		if err != nil {
			writeError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, RefineRunners(runners, r.Header.Get(HeaderActor), eng.Now()))
	})
}
