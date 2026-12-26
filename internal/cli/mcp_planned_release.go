package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"

	"github.com/jystringfellow/metronome/internal/api"
	"github.com/jystringfellow/metronome/internal/flow"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type listPlannedReleasesInput struct {
	Workstream string `json:"workstream,omitempty" jsonschema:"only releases in this workstream; omit for every workstream"`
}

type plannedReleaseInput struct {
	ReleaseID string `json:"release_id" jsonschema:"the planned release ID, such as REL1"`
}

type createPlannedReleaseInput struct {
	Workstream     string               `json:"workstream"`
	Items          []string             `json:"items" jsonschema:"item IDs that are the release's first members"`
	Name           string               `json:"name"`
	Owner          string               `json:"owner" jsonschema:"the release owner, who advances, resumes and signs off its rollout"`
	Hypothesis     string               `json:"hypothesis"`
	HypothesisFrom string               `json:"hypothesis_from,omitempty" jsonschema:"the item the hypothesis came from"`
	PlannedIn      string               `json:"planned_in,omitempty" jsonschema:"refine (the default) or plan"`
	Rollout        *flow.ReleaseRollout `json:"rollout,omitempty" jsonschema:"optional rollout plan: flag, old_path, rollback and 1 to 10 steps of audience, health_check and observe; the last step's audience is everyone"`
}

type joinPlannedReleaseInput struct {
	ReleaseID string `json:"release_id"`
	ItemID    string `json:"item_id"`
}

type reportRolloutStepInput struct {
	ReleaseID string `json:"release_id"`
	Step      int    `json:"step" jsonschema:"the step being checked, counting from 1 (the release's step + 1)"`
	Outcome   string `json:"outcome" jsonschema:"passed or failed"`
	Summary   string `json:"summary,omitempty" jsonschema:"required when passed"`
	Evidence  string `json:"evidence,omitempty" jsonschema:"absolute HTTP(S) URL without credentials; required when passed"`
	Reason    string `json:"reason,omitempty" jsonschema:"required when failed"`
}

type rolloutStepInput struct {
	ReleaseID string `json:"release_id"`
	Step      int    `json:"step" jsonschema:"the step number the release moves to (advance) or observes again (resume), counting from 1"`
}

type signOffPlannedReleaseInput struct {
	ReleaseID string `json:"release_id"`
	Note      string `json:"note,omitempty"`
	Link      string `json:"link,omitempty" jsonschema:"optional evidence link: an absolute http(s) URL without credentials"`
}

type proposeReleaseInput struct {
	ItemID  string            `json:"item_id"`
	Release string            `json:"release,omitempty" jsonschema:"an existing release ID to join; omit with new"`
	New     *flow.ReleaseSpec `json:"new,omitempty" jsonschema:"a new release to create when the plan is approved: name, owner, hypothesis, optional hypothesis_from, planned_in and rollout"`
	Slices  []int             `json:"slices,omitempty" jsonschema:"plan positions, counting from 1, to tag instead of the whole item"`
}

type plannedReleasePin struct {
	ReleaseID string
	Status    string
	Phase     string
	Step      int
}

type releaseRequestPin[Body any] struct {
	Release plannedReleasePin
	Body    Body
}

type createReleasePin struct {
	Request flow.CreateReleaseRequest
}

type proposeReleasePin struct {
	ItemID string
	Status flow.ItemStatus
	Choice flow.ReleaseChoice
}

func (s *mcpSession) registerPlannedReleaseReads(server *mcp.Server, readOnly *mcp.ToolAnnotations) {
	mcp.AddTool(server, &mcp.Tool{Name: "list_planned_releases", Annotations: readOnly,
		Description: "List planned releases (a feature's items with its hypothesis and optional rollout plan), optionally in one workstream, with members, status, rollout step, phase and step results."}, s.listPlannedReleases)
	mcp.AddTool(server, &mcp.Tool{Name: "get_planned_release", Annotations: readOnly,
		Description: "Read one planned release by ID, such as REL1."}, s.getPlannedRelease)
}

