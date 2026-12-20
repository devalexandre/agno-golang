// Shows the input of a team and of a workflow as AgentOS stores it: without the
// data that the guardrails of their agents would hide. No model is called.
package main

import (
	"context"
	"fmt"
	"log"
	"strings"

	"github.com/devalexandre/agno-golang/agno/agent"
	"github.com/devalexandre/agno-golang/agno/guardrails"
	"github.com/devalexandre/agno-golang/agno/models"
	"github.com/devalexandre/agno-golang/agno/team"
	v2 "github.com/devalexandre/agno-golang/agno/workflow/v2"
)

// unusedModel satisfies the configuration; this example never runs the agents.
type unusedModel struct{ models.AgnoModelInterface }

// codenameGuardrail hides a project name. Implementing guardrails.Redactor is
// what makes a custom guardrail count when the input is stored.
type codenameGuardrail struct{}

func (codenameGuardrail) GetName() string        { return "CodenameGuardrail" }
func (codenameGuardrail) GetDescription() string { return "Hides the project codename" }

func (g codenameGuardrail) Check(context.Context, interface{}) error { return nil }

func (g codenameGuardrail) CheckInput(_ context.Context, in *guardrails.Input) error {
	in.SetText(g.Redact(in.Content))
	return nil
}

func (codenameGuardrail) Redact(text string) string {
	return strings.ReplaceAll(text, "Bluebird", "[PROJECT]")
}

func newAgent(name string, gs ...agent.Guardrail) *agent.Agent {
	a, err := agent.NewAgent(agent.AgentConfig{
		Context: context.Background(), Name: name, Model: unusedModel{}, InputGuardrails: gs,
	})
	if err != nil {
		log.Fatal(err)
	}
	return a
}

func main() {
	support := newAgent("support", guardrails.NewPIIDetectionGuardrail(guardrails.WithPIIMode(guardrails.PIIModeRedact)))
	planner := newAgent("planner", codenameGuardrail{})
	const message = "john@example.com asked about Bluebird"

	t := team.NewTeam(team.TeamConfig{
		Context: context.Background(), Name: "desk", Model: unusedModel{},
		Members: []*agent.Agent{support, planner},
	})
	fmt.Println("team:    ", t.RedactInput(message))

	step, err := v2.NewStep(v2.WithName("answer"), v2.WithAgent(support))
	if err != nil {
		log.Fatal(err)
	}
	w := v2.NewWorkflow(v2.WithWorkflowName("desk"), v2.WithWorkflowSteps([]*v2.Step{step}))
	fmt.Println("workflow:", w.RedactInput(message))
}
