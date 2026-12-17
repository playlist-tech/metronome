package api

import (
	"cmp"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jystringfellow/metronome/internal/flow"
)

const (
	finishedPage     = 20
	finishedMaxPage  = 100
	finishedWindow   = 30 * 24 * time.Hour
	finishedMaxQuery = 200
)

type FinishedRelease struct {
	Run         string `json:"run,omitempty"`
	SignedOffBy string `json:"signed_off_by,omitempty"`
	SignoffLink string `json:"signoff_link,omitempty"`
}

type FinishedDrop struct {
	By     string `json:"by,omitempty"`
	Reason string `json:"reason,omitempty"`
}

type FinishedEntry struct {
	Item     flow.Item        `json:"item"`
	At       time.Time        `json:"at"`
	How      string           `json:"how"`
	Basis    string           `json:"basis,omitempty"`
	By       string           `json:"by,omitempty"`
	Released *FinishedRelease `json:"released,omitempty"`
	Dropped  *FinishedDrop    `json:"dropped,omitempty"`
}

type FinishedPage struct {
	Finished []FinishedEntry `json:"finished"`
	Total    int             `json:"total"`
	Matching int             `json:"matching"`
	Next     string          `json:"next,omitempty"`
}

type finishedCursor struct {
	At time.Time `json:"at"`
	ID string    `json:"id"`
}

func encodeFinishedCursor(entry FinishedEntry) string {
	raw, _ := json.Marshal(finishedCursor{At: entry.At, ID: entry.Item.ID})
	return base64.RawURLEncoding.EncodeToString(raw)
}

func decodeFinishedCursor(value string) (finishedCursor, error) {
	var cursor finishedCursor
	raw, err := base64.RawURLEncoding.DecodeString(value)
	if err == nil {
		err = json.Unmarshal(raw, &cursor)
	}
	if err != nil || cursor.ID == "" || cursor.At.IsZero() {
		return finishedCursor{}, &flow.Error{Code: flow.CodeInvalid, Message: "invalid cursor"}
	}
	return cursor, nil
}

func finishedNewerFirst(a, b FinishedEntry) int {
	return cmp.Or(b.At.Compare(a.At), strings.Compare(a.Item.ID, b.Item.ID))
}

func finishedMatches(entry FinishedEntry, how, basis, needle string) bool {
	if how != "" && entry.How != how || basis != "" && entry.Basis != basis {
		return false
	}
	if needle == "" {
		return true
	}
	fields := []string{entry.Item.ID, entry.Item.Ref, entry.Item.Title, entry.Item.Owner, entry.By}
	if entry.Released != nil {
		fields = append(fields, entry.Released.Run)
	}
	if entry.Dropped != nil {
		fields = append(fields, entry.Dropped.Reason)
	}
	return strings.Contains(strings.ToLower(strings.Join(fields, " ")), needle)
}

