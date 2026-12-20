// Async team: the leader splits the request into tasks, the members that do
// not depend on each other work at the same time, each in its own goroutine,
// and the leader writes the answer from all their results.
//
// The leader plans in stages. The tasks of a stage run together; a later stage
// (write after research) receives what the earlier ones found. MaxConcurrency
// caps how many members run at once. Cancelling the run stops them all, a
// member that pauses for approval waits for the others of its stage, and a
// member that panics fails only its own task.
//
// Try it
//
//	go run ./cookbook/teams/async
//
// Requires: a local Ollama (OLLAMA_HOST, default http://localhost:11434) with
// OLLAMA_MODEL (default llama3.2:latest) pulled. Ollama answers requests at the
// same time up to OLLAMA_NUM_PARALLEL; above it they queue.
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
		models.WithClientParams(map[string]interface{}{"think": false}),
	)
	if err != nil {
		log.Fatal(err)
	}

	member := func(name, role string) *agent.Agent {
		a, err := agent.NewAgent(agent.AgentConfig{
			Context: ctx, Name: name, Role: role, Model: model,
			Instructions: "Do only your part of the work, in at most five short bullet points.",
		})
		if err != nil {
			log.Fatal(err)
		}
		return a
	}

	desk := team.NewTeam(team.TeamConfig{
		Context: ctx,
		Name:    "Editorial desk",
		Mode:    team.CoordinateMode,
		Model:   model,
		Members: []*agent.Agent{
			member("History researcher", "Finds the history and the key dates of a topic"),
			member("Tech researcher", "Finds how a technology works and where it is used"),
			member("Writer", "Writes a short article from the research of the team"),
		},
		// The researchers work at the same time; the writer, in a later stage,
		// gets what they found.
		Async:                true,
		MaxConcurrency:       4,
		ShowMembersResponses: true,
	})

	desk.PrintResponse("Write a short article about the Go programming language: its history and why teams use it. Research first, then write.", true, true)
}
