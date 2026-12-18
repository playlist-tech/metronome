package climcp_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jystringfellow/metronome/internal/clitest/clienv"
	"github.com/jystringfellow/metronome/internal/flow"
)

func TestMCPItemWriteAuthorization(t *testing.T) {
	for _, scenario := range []struct{ tool, actor, route, body string }{
		{"finish_release", "outsider", "release-done", `{"expected_wait":{"kind":"unclaimed"}}`},
		{"finish_release", "approver", "release-done", `{"expected_wait":{"kind":"verify","flag_id":"F1"}}`},
		{"assign_runner", "outsider", "assign", `{"runner":"new"}`},
		{"unassign_runner", "outsider", "unassign", `{}`},
	} {
		t.Run(scenario.tool+"/"+scenario.actor, func(t *testing.T) {
			env, engine := clienv.NewWriteEnv(t)
			ctx := t.Context()
			check := func(result flow.Result, err error) { t.Helper(); clienv.MustWrite(t, result, err) }
			args := map[string]any{"item_id": "I1"}
			body := scenario.body
			if scenario.tool == "finish_release" {
				clienv.SeedReleaseWithApprover(env, "approver")
				if scenario.actor == "approver" {
					check(engine.ClaimRelease(ctx, "releaser", "", flow.ReleaseClaimRequest{Item: "I1", Runner: "deploy"}))
					check(engine.ReportRelease(ctx, "releaser", "", "R2", flow.ReleaseReport{Outcome: "released", Summary: "Verified", Evidence: "https://example.com/releases/42"}))
					engine.View(func(s *flow.State) {
						item := s.Items["I1"]
						if item.Approver != scenario.actor || item.ReleaseSignoff == "" {
							t.Fatal(item)
						}
						body = fmt.Sprintf(`{"expected_wait":{"kind":"verify","flag_id":%q}}`, item.ReleaseSignoff)
					})
				}
			} else {
				check(engine.SyncBacklog(ctx, "pat", "", "", []flow.BacklogItem{{Ref: "ACME-1", Title: "Export", Owner: "pat"}}))
				if scenario.tool == "assign_runner" {
					args["runner"] = "new"
				} else {
					check(engine.Assign(ctx, "pat", "", "I1", "old"))
				}
			}
			before := engine.LastSeq()
			clienv.RunItemWrite(t, env, "2025-11-25", clienv.ItemWriteTest{Tool: scenario.tool, Args: args, Actor: scenario.actor,
				Path: "/v1/items/I1/" + scenario.route, Body: body, Forbidden: true})
			if engine.LastSeq() != before {
				t.Fatal("forbidden write appended events")
			}
		})
	}
}

