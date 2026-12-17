package flow_test

import (
	"encoding/json"
	"testing"

	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/jystringfellow/metronome/internal/store"
)

var malformedEvidenceLinks = []string{
	"/deployments/1",
	"example.com/deployments/1",
	"ftp://example.com/deployments/1",
	"https://pat:secret@example.com/deployments/1",
	"https://pat@example.com/deployments/1",
}

func (h *harness) reportedForSignoff() string {
	h.t.Helper()
	h.backlog(1)
	h.approvedItem("I1", 1)
	h.ok(h.eng.PRMerged(ctx(), "github", "", h.claimAndApprove(), ""))
	run := h.claimRelease("runner", "")
	h.ok(h.eng.ReportRelease(ctx(), "runner", "", run.RunID, releaseVerified))
	return h.item("I1").ReleaseSignoff
}

func (h *harness) wantSignoff(id, by, link string) {
	h.t.Helper()
	for _, eng := range []*flow.Engine{h.eng, h.reload()} {
		var view flow.Item
		eng.View(func(s *flow.State) { view = s.ItemView(id) })
		if view.Finish == nil || view.Finish.SignedOffBy != by || view.Finish.SignoffLink != link {
			h.t.Fatalf("%s finish = %+v, want signed off by %q with link %q", id, view.Finish, by, link)
		}
		if view.FinishSignedOffBy != by || view.FinishSignoffLink != link {
			h.t.Fatalf("%s view signed off by %q link %q, want %q %q", id, view.FinishSignedOffBy, view.FinishSignoffLink, by, link)
		}
	}
}

func (h *harness) replayWithoutFields(fields map[string]string) {
	h.t.Helper()
	events, err := h.store.Load(ctx())
	if err != nil {
		h.t.Fatal(err)
	}
	stripped := 0
	for i, event := range events {
		field, ok := fields[event.Type]
		if !ok {
			continue
		}
		var data map[string]json.RawMessage
		if err := json.Unmarshal(event.Data, &data); err != nil {
			h.t.Fatal(err)
		}
		if _, held := data[field]; held {
			delete(data, field)
			stripped++
		}
		events[i].Data, _ = json.Marshal(data)
	}
	if stripped == 0 {
		h.t.Fatal("no event carried a field to strip")
	}
	h.store = store.NewMemory()
	if _, err := h.store.Append(ctx(), events); err != nil {
		h.t.Fatal(err)
	}
	h.eng = h.reload()
}

func TestReleaseSignoffRecordsEvidenceLinkApartFromBasis(t *testing.T) {
	h := newHarness(t, nil)
	flag := h.reportedForSignoff()
	h.ok(h.eng.ResolveFlagWithLink(ctx(), "pat", "", flag, flow.SignoffAnswer, "", "https://example.com/checks/7"))
	h.wantSignoff("I1", "pat", "https://example.com/checks/7")
	h.wantFinish("I1", flow.FinishReleased, flow.BasisVerifiedByRunner)
}

func TestReleaseSignoffWithoutEvidenceLinkIsUnchanged(t *testing.T) {
	h := newHarness(t, nil)
	flag := h.reportedForSignoff()
	h.ok(h.eng.ResolveFlagWithLink(ctx(), "pat", "", flag, flow.SignoffAnswer, "", ""))
	h.wantSignoff("I1", "pat", "")
	h.wantFinish("I1", flow.FinishReleased, flow.BasisVerifiedByRunner)
}

func TestReleaseSignoffRejectsMalformedEvidenceLink(t *testing.T) {
	h := newHarness(t, nil)
	flag := h.reportedForSignoff()
	for _, link := range malformedEvidenceLinks {
		before := h.eng.LastSeq()
		_, err := h.eng.ResolveFlagWithLink(ctx(), "pat", "", flag, flow.SignoffAnswer, "", link)
		wantCode(t, err, flow.CodeInvalid)
		if h.eng.LastSeq() != before || h.item("I1").ReleaseSignoff != flag || h.itemStatus("I1") == flow.ItemDone {
			t.Fatalf("a rejected link %q changed the item", link)
		}
	}
	h.ok(h.eng.ResolveFlagWithLink(ctx(), "pat", "", flag, flow.SignoffAnswer, "", "http://example.com/checks/7"))
	h.wantSignoff("I1", "pat", "http://example.com/checks/7")
}

func TestEvidenceLinkIsRefusedOnAnAskThatIsNotASignoff(t *testing.T) {
	h := newHarness(t, nil)
	h.backlog(1)
	h.ok(h.eng.RaiseFlag(ctx(), "pat", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskDecide, "Which schema?", "pat"))
	asks := h.inbox("pat")
	if len(asks) != 1 {
		t.Fatalf("asks = %+v", asks)
	}
	flag := asks[0].ID
	before := h.eng.LastSeq()
	_, err := h.eng.ResolveFlagWithLink(ctx(), "pat", "", flag, "JSON", "", "https://example.com/checks/7")
	wantCode(t, err, flow.CodeInvalid)
	if h.eng.LastSeq() != before {
		t.Fatal("a refused link resolved the ask")
	}
	h.ok(h.eng.ResolveFlagWithLink(ctx(), "pat", "", flag, "JSON", "", ""))
}

