package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

type receiptServer struct {
	t       *testing.T
	eng     *flow.Engine
	flag    string
	handler http.Handler
}

func newReceiptServer(t *testing.T, mode string) *receiptServer {
	t.Helper()
	eng, flag := failedDeployEngine(t, operatedConfig(), store.NewMemory(), nil)
	must := boardRequireResult(t)
	must(eng.SetWorkstreamRecommendation(t.Context(), "operator", "", flow.DefaultWorkstream, flow.PartialRecommendationSettings{Mode: &mode}))
	must(eng.AttachRecommendation(t.Context(), "operator", "", flag, flow.RecommendationRequest{Owner: "pat", Choice: flow.DeployChoiceRevert, Reason: "not backwards compatible", Advisor: "deploy-advisor"}))
	return &receiptServer{t: t, eng: eng, flag: flag, handler: api.Handler(eng)}
}

func (s *receiptServer) do(method, actor, path, body string) *httptest.ResponseRecorder {
	s.t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set(api.HeaderActor, actor)
	s.handler.ServeHTTP(rec, req)
	return rec
}

func (s *receiptServer) receipts() []flow.RenderReceipt {
	s.t.Helper()
	rec := s.do("GET", "pat", "/v1/events", "")
	if rec.Code != http.StatusOK {
		s.t.Fatalf("GET /v1/events: %d %s", rec.Code, rec.Body)
	}
	var events []flow.Event
	if err := json.Unmarshal(rec.Body.Bytes(), &events); err != nil {
		s.t.Fatal(err)
	}
	var out []flow.RenderReceipt
	for _, event := range events {
		if event.Type == flow.EvRenderReceipt {
			var receipt flow.RenderReceipt
			if err := json.Unmarshal(event.Data, &receipt); err != nil {
				s.t.Fatal(err)
			}
			if event.At.IsZero() {
				s.t.Fatalf("a render receipt has no time: %+v", event)
			}
			out = append(out, receipt)
		}
	}
	return out
}

func (s *receiptServer) receipt(surface, recipient string) flow.RenderReceipt {
	return flow.RenderReceipt{FlagID: s.flag, Recommendation: s.flag + ".r1", Surface: surface, Recipient: recipient}
}

func TestInboxRecordsARenderReceiptForItsOwnerOnce(t *testing.T) {
	s := newReceiptServer(t, flow.RecommendationShow)
	for range 2 {
		if rec := s.do("GET", "pat", "/v1/inbox/pat", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "advisory_recommendation") {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	}
	if rec := s.do("GET", "sam", "/v1/inbox/pat", ""); rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec := s.do("GET", "pat", "/v1/board", ""); rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if got := s.receipts(); len(got) != 1 || got[0] != s.receipt(flow.RenderSurfaceInbox, "pat") {
		t.Fatalf("receipts = %+v", got)
	}
}

func TestInboxHeadRecordsNoRenderReceipt(t *testing.T) {
	s := newReceiptServer(t, flow.RecommendationShow)
	for _, path := range []string{"/v1/inbox/pat", "/v1/inbox/pat?surface=mcp_inbox"} {
		if rec := s.do("HEAD", "pat", path, ""); rec.Code != http.StatusOK {
			t.Fatalf("HEAD %s: %d %s", path, rec.Code, rec.Body)
		}
	}
	if got := s.receipts(); len(got) != 0 {
		t.Fatalf("receipts after HEAD = %+v", got)
	}
	if rec := s.do("GET", "pat", "/v1/inbox/pat", ""); rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if got := s.receipts(); len(got) != 1 || got[0] != s.receipt(flow.RenderSurfaceInbox, "pat") {
		t.Fatalf("receipts = %+v", got)
	}
}

func TestMCPInboxReadRecordsItsOwnSurface(t *testing.T) {
	s := newReceiptServer(t, flow.RecommendationShow)
	if rec := s.do("GET", "pat", "/v1/inbox/pat?surface=mcp_inbox", ""); rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	for _, surface := range []string{"board", "notification", "email"} {
		if rec := s.do("GET", "pat", "/v1/inbox/pat?surface="+surface, ""); rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: %d %s", surface, rec.Code, rec.Body)
		}
	}
	if got := s.receipts(); len(got) != 1 || got[0] != s.receipt(flow.RenderSurfaceMCPInbox, "pat") {
		t.Fatalf("receipts = %+v", got)
	}
}