func TestMCPItemOwnerConfirmation(t *testing.T) {
	for _, variant := range []string{"success", "pending proposal", "former owner", "same owner", "decline", "cancel"} {
		t.Run(variant, func(t *testing.T) {
			env, engine := clienv.NewWriteEnv(t)
			ctx := t.Context()
			clienv.ApprovedItem(env, flow.BacklogItem{Ref: "ACME-1", Title: "Export", Owner: "pat"}, []flow.SliceSpec{{Title: "API", Repo: "acme/app"}})
			item := flow.Subject{Kind: flow.SubjectItem, ID: "I1"}
			slice := flow.Subject{Kind: flow.SubjectSlice, ID: "I1.1"}
			check := func(result flow.Result, err error) { t.Helper(); clienv.MustWrite(t, result, err) }
			check(raiseItemAsk(ctx, engine, item, "Item question?", "pat"))
			check(raiseItemAsk(ctx, engine, slice, "Slice question?", "pat"))
			check(raiseItemAsk(ctx, engine, slice, "Excluded question?", "lee"))
			var proposalID string
			if variant == "pending proposal" {
				var flagID string
				for _, ask := range env.Board().Flags {
					if ask.Question == "Item question?" {
						flagID = ask.ID
						break
					}
				}
				result, err := engine.ProposeAction(flow.WithAuth(ctx, "https://login.example.com", "bot-id"), "bot", "", flow.ProposalRequest{
					Kind: flow.ProposalAnswer, FlagID: flagID, Args: json.RawMessage(`{"answer":"Use JSON"}`),
				})
				check(result, err)
				proposalID = result.ProposalID
				if proposalID == "" {
					t.Fatal("missing pending proposal ID")
				}
			}
			before := engine.LastSeq()
			test := clienv.ItemWriteTest{Tool: "change_owner", Args: map[string]any{"item_id": "I1", "owner": "sam"},
				Shown:  []string{`"Export" (I1, executing)`, "Current owner: pat", "New owner: sam", "on item I1", "on slice I1.1", "Item question?", "Slice question?", "close as stale"},
				Hidden: []string{"Excluded question?"}}
			switch variant {
			case "same owner":
				test.NoForm, test.Args["owner"] = true, "pat"
			case "decline", "cancel":
				test.Action = variant
			default:
				test.Path, test.Body = "/v1/items/I1/owner", `{"owner":"sam","expected_owner":"pat"}`
				test.Status = "owner_changed"
				if variant == "former owner" {
					test.Conflict = true
					test.BeforePost = func() error {
						_, err := engine.SetOwner(ctx, "operator", "competing-owner", "I1", "lee")
						return err
					}
				}
			}
			result := clienv.RunItemWrite(t, env, "", test)
			if proposalID != "" {
				output := result.StructuredContent.(map[string]any)
				if _, exists := output["proposal_id"]; exists {
					t.Fatalf("owner change returned a proposal ID: %+v", output)
				}
				engine.View(func(state *flow.State) {
					if proposal := state.Proposal(proposalID); proposal == nil || proposal.Status != "stale" {
						t.Errorf("owner change did not close proposal as stale: %+v", proposal)
					}
				})
			}
			owner := map[string]string{"success": "sam", "pending proposal": "sam", "former owner": "lee"}[variant]
			if owner == "" {
				owner = "pat"
				assertItemEventsAbsent(t, engine, before, flow.EvItemOwnerChanged, flow.EvActionClosed)
			}
			board := env.Board()
			if board.Items[0].Owner != owner {
				t.Fatal(board.Items[0].Owner)
			}
			for _, ask := range board.Flags {
				if strings.Contains(ask.Question, "question?") && !strings.Contains(ask.Question, "Excluded") && ask.Owner != owner {
					t.Fatal(ask)
				}
			}
			if variant == "former owner" {
				changes := engine.EventsAfter(before, 0)
				if len(changes) != 1 || changes[0].Actor != "operator" || changes[0].Type != flow.EvItemOwnerChanged {
					t.Fatal(changes)
				}
			}
		})
	}
}

func TestMCPItemOwnerConfirmationKeepsHandAmendAsk(t *testing.T) {
	env := clienv.MCPDecisionPlan(t)
	env.OK("pat", "plan", "approve", "I1")
	env.OK("pat", "owner", "I1", "sam")
	revision := strconv.FormatInt(env.Board().Items[0].DecisionRevision, 10)
	env.OK("sam", "plan", "decide", "I1", "--revision", revision, "--decide", "2=JSON")
	env.OK("sam", "next", "--stage", "plan", "--runner", "laptop", "--item", "I1")
	patch := env.File("patch.json", []flow.SliceSpec{{Replaces: 1, Title: "Export JSON", Repo: "acme/app"}})
	env.OK("sam", "plan", "propose", "I1", "--run", "R1", "--slices", patch)
	env.OK("sam", "plan", "propose", "I1", "--approver", "pat", "--slices", patch)
	env.OK("sam", "owner", "I1", "pat")
	clienv.RunItemWrite(t, env, "", clienv.ItemWriteTest{
		Tool: "change_owner", Args: map[string]any{"item_id": "I1", "owner": "lee"},
		Shown: []string{"Open asks that will move:\nNone visible"}, Hidden: []string{"Approve the amend"},
		Path: "/v1/items/I1/owner", Body: `{"owner":"lee","expected_owner":"pat"}`, Status: "owner_changed",
	})
}

