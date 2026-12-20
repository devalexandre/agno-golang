// Gemini with tools: the model calls tools while it needs them, over as many
// rounds as it takes, then answers. The answer streams as it is written, the
// text before and after each tool call included. A tool that fails answers the
// call with its error, so the model can explain it or try another way.
//
// Try it
//
//	GEMINI_API_KEY=... go run ./cookbook/models/gemini_tools
//
// Requires: GEMINI_API_KEY. GEMINI_MODEL picks the model (default
// gemini-2.5-flash).
package main

import (
	"context"
	"fmt"
	"log"
	"os"

	"github.com/devalexandre/agno-golang/agno/agent"
	"github.com/devalexandre/agno-golang/agno/models"
	"github.com/devalexandre/agno-golang/agno/models/google/gemini"
	"github.com/devalexandre/agno-golang/agno/tools/toolkit"
)

type cityParams struct {
	City string `json:"city" description:"the city" required:"true"`
}

type convertParams struct {
	Celsius float64 `json:"celsius" description:"a temperature in Celsius" required:"true"`
}

func main() {
	model := os.Getenv("GEMINI_MODEL")
	if model == "" {
		model = "gemini-2.5-flash"
	}
	llm, err := gemini.NewGemini(models.WithID(model), models.WithAPIKey(os.Getenv("GEMINI_API_KEY")))
	if err != nil {
		log.Fatal(err)
	}

	weather := toolkit.NewToolkit()
	weather.Name = "weather"
	weather.Description = "Weather and units"
	temps := map[string]float64{"Lisbon": 21, "Oslo": 9}
	weather.Register("today", "Temperature today in a city, in Celsius", &weather, func(_ context.Context, p cityParams) (float64, error) {
		t, ok := temps[p.City]
		if !ok {
			return 0, fmt.Errorf("no data for %s", p.City)
		}
		return t, nil
	}, cityParams{})
	weather.Register("fahrenheit", "Converts Celsius to Fahrenheit", &weather, func(_ context.Context, p convertParams) (float64, error) {
		return p.Celsius*9/5 + 32, nil
	}, convertParams{})

	a, err := agent.NewAgent(agent.AgentConfig{
		Context:           context.Background(),
		Model:             llm,
		Tools:             []toolkit.Tool{&weather},
		ParallelToolCalls: true,
		ShowToolsCall:     true,
		Instructions:      "Use the tools for every number. Answer in one short paragraph.",
	})
	if err != nil {
		log.Fatal(err)
	}
	a.PrintResponse("How warm is it today in Lisbon, Oslo and Atlantis, in Fahrenheit?", true, true)
}