func (s *mcpSession) registerPlannedReleaseWrites(server *mcp.Server) {
	mcp.AddTool(server, confirmedWriteTool("create_planned_release", "After the person confirms, create a planned release in a workstream with its first member items, owner, hypothesis and optional rollout plan."),
		confirmedTool(s, "create_planned_release", prepareCreatePlannedRelease, commitCreatePlannedRelease))
	mcp.AddTool(server, confirmedWriteTool("join_planned_release", "After the person confirms, add an item to a planned release that is not done."),
		confirmedTool(s, "join_planned_release", prepareJoinPlannedRelease, commitJoinPlannedRelease))
	mcp.AddTool(server, confirmedWriteTool("report_rollout_step", "After the person confirms, report a planned release rollout step's health check as passed (summary and evidence URL) or failed (reason)."),
		confirmedTool(s, "report_rollout_step", prepareReportRolloutStep, commitReportRolloutStep))
	mcp.AddTool(server, confirmedWriteTool("advance_rollout", "After the person confirms, move a planned release rollout that waits for a person to its next step."),
		confirmedTool(s, "advance_rollout", prepareAdvanceRollout, commitAdvanceRollout))
	mcp.AddTool(server, confirmedWriteTool("resume_rollout", "After the person confirms, observe a paused planned release rollout step again."),
		confirmedTool(s, "resume_rollout", prepareResumeRollout, commitResumeRollout))
	mcp.AddTool(server, confirmedWriteTool("sign_off_planned_release", "After the person confirms, sign off a rolled-out planned release by release ID, finishing its deployed members. This is not sign_off_release, which answers an item's release sign-off ask."),
		confirmedTool(s, "sign_off_planned_release", prepareSignOffPlannedRelease, commitSignOffPlannedRelease))
	mcp.AddTool(server, confirmedWriteTool("propose_release", "After the person confirms, tag an item, or some of its plan positions, for an existing or new planned release before its plan is proposed; the release is created or joined when the plan is approved."),
		confirmedTool(s, "propose_release", prepareProposeRelease, commitProposeRelease))
}

func (s *mcpSession) listPlannedReleases(ctx context.Context, _ *mcp.CallToolRequest, in listPlannedReleasesInput) (*mcp.CallToolResult, any, error) {
	path := "/v1/releases"
	if in.Workstream != "" {
		if !flow.ValidWorkstreamName(in.Workstream) {
			return s.fail(fmt.Errorf("invalid workstream name"))
		}
		path += "?workstream=" + url.QueryEscape(in.Workstream)
	}
	releases := []flow.PlannedRelease{}
	if err := s.app.client.Get(ctx, path, &releases); err != nil {
		return s.fail(err)
	}
	if releases == nil {
		releases = []flow.PlannedRelease{}
	}
	return s.reply(map[string]any{"releases": releases})
}

func (s *mcpSession) getPlannedRelease(ctx context.Context, _ *mcp.CallToolRequest, in plannedReleaseInput) (*mcp.CallToolResult, any, error) {
	release, err := fetchPlannedRelease(ctx, *s.app.client, in.ReleaseID)
	if err != nil {
		return s.fail(err)
	}
	return s.reply(release)
}

func fetchPlannedRelease(ctx context.Context, client api.Client, id string) (flow.PlannedRelease, error) {
	segment, err := mcpRecordIDSegment(id, "release_id")
	if err != nil {
		return flow.PlannedRelease{}, err
	}
	var release flow.PlannedRelease
	err = client.Get(ctx, "/v1/releases/"+segment, &release)
	return release, err
}

func releasePin(r flow.PlannedRelease) plannedReleasePin {
	return plannedReleasePin{ReleaseID: r.ID, Status: r.Status, Phase: r.Phase, Step: r.Step}
}

func describeRelease(r flow.PlannedRelease) string {
	var text strings.Builder
	fmt.Fprintf(&text, "Release %s: %q\nWorkstream: %s\nOwner: %s\nStatus: %s", r.ID, r.Name, r.Workstream, r.Owner, r.Status)
	if r.Phase != "" {
		fmt.Fprintf(&text, " (%s)", r.Phase)
	}
	if r.Rollout != nil {
		fmt.Fprintf(&text, "\nRollout: flag %q, step %d of %d", r.Rollout.Flag, r.Step, len(r.Rollout.Steps))
	}
	return text.String()
}