func (s *server) finished(w http.ResponseWriter, r *http.Request) {
	archived, err := parseArchivedQuery(r)
	if err != nil {
		writeError(w, err)
		return
	}
	values := r.URL.Query()
	ws := values.Get("workstream")
	group, err := parseGroupQuery(r)
	if err != nil {
		writeError(w, err)
		return
	}
	var label string
	if values.Has("label") {
		if label, err = flow.NormaliseLabel(values.Get("label")); err != nil {
			writeError(w, err)
			return
		}
	}
	limit := finishedPage
	if raw := values.Get("limit"); raw != "" {
		if limit, err = strconv.Atoi(raw); err != nil || limit < 1 || limit > finishedMaxPage {
			writeError(w, &flow.Error{Code: flow.CodeInvalid, Message: "limit must be between 1 and " + strconv.Itoa(finishedMaxPage)})
			return
		}
	}
	how := values.Get("how")
	switch how {
	case "", "all":
		how = ""
	case flow.FinishMerged, flow.FinishDeployed, flow.FinishReleased, flow.FinishDropped:
	default:
		writeError(w, &flow.Error{Code: flow.CodeInvalid, Message: "how must be all, merged, deployed, released or dropped"})
		return
	}
	basis := values.Get("basis")
	switch basis {
	case "", "all":
		basis = ""
	case flow.BasisMergedOnly, flow.BasisConfirmedByPerson, flow.BasisVerifiedByRunner:
	default:
		writeError(w, &flow.Error{Code: flow.CodeInvalid, Message: "basis must be all, merged-only, confirmed-by-person or verified-by-runner"})
		return
	}
	query := strings.TrimSpace(values.Get("q"))
	if !utf8.ValidString(query) || utf8.RuneCountInString(query) > finishedMaxQuery {
		writeError(w, &flow.Error{Code: flow.CodeInvalid, Message: "q must be valid text of at most " + strconv.Itoa(finishedMaxQuery) + " characters"})
		return
	}
	var after *finishedCursor
	if raw := values.Get("cursor"); raw != "" {
		cursor, err := decodeFinishedCursor(raw)
		if err != nil {
			writeError(w, err)
			return
		}
		after = &cursor
	}
	page, found := s.finishedPage(boardQueryKey{archived: archived, workstream: ws, group: group, label: label}, how, basis, strings.ToLower(query), limit, after, s.eng.Now())
	if !found {
		writeError(w, &flow.Error{Code: flow.CodeNotFound, Message: "unknown workstream " + ws})
		return
	}
	writeJSON(w, http.StatusOK, page)
}

func (s *server) finishedPage(query boardQueryKey, how, basis, needle string, limit int, after *finishedCursor, now time.Time) (FinishedPage, bool) {
	page := FinishedPage{Finished: []FinishedEntry{}}
	var entries []FinishedEntry
	found := false
	since := now.Add(-finishedWindow)
	s.eng.View(func(st *flow.State) {
		if query.workstream != "" && st.Workstreams[query.workstream] == nil {
			return
		}
		found = true
		kept := map[string]bool{}
		for _, view := range st.WorkstreamViews() {
			if (!view.Archived || query.archived) && (query.workstream == "" || view.Name == query.workstream) && (query.group == "" || slices.Contains(view.Groups, query.group)) {
				kept[view.Name] = true
			}
		}
		for _, it := range st.Items {
			if !kept[it.Workstream] || (query.label != "" && !slices.Contains(it.Labels, query.label)) {
				continue
			}
			if it.Finish == nil || (it.Status != flow.ItemDone && it.Status != flow.ItemDropped) || it.Finish.At.Before(since) {
				continue
			}
			view := st.ItemView(it.ID)
			view.Watch = view.Watch.Summary()
			entries = append(entries, finishedEntry(st, view))
		}
	})
	if !found {
		return page, false
	}
	page.Total = len(entries)
	slices.SortFunc(entries, finishedNewerFirst)
	for _, entry := range entries {
		if !finishedMatches(entry, how, basis, needle) {
			continue
		}
		page.Matching++
		if after != nil && finishedNewerFirst(entry, FinishedEntry{At: after.At, Item: flow.Item{ID: after.ID}}) <= 0 {
			continue
		}
		if len(page.Finished) < limit {
			page.Finished = append(page.Finished, entry)
		} else if page.Next == "" {
			page.Next = encodeFinishedCursor(page.Finished[len(page.Finished)-1])
		}
	}
	return page, true
}

func finishedEntry(st *flow.State, item flow.Item) FinishedEntry {
	finish := *item.Finish
	entry := FinishedEntry{Item: item, At: finish.At, How: st.FinishHow(&item), Basis: st.FinishBasis(&item), By: finish.By}
	switch finish.How {
	case flow.FinishReleased:
		entry.Released = &FinishedRelease{Run: finish.Release, SignedOffBy: finish.SignedOffBy, SignoffLink: finish.SignoffLink}
	case flow.FinishDropped:
		entry.Dropped = &FinishedDrop{By: finish.By, Reason: finish.Reason}
	}
	return entry
}
