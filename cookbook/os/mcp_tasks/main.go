// MCP tasks (io.modelcontextprotocol/tasks): the agent runs in the background
// and the client follows it, instead of holding one call open until it ends.
//
// What it shows
//   - mcpserver.Config.EnableTasks: a run tool call returns a task at once
//   - MCPTool.EnableTasks: the client polls tasks/get at the pace the server
//     asks, and gives up (sending tasks/cancel) after its timeout
//   - a run that pauses for confirmation becomes input_required: the question
//     reaches MCPTool.OnElicitation and the answer goes back with tasks/update
//   - every task request carries the task id in the Mcp-Name header, printed
//     here by the server
//
// Tasks need MCP 2026-07-28, which this HTTP server speaks only when Stateless.
// Tasks are kept in the memory of the process that runs them.
//
// Try it
//
//	go run ./cookbook/os/mcp_tasks
//
// Requires: a local Ollama (OLLAMA_HOST, default http://localhost:11434) with
// OLLAMA_MODEL (default llama3.2:latest) pulled.
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/devalexandre/agno-golang/agno/agent"
	"github.com/devalexandre/agno-golang/agno/models"
	"github.com/devalexandre/agno-golang/agno/models/ollama"
	"github.com/devalexandre/agno-golang/agno/os/component"
	"github.com/devalexandre/agno-golang/agno/os/mcpserver"
	"github.com/devalexandre/agno-golang/agno/tools/mcp"
	"github.com/devalexandre/agno-golang/agno/tools/toolkit"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

var stdin = bufio.NewReader(os.Stdin)

// Orders is a toolkit whose Cancel needs a person to confirm it.
type Orders struct{ toolkit.Toolkit }

// CancelParams are the parameters of Orders.Cancel.
type CancelParams struct {
	OrderID string `json:"order_id" description:"Number of the order" required:"true"`
}

// Cancel cancels an order.
func (o *Orders) Cancel(p CancelParams) (interface{}, error) {
	fmt.Println("  (server: cancelling order", p.OrderID+")")
	return "Order " + p.OrderID + " was cancelled.", nil
}

func env(k, d string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return d
}

func main() {
	ctx := context.Background()

	// --- Server: an agent with a tool that needs confirmation ---
	model, err := ollama.NewOllamaChat(models.WithID(env("OLLAMA_MODEL", "llama3.2:latest")), models.WithBaseURL(env("OLLAMA_HOST", "http://localhost:11434")))
	if err != nil {
		log.Fatal(err)
	}
	orders := &Orders{Toolkit: toolkit.NewToolkit()}
	orders.Name, orders.Description = "Orders", "Manage orders"
	orders.RegisterWithOptions("Cancel", "Cancel an order", orders, orders.Cancel, CancelParams{}, toolkit.WithConfirmation())
	support, err := agent.NewAgent(agent.AgentConfig{
		Context: ctx, Name: "Support", Model: model, Tools: []toolkit.Tool{orders},
		Instructions: "Cancel orders with the tool when asked, then report the result in one sentence.",
	})
	if err != nil {
		log.Fatal(err)
	}
	server, err := mcpserver.New(nil, &mcpserver.Config{
		Name:        "shop",
		Stateless:   true,
		EnableTasks: true,
		Expose:      []mcpserver.Exposure{{Component: component.FromAgent(support), Name: "ask_support", Description: "Ask the support agent."}},
	})
	if err != nil {
		log.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		log.Fatal(err)
	}
	go func() { log.Fatal(http.Serve(listener, logTasks(server))) }()

	// --- Client: shows the server's questions in the terminal ---
	shop, err := mcp.NewMCPToolWithTransport("shop", &sdk.StreamableClientTransport{Endpoint: "http://" + listener.Addr().String() + "/mcp"})
	if err != nil {
		log.Fatal(err)
	}
	shop.EnableTasks(10 * time.Minute)
	shop.OnElicitation(confirm)
	if err := shop.Connect(ctx); err != nil {
		log.Fatal(err)
	}
	defer shop.Close()

	out, err := shop.Execute("ask_support", json.RawMessage(`{"message":"Please cancel order 1042."}`))
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("\nSupport:", out)
}

// logTasks prints the task requests the server receives.
func logTasks(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if method := r.Header.Get("Mcp-Method"); strings.HasPrefix(method, "tasks/") {
			fmt.Printf("  (server: %s for task %s)\n", method, r.Header.Get("Mcp-Name"))
		}
		next.ServeHTTP(w, r)
	})
}

// confirm answers a confirmation, the form with "confirm" and an optional "note".
// See cookbook/mcp/elicitation for a client that shows any form.
func confirm(_ context.Context, e mcp.Elicitation) (mcp.ElicitationAnswer, error) {
	fmt.Printf("\n[%s asks] %s\n  yes, or the reason to refuse: ", e.Server, e.Message)
	text, err := stdin.ReadString('\n')
	text = strings.TrimSpace(text)
	if err != nil && text == "" {
		return mcp.CancelElicitation(), nil
	}
	if strings.EqualFold(text, "yes") {
		return mcp.AcceptElicitation(map[string]any{"confirm": true}), nil
	}
	return mcp.AcceptElicitation(map[string]any{"confirm": false, "note": text}), nil
}