func rolloutStepText(r flow.PlannedRelease, step int) string {
	if r.Rollout == nil || step < 1 || step > len(r.Rollout.Steps) {
		return fmt.Sprintf("Step %d", step)
	}
	st := r.Rollout.Steps[step-1]
	return fmt.Sprintf("Step %d: audience %q, health check %q, observe %s", step, st.Audience, st.HealthCheck, st.Observe)
}

func writeReleaseSpec(text *strings.Builder, spec flow.ReleaseSpec) {
	fmt.Fprintf(text, "Name: %q\nOwner: %s\nHypothesis: %q", spec.Name, spec.Owner, spec.Hypothesis)
	if spec.HypothesisFrom != "" {
		fmt.Fprintf(text, "\nHypothesis from: %s", spec.HypothesisFrom)
	}
	if spec.PlannedIn != "" {
		fmt.Fprintf(text, "\nPlanned in: %s", spec.PlannedIn)
	}
	if spec.Rollout == nil {
		text.WriteString("\nRollout: none; the release waits for sign-off once every member is deployed")
		return
	}
	fmt.Fprintf(text, "\nRollout flag: %q\nOld path: %q\nRollback: %q", spec.Rollout.Flag, spec.Rollout.OldPath, spec.Rollout.Rollback)
	for i, st := range spec.Rollout.Steps {
		fmt.Fprintf(text, "\nStep %d: audience %q, health check %q, observe %s", i+1, st.Audience, st.HealthCheck, st.Observe)
	}
}

func prepareCreatePlannedRelease(ctx context.Context, client api.Client, _ string, input createPlannedReleaseInput) (confirmation[createReleasePin], error) {
	if !flow.ValidWorkstreamName(input.Workstream) {
		return confirmation[createReleasePin]{}, fmt.Errorf("invalid workstream name")
	}
	if len(input.Items) == 0 {
		return confirmation[createReleasePin]{}, fmt.Errorf("items needs at least one item ID")
	}
	var board api.Board
	if err := client.Get(ctx, "/v1/board?workstream="+url.QueryEscape(input.Workstream), &board); err != nil {
		return confirmation[createReleasePin]{}, err
	}
	req := flow.CreateReleaseRequest{Workstream: input.Workstream, Items: append([]string{}, input.Items...), ReleaseSpec: flow.ReleaseSpec{
		Name: input.Name, Owner: input.Owner, Hypothesis: input.Hypothesis, HypothesisFrom: input.HypothesisFrom, PlannedIn: input.PlannedIn, Rollout: input.Rollout,
	}}
	var text strings.Builder
	fmt.Fprintf(&text, "Create a planned release in workstream %s?\n", input.Workstream)
	writeReleaseSpec(&text, req.ReleaseSpec)
	for _, id := range req.Items {
		item := boardItem(board, id)
		if item == nil {
			return confirmation[createReleasePin]{}, fmt.Errorf("unknown item %s", id)
		}
		fmt.Fprintf(&text, "\nMember: %s %q (%s)", item.ID, item.Title, item.Status)
	}
	return confirmation[createReleasePin]{pin: createReleasePin{Request: req}, message: text.String()}, nil
}

func commitCreatePlannedRelease(ctx context.Context, client api.Client, _ string, pin createReleasePin, _, nonce string) (any, error) {
	return postReleaseCommand(ctx, client, "/v1/releases", nonce, pin.Request)
}

func prepareJoinPlannedRelease(ctx context.Context, client api.Client, _ string, input joinPlannedReleaseInput) (confirmation[releaseRequestPin[api.ReleaseJoinRequest]], error) {
	type result = confirmation[releaseRequestPin[api.ReleaseJoinRequest]]
	if strings.TrimSpace(input.ItemID) == "" {
		return result{}, fmt.Errorf("item_id is required")
	}
	release, err := fetchPlannedRelease(ctx, client, input.ReleaseID)
	if err != nil {
		return result{}, err
	}
	var board api.Board
	if err := client.Get(ctx, "/v1/board", &board); err != nil {
		return result{}, err
	}
	item := boardItem(board, input.ItemID)
	if item == nil {
		return result{}, fmt.Errorf("unknown item %s", input.ItemID)
	}
	message := fmt.Sprintf("Add item %s %q (%s) to this planned release?\n%s", item.ID, item.Title, item.Status, describeRelease(release))
	return result{pin: releaseRequestPin[api.ReleaseJoinRequest]{Release: releasePin(release), Body: api.ReleaseJoinRequest{ItemID: item.ID}}, message: message}, nil
}

