package clitest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"

	"github.com/jystringfellow/metronome/internal/flow"
)

func AppendConnectorLog(name string, value any) error {
	file, err := os.OpenFile(filepath.Join(os.Getenv("EXAMPLE_FIXTURES"), name), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0600)
	if err != nil {
		return err
	}
	defer file.Close()
	return json.NewEncoder(file).Encode(value)
}

func ConnectorArg(args []string, prefix string) string {
	for _, arg := range args {
		if value, ok := strings.CutPrefix(arg, prefix); ok {
			return value
		}
	}
	return ""
}

type ConnectorRound struct {
	Target    string
	Kind      string
	Snapshot  []flow.Item
	Batch     []flow.Transition
	Args      []string
	Board     string
	HasBoard  bool
	Config    string
	HasConfig bool
}

func pairedMetronome(args []string) (int, error) {
	if os.Getenv("EXAMPLE_CHECK_APP_SCOPE") != "" && args[0] == "github" {
		want := "app-read-fixture"
		if args[1] == "publish" {
			want = "app-fixture"
		}
		if os.Getenv("GH_TOKEN") != want {
			return 0, fmt.Errorf("unexpected token scope")
		}
	}
	round := ConnectorRound{Kind: args[1], Target: ConnectorArg(args, "--repo=")}
	assignee := "team"
	if args[0] == "ado" {
		round.Target = ConnectorArg(args, "--project=")
		assignee = "team@example.com"
	} else if args[1] == "publish" {
		round.Target = os.Getenv("METRONOME_PUBLISHER_REPO")
	}
	if ConnectorArg(args, "--assignee=") != assignee {
		return 0, fmt.Errorf("unexpected %s %s assignee", args[0], args[1])
	}
	if round.Target == "acme/lib" {
		lock, err := os.Open(filepath.Join(os.Getenv("EXAMPLE_FIXTURES"), "writer-lock"))
		if err != nil {
			return 0, err
		}
		defer lock.Close()
		if err := TryLockShared(lock); err != nil {
			return 0, AppendConnectorLog("overlap", round.Target)
		}
	}
	var stdin io.Reader
	if args[1] == "publish" {
		round.Args = args
		round.Board, round.HasBoard = os.LookupEnv("METRONOME_BOARD_URL")
		round.Config, round.HasConfig = os.LookupEnv("METRONOME_PUBLISHER_CONFIG")
		data, err := io.ReadAll(os.Stdin)
		if err != nil {
			return 0, err
		}
		stdin = bytes.NewReader(data)
		for encoded := range bytes.SplitSeq(bytes.TrimSpace(data), []byte("\n")) {
			if len(encoded) == 0 {
				continue
			}
			var record flow.Transition
			if err := json.Unmarshal(encoded, &record); err != nil {
				return 0, err
			}
			round.Batch = append(round.Batch, record)
		}
	} else {
		var snapshot struct{ Items []flow.Item }
		data, err := os.ReadFile(os.Getenv("METRONOME_ITEMS"))
		if err != nil {
			return 0, err
		}
		if err := json.Unmarshal(data, &snapshot); err != nil {
			return 0, err
		}
		round.Snapshot = snapshot.Items
	}
	if err := AppendConnectorLog("rounds", round); err != nil {
		return 0, err
	}
	code := runner(context.Background(), args, os.Stdout, os.Stderr, stdin, "")
	if code != 0 && slices.ContainsFunc(round.Batch, func(record flow.Transition) bool {
		return record.Ref == "acme/app#4"
	}) && FileExists(filepath.Join(os.Getenv("EXAMPLE_FIXTURES"), "writer-blocked")) {
		return code, os.WriteFile(filepath.Join(os.Getenv("EXAMPLE_FIXTURES"), "writer-returned"), nil, 0600)
	}
	return code, nil
}

func fakeConnectorProvider(provider string, args []string) (int, error) {
	if err := AppendConnectorLog("calls", append([]string{provider}, args...)); err != nil {
		return 0, err
	}
	if provider == "fake-az" {
		return fakePairedADO(args)
	}
	return fakePairedGitHub(args)
}

