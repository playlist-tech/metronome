package flow

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// The advisor fixtures are the contract an external adapter is validated against without a running server, so they
// are decoded strictly: a field the Go type does not know, or a field the type always writes that the fixture lacks,
// fails the test.

var rawMessageType = reflect.TypeFor[json.RawMessage]()

// strictProblems walks raw against typ and reports every unknown key, every missing required key (one the type
// writes without omitempty or omitzero) and every value of the wrong kind.
func strictProblems(where string, raw json.RawMessage, typ reflect.Type) []string {
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	switch {
	case typ == rawMessageType:
		return nil
	case typ == reflect.TypeFor[time.Time]():
		var at time.Time
		if err := json.Unmarshal(raw, &at); err != nil {
			return []string{fmt.Sprintf("%s: %v", where, err)}
		}
		return nil
	case typ.Kind() == reflect.Struct:
		var object map[string]json.RawMessage
		if err := json.Unmarshal(raw, &object); err != nil || object == nil {
			return []string{fmt.Sprintf("%s: want an object, got %.40s", where, raw)}
		}
		var problems []string
		known := map[string]bool{}
		for _, field := range reflect.VisibleFields(typ) {
			name, options, _ := strings.Cut(field.Tag.Get("json"), ",")
			if !field.IsExported() || name == "-" || name == "" {
				continue
			}
			known[name] = true
			value, present := object[name]
			if !present {
				if !strings.Contains(options, "omitempty") && !strings.Contains(options, "omitzero") {
					problems = append(problems, fmt.Sprintf("%s: missing required field %q", where, name))
				}
				continue
			}
			problems = append(problems, strictProblems(where+"."+name, value, field.Type)...)
		}
		for name := range object {
			if !known[name] {
				problems = append(problems, fmt.Sprintf("%s: unknown field %q", where, name))
			}
		}
		return problems
	case typ.Kind() == reflect.Slice:
		var elements []json.RawMessage
		if err := json.Unmarshal(raw, &elements); err != nil || elements == nil {
			return []string{fmt.Sprintf("%s: want an array, got %.40s", where, raw)}
		}
		var problems []string
		for i, element := range elements {
			problems = append(problems, strictProblems(fmt.Sprintf("%s[%d]", where, i), element, typ.Elem())...)
		}
		return problems
	}
	if err := json.Unmarshal(raw, reflect.New(typ).Interface()); err != nil {
		return []string{fmt.Sprintf("%s: %v", where, err)}
	}
	return nil
}

// advisorPartTypes is the Go type each data part's `data` decodes into; a part whose id is not here carries text.
var advisorPartTypes = map[string]reflect.Type{
	"item":                reflect.TypeFor[advisorItemPart](),
	"criteria":            reflect.TypeFor[[]string](),
	"slice":               reflect.TypeFor[advisorSlicePart](),
	AdvisorPartProposal:   reflect.TypeFor[[]advisorProposalSlice](),
	AdvisorPartAmendment:  reflect.TypeFor[advisorAmendment](),
	"send_backs":          reflect.TypeFor[[]advisorSendBack](),
	AdvisorPartWait:       reflect.TypeFor[advisorWait](),
	AdvisorPartSliceWait:  reflect.TypeFor[advisorWait](),
	AdvisorPartPlan:       reflect.TypeFor[advisorPlan](),
	AdvisorPartTierPolicy: reflect.TypeFor[advisorTierPolicy](),
	AdvisorPartRefinement: reflect.TypeFor[advisorRefinement](),
	AdvisorPartAnswered:   reflect.TypeFor[[]advisorAnswered](),
	AdvisorPartRules:      reflect.TypeFor[[]advisorRule](),
}

