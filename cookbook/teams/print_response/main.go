// Team.PrintResponse shows a team run in the terminal, in colored panels: the
// message, the answer of each member (ShowMembersResponses), the leader's
// thinking and its final answer, streamed while it is written.
//
// A long answer streams in place: while it is written the panel shows the last
// lines that fit on the screen, and the whole answer is printed when it ends.
//
// Try it
//
//	go run ./cookbook/teams/print_response
//
// Requires: a local Ollama (OLLAMA_HOST, default http://localhost:11434) with
// OLLAMA_MODEL (default llama3.2:latest) pulled. Thinking is off so a small
// thinking model, such as qwen3.5:4b, spends its tokens on the answer; set
// OLLAMA_THINK=true to see its reasoning in a Thinking panel.
package main

import (
	"context"
	"log"
	"os"

	"github.com/devalexandre/agno-golang/agno/agent"
	"github.com/devalexandre/agno-golang/agno/models"
	"github.com/devalexandre/agno-golang/agno/models/ollama"
	"github.com/devalexandre/agno-golang/agno/team"
)

func env(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

func main() {
	ctx := context.Background()
	model, err := ollama.NewOllamaChat(
		models.WithID(env("OLLAMA_MODEL", "llama3.2:latest")),
		models.WithBaseURL(env("OLLAMA_HOST", "http://localhost:11434")),
		models.WithClientParams(map[string]interface{}{"think": os.Getenv("OLLAMA_THINK") == "true"}),
	)
	if err != nil {
		log.Fatal(err)
	}

	member := func(name, role string) *agent.Agent {
		a, err := agent.NewAgent(agent.AgentConfig{
			Context: ctx, Name: name, Role: role, Model: model,
			Instructions: "Answer in at most three short sentences.",
		})
		if err != nil {
			log.Fatal(err)
		}
		return a
	}

	travel := team.NewTeam(team.TeamConfig{
		Context: ctx,
		Name:    "Travel desk",
		Mode:    team.CoordinateMode,
		Model:   model,
		Members: []*agent.Agent{
			member("Planner", "Plans day-by-day itineraries"),
			member("Budget", "Estimates the costs of a trip"),
		},
		ShowMembersResponses: true,
	})

	travel.PrintResponse("Plan a three-day trip to Lisbon in spring, with an estimated budget. Use a markdown table for the days.", true, true)
}