func TestBoardPostsARenderReceiptForTheViewer(t *testing.T) {
	s := newReceiptServer(t, flow.RecommendationShow)
	path := "/v1/flags/" + s.flag + "/recommendation/receipt"
	body := `{"recommendation":"` + s.flag + `.r1","surface":"board"}`
	first := s.do("POST", "sam", path, body)
	again := s.do("POST", "sam", path, body)
	if first.Code != http.StatusOK || again.Code != http.StatusOK || !strings.Contains(again.Body.String(), `"duplicate":true`) {
		t.Fatalf("%d %s / %d %s", first.Code, first.Body, again.Code, again.Body)
	}
	for _, refused := range []struct {
		actor, body string
		code        int
	}{
		{"sam", `{"recommendation":"` + s.flag + `.r1","surface":"notification"}`, http.StatusBadRequest},
		{"sam", `{"recommendation":"` + s.flag + `.r1","surface":"email"}`, http.StatusBadRequest},
		{"sam", `{"recommendation":"` + s.flag + `.r1","surface":"inbox"}`, http.StatusForbidden},
		{"sam", `{"recommendation":"` + s.flag + `.r1","surface":"board","recipient":"pat"}`, http.StatusBadRequest},
		{"sam", `{"recommendation":"` + s.flag + `.r9","surface":"board"}`, http.StatusConflict},
	} {
		if rec := s.do("POST", refused.actor, path, refused.body); rec.Code != refused.code {
			t.Fatalf("%s: %d %s", refused.body, rec.Code, rec.Body)
		}
	}
	if rec := s.do("POST", "pat", path, `{"recommendation":"`+s.flag+`.r1","surface":"inbox"}`); rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if got := s.receipts(); len(got) != 2 || got[0] != s.receipt(flow.RenderSurfaceBoard, "sam") || got[1] != s.receipt(flow.RenderSurfaceInbox, "pat") {
		t.Fatalf("receipts = %+v", got)
	}
}

func TestNoRenderReceiptUnlessTheRecommendationIsShown(t *testing.T) {
	s := newReceiptServer(t, flow.RecommendationRecord)
	if rec := s.do("GET", "pat", "/v1/inbox/pat", ""); rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "advisory_recommendation") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	path := "/v1/flags/" + s.flag + "/recommendation/receipt"
	if rec := s.do("POST", "pat", path, `{"recommendation":"`+s.flag+`.r1","surface":"board"}`); rec.Code != http.StatusConflict {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if got := s.receipts(); len(got) != 0 {
		t.Fatalf("receipts = %+v", got)
	}

	s = newReceiptServer(t, flow.RecommendationShow)
	boardRequireResult(t)(s.eng.SetOwner(t.Context(), "pat", "", "I1", "sam"))
	if rec := s.do("GET", "sam", "/v1/inbox/sam", ""); rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "advisory_recommendation") {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec := s.do("POST", "sam", path, `{"recommendation":"`+s.flag+`.r1","surface":"board"}`); rec.Code != http.StatusConflict {
		t.Fatalf("a stale recommendation took a receipt: %d %s", rec.Code, rec.Body)
	}
	if got := s.receipts(); len(got) != 0 {
		t.Fatalf("receipts = %+v", got)
	}
}

func TestEventsReturnTheShownResolutionField(t *testing.T) {
	s := newReceiptServer(t, flow.RecommendationShow)
	if rec := s.do("GET", "pat", "/v1/inbox/pat", ""); rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec := s.do("POST", "pat", "/v1/flags/"+s.flag+"/resolve", `{"choice":"revert","answer":"roll back"}`); rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	rec := s.do("GET", "pat", "/v1/events", "")
	var events []flow.Event
	if err := json.Unmarshal(rec.Body.Bytes(), &events); err != nil {
		t.Fatal(err)
	}
	for _, event := range events {
		if event.Type != flow.EvFlagResolved {
			continue
		}
		var resolved map[string]any
		if err := json.Unmarshal(event.Data, &resolved); err != nil {
			t.Fatal(err)
		}
		if resolved["flag_id"] == s.flag {
			if resolved["recommendation"] != s.flag+".r1" || resolved["recommendation_display"] != "show" || resolved["recommendation_shown"] != true {
				t.Fatalf("%v", resolved)
			}
			return
		}
	}
	t.Fatal("no flag_resolved for the ask")
}

type receiptFailingStore struct {
	flow.Store
	fail atomic.Bool
}

func (s *receiptFailingStore) Append(ctx context.Context, events []flow.Event) ([]flow.Event, error) {
	if s.fail.Load() && slices.ContainsFunc(events, func(event flow.Event) bool { return event.Type == flow.EvRenderReceipt }) {
		return nil, errors.New("store unavailable")
	}
	return s.Store.Append(ctx, events)
}

