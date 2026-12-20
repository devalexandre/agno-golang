// Route mode: the leader picks the member that answers each request. Set
// OPENAI_API_KEY to run it.
package main

import (
	"context"
	"fmt"
	"log"
	"os"

	"github.com/devalexandre/agno-golang/agno/agent"
	"github.com/devalexandre/agno-golang/agno/models"
	"github.com/devalexandre/agno-golang/agno/models/openai/chat"
	"github.com/devalexandre/agno-golang/agno/team"
)

func main() {
	ctx := context.Background()
	model, err := chat.NewOpenAIChat(
		models.WithID("gpt-4o-mini"),
		models.WithAPIKey(os.Getenv("OPENAI_API_KEY")),
	)
	if err != nil {
		log.Fatal(err)
	}

	newAgent := func(name, role, description string) *agent.Agent {
		a, err := agent.NewAgent(agent.AgentConfig{
			Context: ctx, Name: name, Role: role, Description: description, Model: model,
			Instructions: "Start your answer with your name: " + name,
		})
		if err != nil {
			log.Fatal(err)
		}
		return a
	}

	// The leader decides from the name, the role and the description.
	desk := team.NewTeam(team.TeamConfig{
		Context: ctx,
		Name:    "desk",
		Mode:    team.RouteMode,
		Model:   model,
		Members: []*agent.Agent{
			newAgent("Billing", "Billing specialist", "Handles invoices, refunds and payments"),
			newAgent("Tech Support", "Support engineer", "Solves technical problems with the product"),
		},
	})

	for _, question := range []string{
		"I was charged twice this month.",
		"The app crashes when I open it.",
	} {
		resp, err := desk.Run(question)
		if err != nil {
			log.Fatal(err)
		}
		fmt.Printf("> %s\n%s\n\n", question, resp.TextContent)
	}
}
