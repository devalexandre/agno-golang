// Parallel tool calls: when the model asks for several tools in one turn, the
// agent runs them at the same time, each in its own goroutine, and gives the
// results back in the order of the calls. Three lookups that take a second
// each take about one second, not three.
//
// The tools must be safe for concurrent use. A tool that panics fails only its
// own call: the model reads the error.
//
// Try it
//
//	go run ./cookbook/agents/parallel_tool_calls
//
// Requires: a local Ollama (OLLAMA_HOST, default http://localhost:11434) with
// OLLAMA_MODEL (default qwen3.5:4b), a model that supports tools, pulled.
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
	"github.com/devalexandre/agno-golang/agno/tools/toolkit"
)

func env(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

type cityParams struct {
	City string `json:"city" description:"the city" required:"true"`
}

func main() {
	ctx := context.Background()
	model, err := ollama.NewOllamaChat(
		models.WithID(env("OLLAMA_MODEL", "qwen3.5:4b")),
		models.WithBaseURL(env("OLLAMA_HOST", "http://localhost:11434")),
		models.WithClientParams(map[string]interface{}{"think": false}),
	)
	if err != nil {
		log.Fatal(err)
	}

	weather := toolkit.NewToolkit()
	weather.Name = "weather"
	weather.Description = "Weather of a city"
	temps := map[string]int{"Lisbon": 21, "Oslo": 9, "Cairo": 33}
	weather.Register("today", "Temperature today in a city, in Celsius", &weather, func(_ context.Context, p cityParams) (string, error) {
		time.Sleep(time.Second) // a slow weather service
		return fmt.Sprintf("%s: %d°C", p.City, temps[p.City]), nil
	}, cityParams{})

	a, err := agent.NewAgent(agent.AgentConfig{
		Context:           ctx,
		Name:              "Forecaster",
		Model:             model,
		Tools:             []toolkit.Tool{&weather},
		ParallelToolCalls: true,
		ShowToolsCall:     true,
		Instructions:      "Call the weather tool for every city in the same turn, then answer with one line per city.",
	})
	if err != nil {
		log.Fatal(err)
	}

	start := time.Now()
	resp, err := a.Run("What is the temperature today in Lisbon, Oslo and Cairo?")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(resp.TextContent)
	fmt.Printf("\n(answered in %s)\n", time.Since(start).Round(100*time.Millisecond))
}