func fakePairedGitHub(args []string) (int, error) {
	if slices.Equal(args, []string{"api", "user", "--jq", ".login"}) {
		fmt.Fprintln(os.Stderr, "signed-in login unavailable for a GitHub App")
		return 1, nil
	}
	dir := os.Getenv("EXAMPLE_FIXTURES")
	query := ConnectorArg(args, "query=")
	if strings.Contains(query, "closedByPullRequestsReferences") {
		fmt.Fprintln(os.Stdout, `{"data":{"repository":{"issues":{"pageInfo":{"hasNextPage":false},"nodes":[]}}}}`)
		return 0, nil
	}
	if strings.Contains(query, "ProjectV2ItemFieldNumberValue") {
		fmt.Fprintln(os.Stdout, `{"data":{"repositoryOwner":{"projectV2":{"field":{"__typename":"ProjectV2Field","dataType":"NUMBER"},"items":{"pageInfo":{"hasNextPage":false},"nodes":[]}}}}}`)
		return 0, nil
	}
	statusPath := filepath.Join(dir, "app-1-status")
	repo := "app"
	if slices.Contains(args, "acme/lib") || ConnectorArg(args, "repos/acme/lib/") != "" {
		repo = "lib"
	}
	path := ConnectorArg(args, "repos/acme/"+repo+"/issues")
	marker := func(number int) string { return filepath.Join(dir, fmt.Sprintf("%s-%d-claim", repo, number)) }
	assignee := func(number int) string { return filepath.Join(dir, fmt.Sprintf("%s-%d-assignee", repo, number)) }
	issue := func(number int) map[string]any {
		labels, people := []map[string]string{}, []map[string]string{}
		if FileExists(marker(number)) {
			labels = append(labels, map[string]string{"name": "metronome:claimed:hosted"})
		}
		if number == 3 {
			labels = append(labels, map[string]string{"name": "metronome:claimed:foreign"})
		}
		if FileExists(assignee(number)) {
			people = append(people, map[string]string{"login": "team"})
		}
		if repo == "app" && number == 2 && FileExists(filepath.Join(dir, "app-2-source-owner")) {
			people = append(people, map[string]string{"login": "owner"})
		}
		state := "open"
		if FileExists(filepath.Join(dir, fmt.Sprintf("%s-%d-closed", repo, number))) {
			state = "closed"
		}
		return map[string]any{"number": number, "title": "Example", "state": state, "labels": labels, "assignees": people}
	}
	if strings.Contains(query, "ProjectV2SingleSelectField") {
		if !slices.Contains(args, "owner=acme") || !slices.Contains(args, "number=3") {
			return 0, fmt.Errorf("unexpected GitHub Project target")
		}
		status, _ := os.ReadFile(statusPath)
		if len(status) == 0 {
			status = []byte("Ready")
		}
		issue := issue(1)
		fmt.Fprintf(os.Stdout, `{"data":{"repositoryOwner":{"projectV2":{"id":"project","field":{"__typename":"ProjectV2SingleSelectField","id":"field","options":[{"id":"r","name":"Ready"},{"id":"p","name":"In progress"},{"id":"v","name":"In review"},{"id":"d","name":"Done"}]},"items":{"pageInfo":{"hasNextPage":false},"nodes":[{"id":"app-1","content":{"__typename":"Issue","number":1,"state":%q,"repository":{"nameWithOwner":"acme/app"},"labels":{"nodes":`, issue["state"])
		if err := json.NewEncoder(os.Stdout).Encode(issue["labels"]); err != nil {
			return 0, err
		}
		fmt.Fprint(os.Stdout, `},"assignees":{"nodes":`)
		if err := json.NewEncoder(os.Stdout).Encode(issue["assignees"]); err != nil {
			return 0, err
		}
		fmt.Fprintf(os.Stdout, `}},"fieldValueByName":{"name":%q}}]}}}}}`, status)
		return 0, nil
	}
	if strings.Contains(query, "updateProjectV2ItemFieldValue") {
		status := map[string]string{"r": "Ready", "p": "In progress", "v": "In review", "d": "Done"}[ConnectorArg(args, "option=")]
		if status == "" || !slices.Contains(args, "project=project") || !slices.Contains(args, "item=app-1") {
			return 0, fmt.Errorf("unexpected GitHub Project write")
		}
		fmt.Fprintln(os.Stdout, `{"data":{"updateProjectV2ItemFieldValue":{"projectV2Item":{"id":"app-1"}}}}`)
		return 0, os.WriteFile(statusPath, []byte(status), 0600)
	}
	if strings.HasPrefix(path, "?") {
		issues := []any{issue(1), issue(2), issue(3)}
		if repo == "app" && FileExists(filepath.Join(dir, "include-four")) {
			issues = append(issues, issue(4), issue(5))
		}
		return 0, json.NewEncoder(os.Stdout).Encode(issues)
	}
	if len(args) > 2 && args[0] == "label" && args[1] == "create" && args[2] == "metronome:claimed:hosted" {
		return 0, nil
	}
	var number int
	var resource string
	if n, _ := fmt.Sscanf(path, "/%d/%s", &number, &resource); n == 0 {
		return 0, fmt.Errorf("unexpected gh call: %v", args)
	}
	switch {
	case resource == "comments" && slices.Contains(args, "--paginate"):
		fmt.Fprintln(os.Stdout, `[]`)
	case slices.Contains(args, "PATCH") && slices.Contains(args, "state=closed"):
		return 0, os.WriteFile(filepath.Join(dir, fmt.Sprintf("%s-%d-closed", repo, number)), nil, 0600)
	case resource == "comments":
	case resource == "":
		return 0, json.NewEncoder(os.Stdout).Encode(issue(number))
	case resource == "labels" && slices.Contains(args, "labels[]=metronome:claimed:hosted"):
		if number == 4 && FileExists(filepath.Join(dir, "writer-fifo")) {
			lock, err := os.Open(filepath.Join(dir, "writer-lock"))
			if err != nil {
				return 0, err
			}
			defer lock.Close()
			if err := TryLockExclusive(lock); err != nil {
				return 0, err
			}
			signal.Ignore(syscall.SIGTERM)
			if err := os.WriteFile(filepath.Join(dir, "writer-blocked"), nil, 0600); err != nil {
				return 0, err
			}
			fifo, err := os.Open(filepath.Join(dir, "writer-fifo"))
			if err != nil {
				return 0, err
			}
			fifo.Close()
		}
		if FileExists(filepath.Join(dir, "fail-gh")) {
			return 1, nil
		}
		return 0, os.WriteFile(marker(number), nil, 0600)
	case resource == "labels/metronome:claimed:hosted" && slices.Contains(args, "DELETE"):
		return 0, os.Remove(marker(number))
	case resource == "assignees" && slices.Contains(args, "assignees[]=team"):
		if slices.Contains(args, "DELETE") {
			return 0, os.Remove(assignee(number))
		}
		return 0, os.WriteFile(assignee(number), nil, 0600)
	default:
		return 0, fmt.Errorf("unexpected gh call: %v", args)
	}
	return 0, nil
}

