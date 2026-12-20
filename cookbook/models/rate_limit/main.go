// Rate limit: an async team runs its members at the same time, and they all
// call the same provider. One Limiter, shared by the leader and the members,
// keeps them within the provider's limits: at most RequestsPerMinute requests
// start in a minute and at most MaxInFlight run at once.
//
// Here the limit is on the HTTP client (models.WithHTTPClient with a
// ratelimit.Transport): it counts every HTTP request, each round of a tool
// loop included, and when the provider answers 429 Too Many Requests it waits
// as told (Retry-After) and tries again. The Ollama, OpenAI and Anthropic
// clients take it. For any other model, ratelimit.Wrap(model, limiter) limits
// each model call instead.
//
// Try it
//
//	go run ./cookbook/models/rate_limit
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
	"github.com/devalexandre/agno-golang/agno/models/ratelimit"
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
	limiter := ratelimit.New(ratelimit.Config{RequestsPerMinute: 60, MaxInFlight: 2})

	// Every agent and the leader share the limit through the same model.
	model, err := ollama.NewOllamaChat(
		models.WithID(env("OLLAMA_MODEL", "llama3.2:latest")),
		models.WithBaseURL(env("OLLAMA_HOST", "http://localhost:11434")),
		models.WithClientParams(map[string]interface{}{"think": false}),
		models.WithHTTPClient(ratelimit.NewHTTPClient(limiter)),
	)
	if err != nil {
		log.Fatal(err)
	}

	member := func(name, role string) *agent.Agent {
		a, err := agent.NewAgent(agent.AgentConfig{
			Context: ctx, Name: name, Role: role, Model: model,
			Instructions: "Answer in two short sentences.",
		})
		if err != nil {
			log.Fatal(err)
		}
		return a
	}

	panel := team.NewTeam(team.TeamConfig{
		Context: ctx,
		Name:    "Review panel",
		Mode:    team.CollaborateMode,
		Model:   model,
		Members: []*agent.Agent{
			member("Security", "Reviews security"),
			member("Performance", "Reviews performance"),
			member("Usability", "Reviews usability"),
			member("Cost", "Reviews cost"),
		},
		// Four members at once, but the limiter lets only two call the
		// provider at the same time.
		Async: true,
	})

	start := time.Now()
	resp, err := panel.Run("Review the idea of caching every API response for 24 hours.")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(resp.TextContent)
	fmt.Printf("\n(answered in %s)\n", time.Since(start).Round(100*time.Millisecond))
}
