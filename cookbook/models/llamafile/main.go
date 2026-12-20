// Example: using a local llamafile with agno-golang, with streaming and a tool.
//
// No API key and nothing to install: download a llamafile and start its server.
//
//	curl -LO https://huggingface.co/mozilla-ai/llamafile_0.10/resolve/main/Qwen3.5-0.8B-Q8_0.llamafile
//	chmod +x Qwen3.5-0.8B-Q8_0.llamafile
//	sh ./Qwen3.5-0.8B-Q8_0.llamafile --server --jinja --ctx-size 16384
//
// On Linux, "sh" keeps the desktop from opening the file with Wine, since a
// llamafile is also a valid Windows executable. --jinja enables tool calling.
// Small models may answer without calling the tool.
//
// Then, in another terminal:
//
//	go run ./cookbook/models/llamafile
//
// Set LLAMAFILE_BASE_URL if the server is not on http://127.0.0.1:8080/v1, and
// LLAMAFILE_API_KEY if it was started with --api-key.
package main

import (
	"context"
	"fmt"
	"log"
	"os"

	"github.com/devalexandre/agno-golang/agno/agent"
	"github.com/devalexandre/agno-golang/agno/models"
	"github.com/devalexandre/agno-golang/agno/models/llamafile"
	"github.com/devalexandre/agno-golang/agno/tools/toolkit"
)

type stockParams struct {
	Product string `json:"product" description:"Product name" required:"true"`
}

type stockTool struct{ toolkit.Toolkit }

func newStockTool() *stockTool {
	t := &stockTool{Toolkit: toolkit.NewToolkit()}
	t.Name = "stock"
	t.Description = "Looks up the stock of a product"
	t.Register("getStock", "Get how many units of a product are in stock", t, t.getStock, stockParams{})
	return t
}

func (t *stockTool) getStock(p stockParams) (string, error) {
	return fmt.Sprintf("There are 42 units of %s in stock.", p.Product), nil
}

func main() {
	ctx := context.Background()

	baseURL := os.Getenv("LLAMAFILE_BASE_URL")
	if baseURL == "" {
		baseURL = llamafile.DefaultBaseURL
	}
	model, err := llamafile.NewLlamafileChat(models.WithBaseURL(baseURL))
	if err != nil {
		log.Fatal(err)
	}

	ag, err := agent.NewAgent(agent.AgentConfig{
		Context:      ctx,
		Model:        model,
		Name:         "llamafile Assistant",
		Instructions: "You are a concise assistant. Use the stock tool for questions about stock.",
		Tools:        []toolkit.Tool{newStockTool()},
		Markdown:     true,
	})
	if err != nil {
		log.Fatal(err)
	}

	run, err := ag.Run(ctx, "How many keyboards do we have in stock?")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(run.TextContent)

	ag.PrintResponse("Explain in one sentence what Go is.", true, true)
}