func fakePairedADO(args []string) (int, error) {
	if !slices.Contains(args, "https://dev.azure.com/example") || !slices.Contains(args, "project=Team") {
		return 0, fmt.Errorf("unexpected Azure target: %v", args)
	}
	dir := os.Getenv("EXAMPLE_FIXTURES")
	statePath := func(id int) string { return filepath.Join(dir, fmt.Sprintf("azure-%d.json", id)) }
	item := func(id int) FakeAzureItem {
		if data, err := os.ReadFile(statePath(id)); err == nil {
			var stored FakeAzureItem
			if json.Unmarshal(data, &stored) == nil {
				return stored
			}
		}
		fields := map[string]any{"System.TeamProject": "Team", "System.Title": "Example", "System.State": "New", "System.Tags": ""}
		if id == 11 {
			fields["System.Tags"] = "metronome:claimed:boards"
		} else if id == 12 {
			fields["System.Tags"] = "metronome:claimed:foreign"
		}
		return FakeAzureItem{ID: id, Rev: 1, Fields: fields}
	}
	request := func(dst any) error {
		data, err := os.ReadFile(args[slices.Index(args, "--in-file")+1])
		if err != nil {
			return err
		}
		return json.Unmarshal(data, dst)
	}
	switch args[slices.Index(args, "--resource")+1] {
	case "queries":
		fmt.Fprintln(os.Stdout, `{"isFolder":false,"wiql":"SELECT [System.Id] FROM WorkItems"}`)
		return 0, nil
	case "wiql":
		var body struct{ Query string }
		if err := request(&body); err != nil {
			return 0, err
		}
		if literals := fakeTagLiteral.FindAllStringSubmatch(body.Query, -1); len(literals) > 0 {
			ids := []map[string]int{}
			files, _ := filepath.Glob(filepath.Join(dir, "azure-*.json"))
			for _, file := range files {
				var id int
				if _, err := fmt.Sscanf(filepath.Base(file), "azure-%d.json", &id); err != nil || id < 100 {
					continue
				}
				tags, _ := item(id).Fields["System.Tags"].(string)
				if slices.ContainsFunc(literals, func(literal []string) bool {
					return strings.Contains(strings.ToLower(tags), strings.ToLower(strings.ReplaceAll(literal[1], "''", "'")))
				}) {
					ids = append(ids, map[string]int{"id": id})
				}
			}
			return 0, json.NewEncoder(os.Stdout).Encode(map[string]any{"queryResultType": "workItem", "workItems": ids})
		}
		fmt.Fprintln(os.Stdout, `{"queryResultType":"workItem","workItems":[{"id":10},{"id":11},{"id":12}]}`)
		return 0, nil
	case "workitemtypefields":
		fmt.Fprintln(os.Stdout, `{"value":[]}`)
		return 0, nil
	case "workitemsbatch":
		var batch struct{ IDs []int }
		if err := request(&batch); err != nil {
			return 0, err
		}
		values := make([]FakeAzureItem, 0, len(batch.IDs))
		for _, id := range batch.IDs {
			values = append(values, item(id))
		}
		return 0, json.NewEncoder(os.Stdout).Encode(map[string]any{"count": len(values), "value": values})
	case "workitemtypes":
		switch ConnectorArg(args, "type=") {
		case "Feature":
			fmt.Fprintln(os.Stdout, `{"name":"Feature","states":[{"name":"New"},{"name":"In Progress"},{"name":"Done"}]}`)
		case "Product Backlog Item":
			fmt.Fprintln(os.Stdout, `{"name":"Product Backlog Item","states":[{"name":"New"},{"name":"Committed"},{"name":"Done"}],"transitions":{"New":[{"to":"Committed"}]}}`)
		case "Task":
			fmt.Fprintln(os.Stdout, `{"name":"Task","states":[{"name":"New"},{"name":"In Progress"},{"name":"Done"}]}`)
		default:
			return 0, fmt.Errorf("unexpected metadata request")
		}
		return 0, nil
	case "workitems":
		var id int
		fmt.Sscanf(ConnectorArg(args, "id="), "%d", &id)
		method := args[slices.Index(args, "--http-method")+1]
		if method == "GET" {
			if !FileExists(statePath(id)) {
				return 1, nil
			}
			return 0, json.NewEncoder(os.Stdout).Encode(item(id))
		}
		var patch []struct {
			Path, Op string
			Value    any
		}
		if err := request(&patch); err != nil {
			return 0, err
		}
		save := func(updated FakeAzureItem) (int, error) {
			data, err := json.Marshal(updated)
			if err != nil {
				return 0, err
			}
			temp := statePath(updated.ID) + ".tmp"
			if err := os.WriteFile(temp, data, 0600); err != nil {
				return 0, err
			}
			if err := os.Rename(temp, statePath(updated.ID)); err != nil {
				return 0, err
			}
			return 0, json.NewEncoder(os.Stdout).Encode(updated)
		}
		relations := func(updated *FakeAzureItem) {
			for _, change := range patch {
				if change.Path == "/relations/-" {
					updated.Relations = append(updated.Relations, change.Value)
				} else if index, ok := strings.CutPrefix(change.Path, "/relations/"); ok && change.Op == "remove" {
					var n int
					fmt.Sscanf(index, "%d", &n)
					updated.Relations = slices.Delete(updated.Relations, n, n+1)
				}
			}
		}
		if method == "POST" {
			files, _ := filepath.Glob(filepath.Join(dir, "azure-1??.json"))
			created := FakeAzureItem{ID: 101 + len(files), Rev: 1, Fields: map[string]any{"System.TeamProject": "Team", "System.WorkItemType": ConnectorArg(args, "type=$"), "System.State": "New"}}
			for _, change := range patch {
				if key, ok := strings.CutPrefix(change.Path, "/fields/"); ok {
					created.Fields[key] = change.Value
				}
			}
			relations(&created)
			if err := AppendConnectorLog("creates", created); err != nil {
				return 0, err
			}
			return save(created)
		}
		if err := AppendConnectorLog("patches", struct {
			ID    int
			Patch any
		}{id, patch}); err != nil {
			return 0, err
		}
		updated := item(id)
		if patch[0].Op != "test" || patch[0].Path != "/rev" || patch[0].Value != float64(updated.Rev) {
			return 0, fmt.Errorf("missing revision guard")
		}
		for _, change := range patch {
			if change.Path != "/fields/System.State" {
				continue
			}
			if updated.Fields["System.WorkItemType"] == "Feature" && change.Value == "Committed" || id == 10 && FileExists(filepath.Join(dir, "deny-state")) {
				return 7, nil
			}
		}
		if id == 10 && FileExists(filepath.Join(dir, "fail-fallback")) {
			return 8, nil
		}
		for _, change := range patch {
			if key, ok := strings.CutPrefix(change.Path, "/fields/"); ok {
				if key == "System.AssignedTo" {
					if change.Value == "" {
						delete(updated.Fields, key)
					} else {
						updated.Fields[key] = map[string]any{"uniqueName": change.Value}
					}
				} else {
					updated.Fields[key] = change.Value
				}
			}
		}
		relations(&updated)
		updated.Rev++
		return save(updated)
	}
	return 0, fmt.Errorf("unexpected az call: %v", args)
}

type FakeAzureItem struct {
	ID        int            `json:"id"`
	Rev       int            `json:"rev"`
	Fields    map[string]any `json:"fields"`
	Relations []any          `json:"relations,omitempty"`
}

var fakeTagLiteral = regexp.MustCompile(`\[System.Tags\] CONTAINS '((?:''|[^'])*)'`)