func raiseItemAsk(ctx context.Context, engine *flow.Engine, subject flow.Subject, question, owner string) (flow.Result, error) {
	return engine.RaiseFlag(ctx, "planner", "", subject, flow.AskAnswer, question, owner)
}

func assertItemEventsAbsent(t *testing.T, engine *flow.Engine, after int64, types ...string) {
	t.Helper()
	for _, event := range engine.EventsAfter(after, 0) {
		if slices.Contains(types, event.Type) {
			t.Fatalf("unexpected %s: %s", event.Type, event.Data)
		}
	}
}

func TestMCPFinishReleaseConfirmation(t *testing.T) {
	for _, variant := range []string{"run", "verify", "unclaimed", "claimed during form", "verify replaced", "not releasing", "decline", "cancel"} {
		t.Run(variant, func(t *testing.T) {
			env, engine := clienv.NewWriteEnv(t)
			ctx := t.Context()
			check := func(result flow.Result, err error) { t.Helper(); clienv.MustWrite(t, result, err) }
			claim := func() error {
				_, err := engine.ClaimRelease(ctx, "releaser", "", flow.ReleaseClaimRequest{Item: "I1", Runner: "deploy"})
				return err
			}
			test := clienv.ItemWriteTest{Tool: "finish_release", Args: map[string]any{"item_id": "I1"}}
			if variant == "not releasing" {
				check(engine.SyncBacklog(ctx, "pat", "", "", []flow.BacklogItem{{Ref: "ACME-1", Title: "Export", Owner: "pat"}}))
				test.NoForm, test.Conflict = true, true
			} else {
				clienv.SeedRelease(env)
				switch variant {
				case "run", "verify", "verify replaced":
					if err := claim(); err != nil {
						t.Fatal(err)
					}
					if variant == "run" {
						check(raiseItemAsk(ctx, engine, flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, "Extra question?", "pat"))
					} else {
						check(engine.ReportRelease(ctx, "releaser", "", "R2", flow.ReleaseReport{Outcome: "released", Summary: "Verified", Evidence: "https://example.com/releases/42"}))
					}
				}
				wait := env.Board().Items[0].ReleaseWait
				test.Shown = []string{`"Export" (I1, releasing)`, "closed as superseded"}
				if variant == "verify" || variant == "verify replaced" {
					test.Shown = append(test.Shown, "Verify ask "+wait.FlagID+" waiting on pat", `Outcome: "released"`, `Summary: "Verified"`, `Evidence: "https://example.com/releases/42"`)
				} else {
					test.Hidden = []string{"Outcome:", "Summary:", "Evidence:"}
					if variant == "run" {
						test.Shown = append(test.Shown, "Release run R2 by deploy")
					} else {
						test.Shown = append(test.Shown, "No release runner is dispatching")
					}
				}
				switch variant {
				case "claimed during form":
					test.Form, test.Conflict = claim, true
				case "verify replaced":
					test.Conflict = true
					test.Form = func() error {
						if _, err := engine.RaiseFlag(ctx, "releaser", "", flow.Subject{Kind: flow.SubjectItem, ID: "I1"}, flow.AskVerify, "Verify replacement report", "pat"); err != nil {
							return err
						}
						engine.View(func(state *flow.State) {
							state.Flags[wait.FlagID].Closed = true
							for _, flag := range state.Inbox("pat") {
								if flag.Question == "Verify replacement report" {
									state.Items["I1"].ReleaseSignoff = flag.ID
								}
							}
						})
						return nil
					}
				case "decline", "cancel":
					test.Action = variant
				default:
					body, err := json.Marshal(wait.Ref())
					if err != nil {
						t.Fatal(err)
					}
					test.Path, test.Body, test.Status = "/v1/items/I1/release-done", `{"expected_wait":`+string(body)+`}`, "released"
				}
			}
			before := engine.LastSeq()
			clienv.RunItemWrite(t, env, "", test)
			if test.Path == "" {
				assertItemEventsAbsent(t, engine, before, flow.EvReleaseDone, flow.EvRunClosed, flow.EvFlagResolved)
			} else if item := env.Board().Items[0]; item.Status != flow.ItemDone {
				t.Fatal(item)
			} else if variant == "run" {
				var types []string
				for _, event := range engine.EventsAfter(before, 0) {
					types = append(types, event.Type)
				}
				if !slices.Equal(types, []string{flow.EvRunClosed, flow.EvFlagResolved, flow.EvReleaseDone}) {
					t.Fatal(types)
				}
			}
		})
	}
}