func commitJoinPlannedRelease(ctx context.Context, client api.Client, _ string, pin releaseRequestPin[api.ReleaseJoinRequest], _, nonce string) (any, error) {
	return postReleaseCommand(ctx, client, "/v1/releases/"+url.PathEscape(pin.Release.ReleaseID)+"/join", nonce, pin.Body)
}

func prepareReportRolloutStep(ctx context.Context, client api.Client, _ string, input reportRolloutStepInput) (confirmation[releaseRequestPin[flow.RolloutReport]], error) {
	type result = confirmation[releaseRequestPin[flow.RolloutReport]]
	report := flow.RolloutReport{Step: input.Step, Outcome: input.Outcome, Summary: input.Summary, Evidence: input.Evidence, Reason: input.Reason}
	if err := report.Validate(); err != nil {
		return result{}, err
	}
	release, err := fetchPlannedRelease(ctx, client, input.ReleaseID)
	if err != nil {
		return result{}, err
	}
	var text strings.Builder
	fmt.Fprintf(&text, "Report rollout step %d as %s?\n%s\n%s", report.Step, report.Outcome, describeRelease(release), rolloutStepText(release, report.Step))
	if report.Outcome == "passed" {
		fmt.Fprintf(&text, "\nSummary: %q\nEvidence: %q", report.Summary, report.Evidence)
	} else {
		fmt.Fprintf(&text, "\nReason: %q", report.Reason)
		if report.Evidence != "" {
			fmt.Fprintf(&text, "\nEvidence: %q", report.Evidence)
		}
		text.WriteString("\nA failed check pauses the step until the owner rolls back or resumes it.")
	}
	return result{pin: releaseRequestPin[flow.RolloutReport]{Release: releasePin(release), Body: report}, message: text.String()}, nil
}

func commitReportRolloutStep(ctx context.Context, client api.Client, _ string, pin releaseRequestPin[flow.RolloutReport], _, nonce string) (any, error) {
	return postReleaseCommand(ctx, client, "/v1/releases/"+url.PathEscape(pin.Release.ReleaseID)+"/steps", nonce, pin.Body)
}

func prepareRolloutStep(ctx context.Context, client api.Client, input rolloutStepInput, verb string) (confirmation[releaseRequestPin[api.RolloutStepRequest]], error) {
	type result = confirmation[releaseRequestPin[api.RolloutStepRequest]]
	if input.Step < 1 {
		return result{}, fmt.Errorf("step must count from 1")
	}
	release, err := fetchPlannedRelease(ctx, client, input.ReleaseID)
	if err != nil {
		return result{}, err
	}
	message := fmt.Sprintf("%s?\n%s\n%s", verb, describeRelease(release), rolloutStepText(release, input.Step))
	return result{pin: releaseRequestPin[api.RolloutStepRequest]{Release: releasePin(release), Body: api.RolloutStepRequest{Step: input.Step}}, message: message}, nil
}

func prepareAdvanceRollout(ctx context.Context, client api.Client, _ string, input rolloutStepInput) (confirmation[releaseRequestPin[api.RolloutStepRequest]], error) {
	return prepareRolloutStep(ctx, client, input, fmt.Sprintf("Advance the rollout to step %d", input.Step))
}

func commitAdvanceRollout(ctx context.Context, client api.Client, _ string, pin releaseRequestPin[api.RolloutStepRequest], _, nonce string) (any, error) {
	return postReleaseCommand(ctx, client, "/v1/releases/"+url.PathEscape(pin.Release.ReleaseID)+"/advance", nonce, pin.Body)
}

func prepareResumeRollout(ctx context.Context, client api.Client, _ string, input rolloutStepInput) (confirmation[releaseRequestPin[api.RolloutStepRequest]], error) {
	return prepareRolloutStep(ctx, client, input, fmt.Sprintf("Resume the paused rollout and observe step %d again", input.Step))
}