func TestInboxStillServesTheAskWhenARenderReceiptCannotBeRecorded(t *testing.T) {
	storage := &receiptFailingStore{Store: store.NewMemory()}
	eng, flag := failedDeployEngine(t, operatedConfig(), storage, nil)
	must := boardRequireResult(t)
	mode := flow.RecommendationShow
	must(eng.SetWorkstreamRecommendation(t.Context(), "operator", "", flow.DefaultWorkstream, flow.PartialRecommendationSettings{Mode: &mode}))
	must(eng.AttachRecommendation(t.Context(), "operator", "", flag, flow.RecommendationRequest{Owner: "pat", Choice: flow.DeployChoiceRevert, Reason: "not backwards compatible", Advisor: "deploy-advisor"}))
	s := &receiptServer{t: t, eng: eng, flag: flag, handler: api.Handler(eng)}

	storage.fail.Store(true)
	for _, path := range []string{"/v1/inbox/pat", "/v1/inbox/pat?surface=mcp_inbox"} {
		rec := s.do("GET", "pat", path, "")
		var asks []flow.Flag
		if err := json.Unmarshal(rec.Body.Bytes(), &asks); rec.Code != http.StatusOK || err != nil || len(asks) != 1 || asks[0].ID != flag || asks[0].AdvisoryRecommendation == nil {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
	}
	if got := s.receipts(); len(got) != 0 {
		t.Fatalf("receipts = %+v", got)
	}

	storage.fail.Store(false)
	for range 2 {
		if rec := s.do("GET", "pat", "/v1/inbox/pat", ""); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "advisory_recommendation") {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	}
	if got := s.receipts(); len(got) != 1 || got[0] != s.receipt(flow.RenderSurfaceInbox, "pat") {
		t.Fatalf("receipts = %+v", got)
	}
}

type uncertainReceiptStore struct {
	flow.Store
	landed, lost atomic.Bool
}

func (s *uncertainReceiptStore) Append(ctx context.Context, events []flow.Event) ([]flow.Event, error) {
	if !slices.ContainsFunc(events, func(event flow.Event) bool { return event.Type == flow.EvRenderReceipt }) {
		return s.Store.Append(ctx, events)
	}
	switch {
	case s.lost.Load():
		return nil, flow.ErrSlackCommitUncertain
	case s.landed.Load():
		if _, err := s.Store.Append(ctx, events); err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("%w: acknowledgement lost", flow.ErrSlackCommitUncertain)
	}
	return s.Store.Append(ctx, events)
}

func TestInboxStillServesTheAskWhenARenderReceiptCommitIsUncertain(t *testing.T) {
	storage := &uncertainReceiptStore{Store: store.NewMemory()}
	eng, flag := failedDeployEngine(t, operatedConfig(), storage, nil)
	must := boardRequireResult(t)
	mode := flow.RecommendationShow
	must(eng.SetWorkstreamRecommendation(t.Context(), "operator", "", flow.DefaultWorkstream, flow.PartialRecommendationSettings{Mode: &mode}))
	must(eng.AttachRecommendation(t.Context(), "operator", "", flag, flow.RecommendationRequest{Owner: "pat", Choice: flow.DeployChoiceRevert, Reason: "not backwards compatible", Advisor: "deploy-advisor"}))
	s := &receiptServer{t: t, eng: eng, flag: flag, handler: api.Handler(eng)}
	var logged bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	inbox := func(path string) {
		t.Helper()
		rec := s.do("GET", "pat", path, "")
		var asks []flow.Flag
		if err := json.Unmarshal(rec.Body.Bytes(), &asks); rec.Code != http.StatusOK || err != nil || len(asks) != 1 || asks[0].ID != flag ||
			asks[0].AdvisoryRecommendation == nil || asks[0].AdvisoryRecommendation.ID != flag+".r1" {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
	}

	storage.lost.Store(true)
	for _, path := range []string{"/v1/inbox/pat", "/v1/inbox/pat?surface=mcp_inbox"} {
		inbox(path)
	}
	if got := s.receipts(); len(got) != 0 {
		t.Fatalf("receipts = %+v", got)
	}
	if text := logged.String(); strings.Count(text, "render receipt not recorded") != 2 || !strings.Contains(text, flow.ErrSlackCommitUncertain.Error()) {
		t.Fatalf("log = %s", text)
	}

	storage.lost.Store(false)
	storage.landed.Store(true)
	inbox("/v1/inbox/pat")
	storage.landed.Store(false)
	inbox("/v1/inbox/pat")
	if got := s.receipts(); len(got) != 1 || got[0] != s.receipt(flow.RenderSurfaceInbox, "pat") {
		t.Fatalf("receipts = %+v", got)
	}
}