func TestMCPAssignmentConfirmation(t *testing.T) {
	for _, tool := range []string{"assign_runner", "unassign_runner"} {
		for _, variant := range []string{"success", "noop", "stale", "decline", "cancel"} {
			t.Run(tool+"/"+variant, func(t *testing.T) {
				env, engine := clienv.NewWriteEnv(t)
				ctx := t.Context()
				check := func(result flow.Result, err error) { t.Helper(); clienv.MustWrite(t, result, err) }
				check(engine.SyncBacklog(ctx, "pat", "", "", []flow.BacklogItem{{Ref: "ACME-1", Title: "Export", Owner: "pat"}}))
				test := clienv.ItemWriteTest{Tool: tool, Args: map[string]any{"item_id": "I1"}, Shown: []string{`"Export" (I1, ready)`}}
				current := "Current runner: none"
				if tool == "assign_runner" {
					check(engine.Assign(ctx, "pat", "", "I1", "old"))
					current = "Current runner: old (assigned by pat)"
					runner := "new"
					if variant == "noop" {
						runner = "old"
					}
					test.Args["runner"] = runner
					test.Shown = append(test.Shown, "New runner: "+runner)
					test.Path, test.Body = "/v1/items/I1/assign", fmt.Sprintf(`{"runner":%q}`, runner)
				} else {
					if variant != "noop" {
						check(engine.Assign(ctx, "pat", "", "I1", "old"))
						current = "Current runner: old (assigned by pat)"
					}
					test.Shown = append(test.Shown, "New runner: none")
					test.Path, test.Body = "/v1/items/I1/unassign", `{}`
				}
				test.Shown = append(test.Shown, current)
				before := engine.LastSeq()
				after := make(chan int64, 1)
				switch variant {
				case "success":
					test.Status = map[string]string{"assign_runner": "assigned", "unassign_runner": "unassigned"}[tool]
				case "decline", "cancel":
					test.Path, test.Action = "", variant
				case "stale":
					test.Path, test.Conflict = "", true
					test.Form = func() error {
						var err error
						if tool == "assign_runner" {
							_, err = engine.Assign(ctx, "operator", "", "I1", "old")
						} else {
							_, err = engine.StartPlan(ctx, "pat", "", "", "I1")
						}
						after <- engine.LastSeq()
						return err
					}
				}
				clienv.RunItemWrite(t, env, "2025-11-25", test)
				if variant == "stale" {
					before = <-after
				}
				if variant != "success" {
					assertItemEventsAbsent(t, engine, before, flow.EvItemAssigned, flow.EvItemUnassigned)
				}
			})
		}
	}
}