func fixtureBytes(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "advisor", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func batchProblems(raw []byte) []string {
	problems := strictProblems("batch", raw, reflect.TypeFor[AdvisorBatch]())
	var batch struct {
		Asks []struct {
			FlagID  string `json:"flag_id"`
			Context []struct {
				ID      string          `json:"id"`
				Text    string          `json:"text"`
				Data    json.RawMessage `json:"data"`
				Missing bool            `json:"missing"`
			} `json:"context"`
		} `json:"asks"`
	}
	if err := json.Unmarshal(raw, &batch); err != nil {
		return append(problems, err.Error())
	}
	for _, ask := range batch.Asks {
		for _, part := range ask.Context {
			where := fmt.Sprintf("batch ask %s part %s", ask.FlagID, part.ID)
			switch {
			case part.Missing && (part.Text != "" || len(part.Data) > 0):
				problems = append(problems, where+": missing part carries content")
			case !part.Missing && part.Text == "" && len(part.Data) == 0:
				problems = append(problems, where+": part has no content and is not missing")
			case len(part.Data) > 0:
				typ, ok := advisorPartTypes[part.ID]
				if !ok {
					problems = append(problems, where+": text part carries data")
					continue
				}
				problems = append(problems, strictProblems(where+" data", part.Data, typ)...)
			}
		}
	}
	return problems
}

func replyProblems(raw []byte) []string {
	return strictProblems("reply", raw, reflect.TypeFor[struct {
		Recommendations []AdvisorReply `json:"recommendations"`
	}]())
}

func TestAdvisorFixturesMatchTheGoTypes(t *testing.T) {
	if problems := batchProblems(fixtureBytes(t, "batch.json")); len(problems) > 0 {
		t.Fatalf("batch.json does not match the Go types:\n%s", strings.Join(problems, "\n"))
	}
	if problems := replyProblems(fixtureBytes(t, "reply.json")); len(problems) > 0 {
		t.Fatalf("reply.json does not match the Go types:\n%s", strings.Join(problems, "\n"))
	}
	// The same documents also decode with the standard strict decoder.
	var batch AdvisorBatch
	if err := decodeAdvisorFixture(fixtureBytes(t, "batch.json"), &batch); err != nil {
		t.Fatal(err)
	}
	var reply struct {
		Recommendations []AdvisorReply `json:"recommendations"`
	}
	if err := decodeAdvisorFixture(fixtureBytes(t, "reply.json"), &reply); err != nil {
		t.Fatal(err)
	}
	for i, rec := range reply.Recommendations {
		if err := rec.Check(); err != nil {
			t.Fatalf("reply %d: %v", i, err)
		}
	}
}

func decodeAdvisorFixture(raw []byte, into any) error {
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	return dec.Decode(into)
}

// The fixtures only pin what they contain, so they must hold a present example of every part, ref and reply kind.
func TestAdvisorFixturesPinEveryPresentShape(t *testing.T) {
	var batch AdvisorBatch
	if err := json.Unmarshal(fixtureBytes(t, "batch.json"), &batch); err != nil {
		t.Fatal(err)
	}
	present := map[string]bool{}
	for _, ask := range batch.Asks {
		for _, part := range ask.Context {
			if !part.Missing {
				present["part "+part.ID] = true
			}
			if part.Truncated {
				// A part cut to the byte limit carries its start as text only; a list capped to its entry limit
				// carries the entries kept as data only.
				switch {
				case part.Text != "" && len(part.Data) == 0:
					present["truncated"] = true
				case part.Text == "" && len(part.Data) != 0:
					present["truncated data"] = true
				default:
					t.Fatalf("a truncated part carries either its start as text or its kept entries as data: %+v", part)
				}
			}
		}
		if ask.Subject.Kind == SubjectSlice {
			present["slice subject"] = true
		}
		if ask.RelatedTruncated {
			present["related_truncated"] = true
		}
		for _, related := range ask.Related {
			present["related"] = true
			present["related "+related.Relation] = true
			if related.SliceID != "" {
				present["related sibling slice"] = true
			}
			if related.ItemID == "" && related.Ref != "" && related.Reason != "" {
				present["related unresolved"] = true
			}
		}
		if ask.ProposalKind != "" {
			present["proposal_kind "+ask.ProposalKind] = true
		}
		for _, ref := range ask.Refs {
			present["ref "+ref.Kind] = true
			if ref.Kind == "pull_request" && ref.State != "" && ref.Checks != "" {
				present["ref pull_request state and checks"] = true
			}
		}
		for _, part := range ask.Context {
			if part.ID == AdvisorPartRules && part.Missing {
				present["missing rules"] = true
			}
		}
		var kinds []string
		for _, part := range ask.Context {
			if part.ID == AdvisorPartProposal || part.ID == AdvisorPartAmendment {
				kinds = append(kinds, part.ID)
			}
		}
		if len(kinds) > 1 {
			t.Fatalf("ask %s carries both a proposal and an amendment part", ask.FlagID)
		}
	}
	for _, want := range []string{"part item", "part details", "part criteria", "part slice", "part proposal", "part amendment", "part send_backs",
		"part wait", "part slice_wait", "truncated", "slice subject", "related", "related unresolved", "proposal_kind plan", "proposal_kind amendment",
		"ref item", "ref pull_request", "ref deploy", "part plan", "part tier_policy", "part answered_asks", "part rules", "missing rules",
		"related depends_on", "related depended_on_by", "related sibling", "related sibling slice", "ref pull_request state and checks",
		"truncated data", "related_truncated"} {
		if !present[want] {
			t.Errorf("batch.json has no present %s", want)
		}
	}
	var reply struct {
		Recommendations []AdvisorReply `json:"recommendations"`
	}
	if err := json.Unmarshal(fixtureBytes(t, "reply.json"), &reply); err != nil {
		t.Fatal(err)
	}
	kinds := map[string]bool{}
	for _, rec := range reply.Recommendations {
		if !rec.Abstain && len(rec.MissingFacts) > 0 {
			kinds["missing_facts on a recommendation"] = true
		}
		if len(rec.Questions) > 0 && rec.Abstain {
			kinds["questions on an abstention"] = true
		}
		if len(rec.Questions) > 0 && !rec.Abstain {
			kinds["questions on a recommendation"] = true
		}
		for _, q := range rec.Questions {
			if q.Blocker != "" {
				kinds["question blocker"] = true
			}
		}
		switch {
		case rec.Abstain:
			kinds["abstain"] = true
		case rec.Answer != "":
			kinds["answer"] = true
		case rec.Choice != "":
			kinds["choice"] = true
		}
	}
	for _, want := range []string{"answer", "choice", "abstain", "missing_facts on a recommendation", "questions on a recommendation", "questions on an abstention",
		"question blocker"} {
		if !kinds[want] {
			t.Errorf("reply.json has no %s reply", want)
		}
	}
}

// The checker has to fail on what it is there to catch.
func TestAdvisorFixtureCheckerFailsOnDrift(t *testing.T) {
	mutate := func(raw []byte, edit func(doc map[string]any)) []byte {
		var doc map[string]any
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		edit(doc)
		out, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	first := func(doc map[string]any, key string) map[string]any {
		return doc[key].([]any)[0].(map[string]any)
	}
	for _, test := range []struct {
		name  string
		edit  func(doc map[string]any)
		check func([]byte) []string
		want  string
	}{
		{"unknown ask field", func(doc map[string]any) { first(doc, "asks")["urgency"] = "high" }, batchProblems, `unknown field "urgency"`},
		{"missing ask field", func(doc map[string]any) { delete(first(doc, "asks"), "token") }, batchProblems, `missing required field "token"`},
		{"missing limit", func(doc map[string]any) { delete(doc["limits"].(map[string]any), "deadline_seconds") }, batchProblems, `missing required field "deadline_seconds"`},
		{"unknown data field", func(doc map[string]any) {
			first(doc, "asks")["context"].([]any)[0].(map[string]any)["data"].(map[string]any)["owner"] = "pat"
		}, batchProblems, `unknown field "owner"`},
		{"unknown reply field", func(doc map[string]any) { first(doc, "recommendations")["score"] = 1 }, replyProblems, `unknown field "score"`},
		{"missing reply field", func(doc map[string]any) { delete(first(doc, "recommendations"), "reason") }, replyProblems, `missing required field "reason"`},
	} {
		t.Run(test.name, func(t *testing.T) {
			name := "batch.json"
			if strings.HasPrefix(test.name, "unknown reply") || strings.HasPrefix(test.name, "missing reply") {
				name = "reply.json"
			}
			problems := test.check(mutate(fixtureBytes(t, name), test.edit))
			if !slices.ContainsFunc(problems, func(p string) bool { return strings.Contains(p, test.want) }) {
				t.Fatalf("want a problem containing %q, got %v", test.want, problems)
			}
		})
	}
}

// A plan ask and an amend ask differ in a field of their own, the part id, and the token covers it, so the two never
// share a token on the strength of their label text.
func TestAdvisorAmendmentIsAPartOfItsOwnAndTheTokenCoversTheId(t *testing.T) {
	ask := AdvisorAsk{FlagID: "F1", Kind: "approve", Subject: Subject{Kind: SubjectItem, ID: "I1"}, ItemID: "I1", Choices: []AdvisorChoice{}, Related: []AdvisorRelated{}, Refs: []AdvisorRef{}}
	plan, amend := ask, ask
	plan.Context = []AdvisorPart{{ID: AdvisorPartProposal, Label: "Proposed plan", Data: json.RawMessage(`[]`)}}
	amend.Context = []AdvisorPart{{ID: AdvisorPartAmendment, Label: "Proposed plan", Data: json.RawMessage(`[]`)}}
	if AdvisorPartProposal == AdvisorPartAmendment || advisorToken(plan, nil) == advisorToken(amend, nil) {
		t.Fatal("a plan part and an amendment part with the same label and data share a token")
	}
}

// The related list's truncation marker is a field of the ask, so the token covers it.
func TestAdvisorTokenCoversTheRelatedTruncationMarker(t *testing.T) {
	ask := AdvisorAsk{FlagID: "F1", Kind: "answer", Subject: Subject{Kind: SubjectItem, ID: "I1"}, ItemID: "I1", Choices: []AdvisorChoice{}, Related: []AdvisorRelated{}, Refs: []AdvisorRef{}}
	cut := ask
	cut.RelatedTruncated = true
	if advisorToken(ask, nil) == advisorToken(cut, nil) {
		t.Fatal("marking the related list truncated left the token unchanged")
	}
}
