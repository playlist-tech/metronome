package github

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
)

func TestApprovalWaitingForEvidenceIsANote(t *testing.T) {
	var posted []string
	poller := Poller{Client: &api.Client{BaseURL: "http://example.com", HTTP: &http.Client{Transport: roundTransport(func(r *http.Request) (*http.Response, error) {
		posted = append(posted, r.URL.Path)
		rec := httptest.NewRecorder()
		if strings.HasSuffix(r.URL.Path, "/approved") {
			rec.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(rec).Encode(flow.Error{Code: flow.CodeConflict, Message: flow.ReviewEvidenceMissing + `: slice I1.1 cannot be approved until item I1 records evidence for 1 of 1 criteria: "Works"`})
			return rec.Result(), nil
		}
		_ = json.NewEncoder(rec).Encode(flow.Result{})
		return rec.Result(), nil
	})}}}
	res := poller.newPollResult()
	_, ok := poller.recordActions(t.Context(), []Action{
		{Event: "approved", RequestID: "approve", Request: api.GitHubRequest{SliceID: "I1.1", HeadSHA: "abc1234", By: "rev"}},
		{Event: "checks", RequestID: "checks", Request: api.GitHubRequest{SliceID: "I2.1", HeadSHA: "def5678", Success: true}},
	}, &res)
	if !ok || len(res.Errors) != 0 {
		t.Fatalf("ok = %t, errors = %v", ok, res.Errors)
	}
	if len(res.Notes) != 1 || !strings.Contains(res.Notes[0], flow.ReviewEvidenceMissing) {
		t.Fatalf("notes = %v", res.Notes)
	}
	if len(posted) != 2 || posted[1] != "/v1/github/checks" {
		t.Fatalf("posted = %v", posted)
	}
}

func TestOtherApprovalConflictsStillStopTheRound(t *testing.T) {
	poller := Poller{Client: &api.Client{BaseURL: "http://example.com", HTTP: &http.Client{Transport: roundTransport(func(r *http.Request) (*http.Response, error) {
		rec := httptest.NewRecorder()
		rec.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(rec).Encode(flow.Error{Code: flow.CodeConflict, Message: "slice I1.1 is approved, not in review"})
		return rec.Result(), nil
	})}}}
	res := poller.newPollResult()
	if _, ok := poller.recordActions(t.Context(), []Action{{Event: "approved", RequestID: "approve", Request: api.GitHubRequest{SliceID: "I1.1", HeadSHA: "abc1234", By: "rev"}}}, &res); ok || len(res.Errors) != 1 {
		t.Fatalf("ok = %t, errors = %v", ok, res.Errors)
	}
}
