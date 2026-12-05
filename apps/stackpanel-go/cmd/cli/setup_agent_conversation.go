package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/darkmatter/stackpanel/stackpanel-go/internal/setupagent"
	"github.com/darkmatter/stackpanel/stackpanel-go/internal/tui"
)

func runAgentPhase(ctx context.Context, agent setupagent.Agent, request *setupagent.SetupRequest, phase setupagent.Phase, plan *setupagent.Plan, failure string, ui *tui.SetupUI, debug io.Writer, state *setupManifest) (*setupagent.Reply, error) {
	if state == nil {
		state = &setupManifest{}
	}
	if agent.ID == "pi" && state.Pi == nil {
		state.Pi = &setupagent.PiState{}
	}
	for round := 0; round < 8; round++ {
		if err := answerSetupQuestions(state, request, ui); err != nil {
			return nil, err
		}
		request.Conversation = state.Conversation
		reply, err := runSetupAgentReply(ctx, agent, phase, setupagent.RunRequest{
			Dir: request.Root, Env: freshSetupEnvironment(os.Environ()), ReadOnly: phase == setupagent.Inspection,
			Prompt: setupagent.BuildPrompt(*request, phase, plan, failure), Timeout: setupStageTimeout,
			Stdout: debug, Stderr: debug,
			PiState: state.Pi,
			SavePiState: func() error {
				if state.path != "" {
					return state.save()
				}
				return nil
			},
			OnEvent: func(event setupagent.Event) {
				switch event.Kind {
				case "warning":
					ui.Warning(event.Text)
				case "file":
					ui.FileChange(tui.SetupFileAction(event.Action), event.Path)
				default:
					ui.Activity(event.Text)
				}
			},
		}, state, ui)
		if err != nil {
			return nil, err
		}
		if reply.Status == "blocked" {
			return nil, fmt.Errorf("%s blocked: %s", agent.ID, reply.Summary)
		}
		if reply.Status != "needs_input" {
			if phase != setupagent.Inspection && reply.Status != "complete" {
				return nil, fmt.Errorf("%s must return complete", phase)
			}
			return reply, nil
		}
		state.Pending = reply.Questions
		if state.path != "" {
			if err := state.save(); err != nil {
				return nil, err
			}
		}
	}
	return nil, fmt.Errorf("%s exceeded eight question rounds", phase)
}

func answerSetupQuestions(state *setupManifest, request *setupagent.SetupRequest, ui *tui.SetupUI) error {
	for len(state.Pending) > 0 {
		question := state.Pending[0]
		answered := false
		for _, answer := range request.Answers {
			if answer.ID == question.ID {
				answered = true
				break
			}
		}
		if !answered {
			values, err := ui.Ask(question.Prompt, question.Kind, question.Options, question.Default, question.Required)
			if err != nil {
				return err
			}
			if err := setupagent.ValidateAnswer(question, values, true); err != nil {
				return err
			}
			answer := setupagent.Answer{ID: question.ID, Values: values}
			request.Answers = append(request.Answers, answer)
			state.Conversation = append(state.Conversation, setupagent.Exchange{Question: question, Answer: answer})
		}
		state.Pending = state.Pending[1:]
		if state.path != "" {
			if err := state.save(); err != nil {
				return err
			}
		}
	}
	return nil
}

func renderSetupPlan(plan *setupagent.Plan, opts setupFlags) string {
	var s strings.Builder
	fmt.Fprintf(&s, "%s\n", plan.Summary)
	if len(plan.Expectations.Files) > 0 {
		fmt.Fprintf(&s, "\nFiles · %d\n", len(plan.Expectations.Files))
		for _, file := range plan.Expectations.Files {
			fmt.Fprintf(&s, "  %s\n", file)
		}
	}
	if len(plan.Expectations.Config) > 0 {
		s.WriteString("\nConfiguration\n")
		for _, c := range plan.Expectations.Config {
			value, _ := json.Marshal(c.Equals)
			description := " = " + string(value)
			if len(c.Equals) == 0 && c.Exists != nil {
				if *c.Exists {
					description = " must exist"
				} else {
					description = " must be absent"
				}
			}
			fmt.Fprintf(&s, "  %s%s\n", strings.Join(c.Path, "."), description)
		}
	}
	if len(plan.Prepare) > 0 {
		s.WriteString("\nHost preparation · runs on this machine before doctor\n")
		for _, c := range plan.Prepare {
			fmt.Fprintf(&s, "  %s · %s\n    %s\n", c.ID, c.Dir, setupCommandLabel(c.Argv))
		}
	}
	if len(plan.Expectations.Commands) > 0 {
		s.WriteString("\nBuild & test\n")
		for _, c := range plan.Expectations.Commands {
			fmt.Fprintf(&s, "  %s · %s\n    %s\n", c.ID, c.Dir, setupCommandLabel(c.Argv))
		}
	}
	if plan.Profile != nil && !plan.Profile.IsEmpty() {
		s.WriteString("\nDetected profile\n")
		for _, row := range []struct {
			label  string
			values []string
		}{
			{"Languages", plan.Profile.Languages},
			{"Frameworks", plan.Profile.Frameworks},
			{"Tools", plan.Profile.Tools},
			{"Services", plan.Profile.Services},
			{"Deployment", plan.Profile.Deployment},
		} {
			if len(row.values) > 0 {
				fmt.Fprintf(&s, "  %s: %s\n", row.label, strings.Join(row.values, ", "))
			}
		}
	}
	if len(plan.Recommendations) > 0 {
		s.WriteString("\nMatched modules & addons\n")
		for _, rec := range plan.Recommendations {
			fmt.Fprintf(&s, "  %s (%s) · %s\n", rec.ID, rec.Kind, strings.Join(rec.Reasons, ", "))
		}
	}
	if len(plan.Services) > 0 {
		s.WriteString("\nServices\n")
		for _, service := range plan.Services {
			fmt.Fprintf(&s, "  %s\n", service)
		}
	}
	s.WriteString("\nVerification\n  nix develop verifies the agreed repository setup.\n")
	for _, id := range plan.Expectations.RequiredChecks {
		fmt.Fprintf(&s, "  Required check: %s\n", id)
	}
	switch {
	case opts.noRuntime:
		s.WriteString("  Runtime and Studio checks are skipped (--no-runtime).\n")
	case opts.noBrowser:
		s.WriteString("  Start the local agent and verify runtime.\n  Studio check is skipped (--no-browser).\n")
	default:
		s.WriteString("  Start the local agent, connect Studio, and verify runtime.\n")
	}
	return s.String()
}

// Quote arguments containing whitespace so the review preserves argv boundaries.
func setupCommandLabel(argv []string) string {
	parts := make([]string, len(argv))
	for i, arg := range argv {
		if strings.ContainsAny(arg, " \t\n\"'\\") {
			quoted, _ := json.Marshal(arg)
			parts[i] = string(quoted)
		} else {
			parts[i] = arg
		}
	}
	return strings.Join(parts, " ")
}
