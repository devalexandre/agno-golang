// Team.Stream returns a Go iterator over what happens in a team run: each
// member starting and ending its task, the answer as it is written, and the
// end of the run. range over it like any sequence; leaving the loop cancels the
// run and its members.
//
// Try it
//
//	go run ./cookbook/teams/stream_events
//
// Requires: a local Ollama (OLLAMA_HOST, default http://localhost:11434) with
// OLLAMA_MODEL (default llama3.2:latest) pulled.
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"time"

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
			Instructions: "Do only your part, in at most three bullet points.",
		})
		if err != nil {
			log.Fatal(err)
		}
		return a
	}

	desk := team.NewTeam(team.TeamConfig{
		Context: ctx,
		Name:    "Trip desk",
		Mode:    team.CoordinateMode,
		Model:   model,
		Members: []*agent.Agent{
			member("Sights", "Picks what to see"),
			member("Food", "Picks where to eat"),
		},
		Async:         true,
		MemberTimeout: 2 * time.Minute,
	})

	start := time.Now()
	at := func() string { return fmt.Sprintf("[%5.1fs]", time.Since(start).Seconds()) }
	for ev, err := range desk.Stream(ctx, "One day in Porto: what to see and where to eat.") {
		if err != nil {
			log.Fatal(err)
		}
		switch ev.Kind {
		case team.EventMemberStarted:
			fmt.Printf("%s %s started: %s\n", at(), ev.Member, ev.Task)
		case team.EventMemberDone:
			fmt.Printf("%s %s done (%d characters)\n", at(), ev.Member, len(ev.Text))
		case team.EventText:
			fmt.Print(ev.Text)
		case team.EventDone:
			fmt.Printf("\n%s done: %s\n", at(), ev.Response.Status)
		}
	}
}
