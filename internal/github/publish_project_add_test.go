package github

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"
)

func projectPage(public bool) string {
	visibility := `"public":false,`
	if public {
		visibility = `"public":true,`
	}
	return strings.Replace(publishPage("In progress", "OPEN", "[]", "[]"), `"id":"P1",`, `"id":"P1",`+visibility, 1)
}

func missingIssueCall() ghExchange {
	return ghExchange{args: []string{"api", "repos/acme/app/issues/9"}, response: `{"number":9,"state":"open","assignees":[],"labels":[]}`}
}

func visibilityCall(visibility string) ghExchange {
	return ghExchange{args: []string{"api", "graphql", "-f", "query=" + issueVisibilityQuery, "-f", "owner=acme", "-f", "name=app", "-F", "number=9"}, response: `{"data":{"repository":{"visibility":"` + visibility + `","issue":{"id":"I_9"}}}}`}
}

func addCall(response string, err error) ghExchange {
	return ghExchange{args: []string{"api", "graphql", "-f", "query=" + addFollowUpMutation, "-f", "project=P1", "-f", "content=I_9"}, response: response, err: err}
}

const addedItem = `{"data":{"addProjectV2ItemById":{"item":{"id":"PV9"}}}}`

const missingReview = `{"seq":3,"item_id":"I9","slice_id":"I9.1","ref":"acme/app#9","transition":"in_review"}` + "\n"
const missingApproved = `{"seq":4,"item_id":"I9","slice_id":"I9.1","ref":"acme/app#9","transition":"approved"}` + "\n"
const missingDone = `{"seq":5,"item_id":"I9","ref":"acme/app#9","transition":"done"}` + "\n"

func TestPublisherProjectAddAddsMissingIssueAndSetsStatus(t *testing.T) {
	for _, tt := range []struct {
		name       string
		public     bool
		visibility string
	}{
		{"private project, private repository", false, "PRIVATE"},
		{"private project, internal repository", false, "INTERNAL"},
		{"public project, public repository", true, "PUBLIC"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			options := publisherOptions(t)
			options.ProjectAdd = true
			gh, check := exchanges(t, []ghExchange{
				projectCall(projectPage(tt.public)),
				missingIssueCall(),
				visibilityCall(tt.visibility),
				addCall(addedItem, nil),
				statusCallFor("PV9", "review"),
			})
			var out, notes bytes.Buffer
			if err := gh.Publish(t.Context(), options, strings.NewReader(missingReview+missingApproved), &out, &notes); err != nil {
				t.Fatal(err)
			}
			check()
			if notes.Len() != 0 || !strings.Contains(out.String(), "added acme/app#9 to project\nset acme/app#9 In review\n") {
				t.Fatal(out.String(), notes.String())
			}
			state, err := loadPublishState(options.StateFile)
			if err != nil || state.Issues["acme/app#9"] == nil || !state.Issues["acme/app#9"].OnProject || state.Issues["acme/app#9"].Status != "In review" {
				t.Fatal(state, err)
			}
		})
	}
}

func TestPublisherProjectAddOffLeavesMissingIssueOff(t *testing.T) {
	options := publisherOptions(t)
	gh, check := exchanges(t, []ghExchange{projectCall(projectPage(false)), missingIssueCall()})
	var out, notes bytes.Buffer
	if err := gh.Publish(t.Context(), options, strings.NewReader(missingReview), &out, &notes); err != nil {
		t.Fatal(err)
	}
	check()
	if notes.String() != "acme/app#9: not on project; Status skipped\n" || out.Len() != 0 {
		t.Fatal(out.String(), notes.String())
	}
	state, err := loadPublishState(options.StateFile)
	if err != nil || state.Issues["acme/app#9"].OnProject {
		t.Fatal(state, err)
	}
}

func TestPublisherProjectAddRefusesNonPublicRepositoryOnPublicProject(t *testing.T) {
	for _, visibility := range []string{"PRIVATE", "INTERNAL"} {
		t.Run(visibility, func(t *testing.T) {
			options := publisherOptions(t)
			options.ProjectAdd = true
			gh, check := exchanges(t, []ghExchange{projectCall(projectPage(true)), missingIssueCall(), visibilityCall(visibility)})
			var out, notes bytes.Buffer
			if err := gh.Publish(t.Context(), options, strings.NewReader(missingReview), &out, &notes); err != nil {
				t.Fatal(err)
			}
			check()
			want := "acme/app#9: " + strings.ToLower(visibility) + " repository issue not added to public project; Status skipped\n"
			if notes.String() != want || out.Len() != 0 {
				t.Fatal(out.String(), notes.String())
			}
		})
	}
}