func TestPreChangeSignoffReplaysWithEmptyEvidenceLink(t *testing.T) {
	h := newHarness(t, nil)
	flag := h.reportedForSignoff()
	h.ok(h.eng.ResolveFlagWithLink(ctx(), "pat", "", flag, flow.SignoffAnswer, "", "https://example.com/checks/7"))
	h.replayWithoutFields(map[string]string{flow.EvReleaseDone: "signoff_link"})
	h.wantSignoff("I1", "pat", "")
	h.wantFinish("I1", flow.FinishReleased, flow.BasisVerifiedByRunner)
}

func (h *harness) rolledOutRelease() {
	h.t.Helper()
	h.finishAt(flow.ReleaseFinishRelease)
	h.backlog(2)
	for _, id := range []string{"I1", "I2"} {
		h.approvedItemAt(id, 1, 1)
	}
	h.sharedRelease(checkoutRollout, "I1", "I2")
	for index, id := range []string{"I1", "I2"} {
		h.mergeItem(id, 30+index)
	}
	h.ok(h.eng.Tick(ctx()))
	h.rolloutThroughStep(3)
}

func TestPlannedReleaseSignoffRecordsEvidenceLink(t *testing.T) {
	h := newHarness(t, nil)
	h.rolledOutRelease()
	h.ok(h.eng.SignOffPlannedRelease(ctx(), "grace", "", "REL1", "conversion is up", "https://example.com/dashboards/conversion"))
	if r := h.release("REL1"); r.Status != flow.PlannedReleaseDone || r.SignedOffBy != "grace" || r.SignoffLink != "https://example.com/dashboards/conversion" {
		t.Fatalf("release = %+v", r)
	}
	for _, id := range []string{"I1", "I2"} {
		h.wantSignoff(id, "grace", "https://example.com/dashboards/conversion")
	}
}

func TestPlannedReleaseSignoffWithoutEvidenceLinkIsUnchanged(t *testing.T) {
	h := newHarness(t, nil)
	h.rolledOutRelease()
	h.ok(h.eng.SignOffPlannedRelease(ctx(), "grace", "", "REL1", "", ""))
	if r := h.release("REL1"); r.Status != flow.PlannedReleaseDone || r.SignoffLink != "" {
		t.Fatalf("release = %+v", r)
	}
	for _, id := range []string{"I1", "I2"} {
		h.wantSignoff(id, "grace", "")
	}
}

func TestPlannedReleaseSignoffRejectsMalformedEvidenceLink(t *testing.T) {
	h := newHarness(t, nil)
	h.rolledOutRelease()
	for _, link := range malformedEvidenceLinks {
		before := h.eng.LastSeq()
		_, err := h.eng.SignOffPlannedRelease(ctx(), "grace", "", "REL1", "", link)
		wantCode(t, err, flow.CodeInvalid)
		if h.eng.LastSeq() != before || h.release("REL1").Status != flow.PlannedReleaseRolledOut {
			t.Fatalf("a rejected link %q changed the release", link)
		}
	}
}

func TestPreChangePlannedReleaseSignoffReplaysWithEmptyEvidenceLink(t *testing.T) {
	h := newHarness(t, nil)
	h.rolledOutRelease()
	h.ok(h.eng.SignOffPlannedRelease(ctx(), "grace", "", "REL1", "conversion is up", "https://example.com/dashboards/conversion"))
	h.replayWithoutFields(map[string]string{flow.EvReleaseDone: "signoff_link", flow.EvPlannedReleaseSignedOff: "link"})
	if r := h.release("REL1"); r.Status != flow.PlannedReleaseDone || r.SignedOffBy != "grace" || r.SignoffNote != "conversion is up" || r.SignoffLink != "" {
		t.Fatalf("release = %+v", r)
	}
	for _, id := range []string{"I1", "I2"} {
		h.wantSignoff(id, "grace", "")
	}
}

func TestDeployRecordedByHandWithoutLinkFinishesTheSame(t *testing.T) {
	h := newHarness(t, nil)
	h.mergedForDeploy(1)
	h.ok(h.eng.RecordDeploy(ctx(), "pat", "", "I1", "", ""))
	if status := h.deployStatus("I1"); status.State != flow.StageDone || status.Link != "" || status.By != "pat" {
		t.Fatalf("status = %+v", status)
	}
	h.wantFinish("I1", flow.FinishDeployed, flow.BasisConfirmedByPerson)
	h.wantSignoff("I1", "", "")
}

func TestDeployRecordedByHandRejectsMalformedLink(t *testing.T) {
	h := newHarness(t, nil)
	h.mergedForDeploy(1)
	for _, link := range malformedEvidenceLinks {
		before := h.eng.LastSeq()
		_, err := h.eng.RecordDeploy(ctx(), "pat", "", "I1", link, "")
		wantCode(t, err, flow.CodeInvalid)
		if h.eng.LastSeq() != before || h.itemStatus("I1") != flow.ItemDeploying {
			t.Fatalf("a rejected link %q changed the item", link)
		}
	}
	h.ok(h.eng.RecordDeploy(ctx(), "pat", "", "I1", "https://example.com/deploys/9", ""))
	if status := h.deployStatus("I1"); status.Link != "https://example.com/deploys/9" {
		t.Fatalf("status = %+v", status)
	}
}
