// An Ollama agent that streams its answer and uses tools along the way. The
// model asks for a tool, the tool runs, its result goes back to the model, and
// the answer streams as it is written. With ShowToolsCall each call shows in a
// panel above the answer.
//
// Try it
//
//	go run ./cookbook/models/ollama/stream_tools
//
// Requires: a local Ollama (OLLAMA_HOST, default http://localhost:11434) with
// OLLAMA_MODEL (default qwen3.5:4b), a model that supports tools, pulled.
package main

import (
	"context"
	"log"
	"os"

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

type priceParams struct {
	Item string `json:"item" description:"the item to price" required:"true"`
}

type totalParams struct {
	Prices []float64 `json:"prices" description:"the prices to add up" required:"true"`
}

func main() {
	ctx := context.Background()
	model, err := ollama.NewOllamaChat(
		models.WithID(env("OLLAMA_MODEL", "qwen3.5:4b")),
		models.WithBaseURL(env("OLLAMA_HOST", "http://localhost:11434")),
		models.WithClientParams(map[string]interface{}{"think": os.Getenv("OLLAMA_THINK") == "true"}),
	)
	if err != nil {
		log.Fatal(err)
	}

	shop := toolkit.NewToolkit()
	shop.Name = "shop"
	shop.Description = "Prices of the shop"
	prices := map[string]float64{"coffee": 4.5, "croissant": 3.2, "juice": 5.0}
	shop.Register("price", "Price of one item, in euros", &shop, func(_ context.Context, p priceParams) (float64, error) {
		return prices[p.Item], nil
	}, priceParams{})
	shop.Register("total", "Adds up prices", &shop, func(_ context.Context, p totalParams) (float64, error) {
		sum := 0.0
		for _, v := range p.Prices {
			sum += v
		}
		return sum, nil
	}, totalParams{})

	a, err := agent.NewAgent(agent.AgentConfig{
		Context:       ctx,
		Name:          "Cashier",
		Model:         model,
		Tools:         []toolkit.Tool{&shop},
		ShowToolsCall: true,
		Instructions:  "Look up every price with the tools and add them up with the total tool. Then answer with a short markdown table of the items and the total.",
	})
	if err != nil {
		log.Fatal(err)
	}

	a.PrintResponse("How much are a coffee, a croissant and a juice?", true, true)
}