func TestPublisherProjectAddRefusesWhenProjectVisibilityUnknown(t *testing.T) {
	options := publisherOptions(t)
	options.ProjectAdd = true
	gh, check := exchanges(t, []ghExchange{projectCall(publishPage("In progress", "OPEN", "[]", "[]")), missingIssueCall(), visibilityCall("PUBLIC")})
	var notes bytes.Buffer
	if err := gh.Publish(t.Context(), options, strings.NewReader(missingReview), &bytes.Buffer{}, &notes); err != nil {
		t.Fatal(err)
	}
	check()
	if notes.String() != "acme/app#9: project visibility unknown; not added to project; Status skipped\n" {
		t.Fatal(notes.String())
	}
}

func TestPublisherProjectAddFailureNotesAndContinues(t *testing.T) {
	const onProjectReview = `{"seq":6,"item_id":"I1","slice_id":"I1.1","ref":"acme/app#7","transition":"in_review"}` + "\n"
	for _, tt := range []struct {
		name string
		add  ghExchange
		note string
	}{
		{"GraphQL error", addCall(`{"errors":[{"message":"Resource not accessible by integration"}]}`, nil), "acme/app#9: could not add to project (add project item: Resource not accessible by integration); Status skipped\n"},
		{"command failure", addCall("", errors.New("exit status 1")), "acme/app#9: could not add to project (exit status 1); Status skipped\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			options := publisherOptions(t)
			options.ProjectAdd = true
			gh, check := exchanges(t, []ghExchange{
				projectCall(projectPage(false)),
				missingIssueCall(),
				visibilityCall("PRIVATE"),
				tt.add,
				statusCall("review"),
			})
			var out, notes bytes.Buffer
			if err := gh.Publish(t.Context(), options, strings.NewReader(missingReview+onProjectReview), &out, &notes); err != nil {
				t.Fatal(err)
			}
			check()
			if notes.String() != tt.note || out.String() != "set acme/app#7 In review\n" {
				t.Fatal(out.String(), notes.String())
			}
			state, err := loadPublishState(options.StateFile)
			if err != nil || state.Seq != 6 || state.Issues["acme/app#9"].OnProject {
				t.Fatal(state, err)
			}
		})
	}
}

func TestPublisherProjectAddDoesNotReAddRemovedIssue(t *testing.T) {
	options := publisherOptions(t)
	options.ProjectAdd = true
	gh, check := exchanges(t, []ghExchange{
		projectCall(projectPage(false)),
		missingIssueCall(),
		visibilityCall("PRIVATE"),
		addCall(addedItem, nil),
		statusCallFor("PV9", "review"),
	})
	if err := gh.Publish(t.Context(), options, strings.NewReader(missingReview), &bytes.Buffer{}, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	check()
	gh, check = exchanges(t, []ghExchange{projectCall(projectPage(false)), missingIssueCall(), apiCall("-X", "PATCH", "repos/acme/app/issues/9", "-f", "state=closed", "-f", "state_reason=completed")})
	var out, notes bytes.Buffer
	if err := gh.Publish(t.Context(), options, strings.NewReader(missingApproved+missingDone), &out, &notes); err != nil {
		t.Fatal(err)
	}
	check()
	if notes.String() != "acme/app#9: not on project; Status skipped\nacme/app#9: not on project; Status skipped\n" || out.String() != "closed acme/app#9\n" {
		t.Fatal(out.String(), notes.String())
	}
}

func TestPublisherProjectAddKeepsRemovalAcrossReadoption(t *testing.T) {
	options := publisherOptions(t)
	options.ProjectAdd = true
	state := publishState{Issues: map[string]*publishedIssue{"acme/app#9": {AdoptedSeq: 1, OnProject: true}}}
	if err := savePublishState(options.StateFile, state); err != nil {
		t.Fatal(err)
	}
	gh, check := exchanges(t, []ghExchange{projectCall(projectPage(false)), missingIssueCall()})
	var notes bytes.Buffer
	input := strings.Replace(missingReview, `"seq":3`, `"seq":3,"adopted_seq":2`, 1)
	if err := gh.Publish(t.Context(), options, strings.NewReader(input), &bytes.Buffer{}, &notes); err != nil {
		t.Fatal(err)
	}
	check()
	if notes.String() != "acme/app#9: not on project; Status skipped\n" {
		t.Fatal(notes.String())
	}
}

func TestPublisherProjectAddLeavesOffAnIssueItOnceSetStatusOn(t *testing.T) {
	options := publisherOptions(t)
	options.ProjectAdd = true
	if err := os.WriteFile(options.StateFile, []byte(`{"issues":{"acme/app#9":{"status":"In progress"}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	gh, check := exchanges(t, []ghExchange{projectCall(projectPage(false)), missingIssueCall()})
	var notes bytes.Buffer
	if err := gh.Publish(t.Context(), options, strings.NewReader(missingReview), &bytes.Buffer{}, &notes); err != nil {
		t.Fatal(err)
	}
	check()
	if notes.String() != "acme/app#9: not on project; Status skipped\n" {
		t.Fatal(notes.String())
	}
}