func commitResumeRollout(ctx context.Context, client api.Client, _ string, pin releaseRequestPin[api.RolloutStepRequest], _, nonce string) (any, error) {
	return postReleaseCommand(ctx, client, "/v1/releases/"+url.PathEscape(pin.Release.ReleaseID)+"/resume", nonce, pin.Body)
}

func prepareSignOffPlannedRelease(ctx context.Context, client api.Client, _ string, input signOffPlannedReleaseInput) (confirmation[releaseRequestPin[api.ReleaseSignOffRequest]], error) {
	type result = confirmation[releaseRequestPin[api.ReleaseSignOffRequest]]
	release, err := fetchPlannedRelease(ctx, client, input.ReleaseID)
	if err != nil {
		return result{}, err
	}
	var text strings.Builder
	fmt.Fprintf(&text, "Sign off planned release %s?\n%s", release.ID, describeRelease(release))
	for _, m := range release.Members {
		fmt.Fprintf(&text, "\nMember: %s", m.ItemID)
	}
	if input.Link != "" {
		fmt.Fprintf(&text, "\nLink: %q", input.Link)
	}
	text.WriteString("\nSign-off finishes every deployed member that is not yet done.")
	pin := releaseRequestPin[api.ReleaseSignOffRequest]{Release: releasePin(release), Body: api.ReleaseSignOffRequest{Link: input.Link}}
	return result{pin: pin, message: text.String(), edit: "note", value: input.Note}, nil
}

func commitSignOffPlannedRelease(ctx context.Context, client api.Client, _ string, pin releaseRequestPin[api.ReleaseSignOffRequest], note, nonce string) (any, error) {
	body := pin.Body
	body.Note = note
	return postReleaseCommand(ctx, client, "/v1/releases/"+url.PathEscape(pin.Release.ReleaseID)+"/signoff", nonce, body)
}

func prepareProposeRelease(ctx context.Context, client api.Client, _ string, input proposeReleaseInput) (confirmation[proposeReleasePin], error) {
	if (input.Release == "") == (input.New == nil) {
		return confirmation[proposeReleasePin]{}, fmt.Errorf("give exactly one of release or new")
	}
	_, item, err := itemForConfirmation(ctx, client, input.ItemID)
	if err != nil {
		return confirmation[proposeReleasePin]{}, err
	}
	choice := flow.ReleaseChoice{Release: input.Release, Slices: append([]int(nil), input.Slices...)}
	var text strings.Builder
	fmt.Fprintf(&text, "Tag item %s %q (%s) for a planned release?\n", item.ID, item.Title, item.Status)
	if input.New != nil {
		spec := *input.New
		choice.New = &spec
		text.WriteString("New release, created when the plan is approved:\n")
		writeReleaseSpec(&text, spec)
	} else {
		release, err := fetchPlannedRelease(ctx, client, input.Release)
		if err != nil {
			return confirmation[proposeReleasePin]{}, err
		}
		fmt.Fprintf(&text, "Joins when the plan is approved:\n%s", describeRelease(release))
	}
	if len(choice.Slices) > 0 {
		fmt.Fprintf(&text, "\nPlan positions: %v", choice.Slices)
	} else {
		text.WriteString("\nTags the whole item")
	}
	return confirmation[proposeReleasePin]{pin: proposeReleasePin{ItemID: item.ID, Status: item.Status, Choice: choice}, message: text.String()}, nil
}

func commitProposeRelease(ctx context.Context, client api.Client, _ string, pin proposeReleasePin, _, nonce string) (any, error) {
	return postReleaseCommand(ctx, client, "/v1/items/"+url.PathEscape(pin.ItemID)+"/planned-release", nonce, pin.Choice)
}

func postReleaseCommand(ctx context.Context, client api.Client, path, nonce string, body any) (any, error) {
	var result flow.Result
	if err := client.Post(ctx, path, "mcp-confirm:"+nonce, body, &result); err != nil {
		return nil, err
	}
	output := mcpCommitResult(result)
	for _, event := range result.Events {
		var ref struct {
			ReleaseID string `json:"release_id"`
		}
		if json.Unmarshal(event.Data, &ref) == nil && ref.ReleaseID != "" {
			output["release_id"] = ref.ReleaseID
			break
		}
	}
	if len(result.Notes) > 0 {
		output["notes"] = result.Notes
	}
	return output, nil
}