func TestMCPAskQuestionConfirmation(t *testing.T) {
	for _, variant := range []string{"decide", "answer", "approve", "verify", "decline", "cancel", "planning run", "running slice", "missing subject", "both subjects", "unknown item", "unknown slice", "invalid type"} {
		t.Run(variant, func(t *testing.T) {
			env, engine := clienv.NewWriteEnv(t)
			ctx := t.Context()
			check := func(result flow.Result, err error) { t.Helper(); clienv.MustWrite(t, result, err) }
			entry := flow.BacklogItem{Ref: "ACME-1", Title: "Export", Owner: "pat"}
			if variant == "planning run" {
				check(engine.SyncBacklog(ctx, "pat", "", "", []flow.BacklogItem{entry}))
				check(engine.ClaimPlan(ctx, "planner", "", "laptop", "", "I1"))
			} else {
				clienv.ApprovedItem(env, entry, []flow.SliceSpec{{Title: "API", Repo: "acme/app"}})
				if variant == "running slice" {
					check(engine.Claim(ctx, "builder", "", "laptop", "", "I1.1"))
				}
			}
			ask := flow.AskType(variant)
			if !ask.Valid() {
				ask = flow.AskAnswer
			}
			kind, id, owner := "item", "I1", "pat"
			test := clienv.ItemWriteTest{Tool: "ask_question", Args: map[string]any{"type": string(ask), "question": "Draft?"}}
			if variant == "running slice" || variant == "verify" || variant == "unknown slice" {
				kind, id, owner = "slice", "I1.1", "sam"
				test.Args["owner"] = owner
			}
			test.Args[kind+"_id"] = id
			test.Shown = []string{id, "Owner: " + owner, "Type: " + string(ask)}
			test.Path, test.Body = "/v1/flags", fmt.Sprintf(`{"subject":{"kind":%q,"id":%q},"ask":%q,"question":"Edited?","owner":%q}`, kind, id, ask, owner)
			switch variant {
			case "planning run", "running slice":
				test.Conflict = true
			case "decline", "cancel":
				test.Path, test.Action = "", variant
			case "missing subject", "both subjects", "unknown item", "unknown slice", "invalid type":
				test.Path, test.NoForm = "", true
				switch variant {
				case "missing subject":
					test.Args["item_id"] = " "
				case "both subjects":
					test.Args["slice_id"] = "I1.1"
				case "invalid type":
					test.Args["type"] = "review"
				default:
					test.Args[kind+"_id"] = "X99"
				}
			default:
				test.Status = "asked"
			}
			before := engine.LastSeq()
			result := clienv.RunItemWrite(t, env, "", test)
			if test.Status == "" {
				assertItemEventsAbsent(t, engine, before, flow.EvFlagRaised, flow.EvRunClosed)
				return
			}
			for _, event := range engine.EventsAfter(before, 0) {
				if event.Type == flow.EvFlagRaised {
					var raised struct {
						FlagID string `json:"flag_id"`
					}
					if err := json.Unmarshal(event.Data, &raised); err != nil || raised.FlagID == "" || raised.FlagID != result.StructuredContent.(map[string]any)["ask_id"] {
						t.Fatal(raised, result, err)
					}
					return
				}
			}
			t.Fatal("missing flag_raised")
		})
	}
}

func TestMCPRecordDeployConfirmation(t *testing.T) {
	for _, variant := range []string{"deploying", "not deploying", "decline"} {
		t.Run(variant, func(t *testing.T) {
			env, engine := clienv.NewWriteEnv(t)
			ctx := t.Context()
			check := func(result flow.Result, err error) { t.Helper(); clienv.MustWrite(t, result, err) }
			check(engine.SetReleaseSettings(ctx, "operator", "", flow.DefaultWorkstream, flow.PartialReleaseSettings{Deploy: new(true)}))
			test := clienv.ItemWriteTest{Tool: "record_deploy", Args: map[string]any{"item_id": "I1", "link": "https://example.com/deploys/7", "note": "ran the deploy script"}}
			switch variant {
			case "not deploying":
				check(engine.SyncBacklog(ctx, "pat", "", "", []flow.BacklogItem{{Ref: "ACME-1", Title: "Export", Owner: "pat"}}))
				test.NoForm, test.Conflict = true, true
			case "decline":
				clienv.SeedRelease(env)
				test.Action = variant
				test.Shown = []string{`Record that "Export" (I1, deploying) is deployed?`}
			default:
				clienv.SeedRelease(env)
				test.Shown = []string{`Record that "Export" (I1, deploying) is deployed?`, "cannot be undone", `Deploy status: queued:`, `Link: "https://example.com/deploys/7"`, `Note: "ran the deploy script"`}
				test.Path, test.Body, test.Status = "/v1/items/I1/deploy-done", `{"link":"https://example.com/deploys/7","note":"ran the deploy script"}`, "deployed"
			}
			clienv.RunItemWrite(t, env, "", test)
			want := flow.ItemDeploying
			if variant == "deploying" {
				want = flow.ItemDone
			} else if variant == "not deploying" {
				want = flow.ItemReady
			}
			if got := env.Board().Items[0].Status; got != want {
				t.Fatalf("item status = %s, want %s", got, want)
			}
		})
	}
}
