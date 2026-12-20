// MCP elicitation: a server asks the user a question while its tool runs.
//
// What it shows
//   - MCPTool.OnElicitation shows the server's form in the terminal
//   - ElicitationField.Parse converts what was typed and allows asking again
//   - MCPTool.OnURLElicitation asks before opening a page
//   - with a model, an agent whose tool call waits for the user's answer
//
// The example is its own MCP server: it starts itself again with "server".
//
// Try it
//
//	go run ./cookbook/mcp/elicitation                          # calls the tool directly
//	OLLAMA_MODEL=llama3.2:latest go run ./cookbook/mcp/elicitation # through an agent
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"strings"

	"github.com/devalexandre/agno-golang/agno/agent"
	"github.com/devalexandre/agno-golang/agno/models"
	"github.com/devalexandre/agno-golang/agno/models/ollama"
	"github.com/devalexandre/agno-golang/agno/tools/mcp"
	"github.com/devalexandre/agno-golang/agno/tools/toolkit"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

var stdin = bufio.NewReader(os.Stdin)

func main() {
	ctx := context.Background()
	if len(os.Args) > 1 && os.Args[1] == "server" {
		if err := serve(ctx); err != nil {
			log.Fatal(err)
		}
		return
	}

	hotel, err := mcp.NewMCPTool("hotel", os.Args[0]+" server")
	if err != nil {
		log.Fatal(err)
	}
	// Both must be set before Connect.
	hotel.OnElicitation(askForm)
	hotel.OnURLElicitation(askURL)
	if err := hotel.Connect(ctx); err != nil {
		log.Fatal(err)
	}
	defer hotel.Close()

	id := os.Getenv("OLLAMA_MODEL")
	if id == "" {
		out, err := hotel.Execute("book_room", json.RawMessage(`{"city":"Lisbon"}`))
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println("\nTool:", out)
		return
	}

	host := os.Getenv("OLLAMA_HOST")
	if host == "" {
		host = "http://localhost:11434"
	}
	model, err := ollama.NewOllamaChat(models.WithID(id), models.WithBaseURL(host))
	if err != nil {
		log.Fatal(err)
	}
	assistant, err := agent.NewAgent(agent.AgentConfig{
		Context:      ctx,
		Name:         "Travel",
		Model:        model,
		Tools:        []toolkit.Tool{hotel},
		Instructions: "Book rooms with the tool. It asks the user for missing details by itself.",
	})
	if err != nil {
		log.Fatal(err)
	}
	run, err := assistant.Run("Book me a room in Lisbon.")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("\nAgent:", run.TextContent)
}

// askForm shows the form in the terminal. An empty answer keeps the default or
// skips an optional field, and "/no" declines.
func askForm(_ context.Context, e mcp.Elicitation) (mcp.ElicitationAnswer, error) {
	fmt.Printf("\n[%s asks] %s (/no to decline)\n", e.Server, e.Message)
	values := map[string]any{}
	for _, f := range e.Fields {
		label := f.Name
		if f.Title != "" {
			label = f.Title
		}
		if len(f.Options) > 0 {
			var names []string
			for _, o := range f.Options {
				names = append(names, o.Label)
			}
			label += " (" + strings.Join(names, ", ") + ")"
		}
		if f.Default != nil {
			label += fmt.Sprintf(" [%v]", f.Default)
		}
		for {
			fmt.Printf("  %s: ", label)
			text, err := stdin.ReadString('\n')
			text = strings.TrimSpace(text)
			if err != nil && text == "" {
				return mcp.CancelElicitation(), nil // end of input
			}
			if text == "/no" {
				return mcp.DeclineElicitation(), nil
			}
			if text == "" {
				if f.Required && f.Default == nil {
					fmt.Println("  this field is required")
					continue
				}
				break // the default is filled in when the answer is sent
			}
			value, err := f.Parse(text)
			if err != nil {
				fmt.Println(" ", err)
				continue
			}
			values[f.Name] = value
			break
		}
	}
	return mcp.AcceptElicitation(values), nil
}

// askURL shows the whole address and lets the user decide.
func askURL(_ context.Context, e mcp.Elicitation) (mcp.ElicitationAnswer, error) {
	fmt.Printf("\n[%s asks] %s\n  %s\n  Open it? (yes/no): ", e.Server, e.Message, e.URL)
	text, _ := stdin.ReadString('\n')
	if strings.EqualFold(strings.TrimSpace(text), "yes") {
		return mcp.AcceptElicitation(nil), nil
	}
	return mcp.DeclineElicitation(), nil
}

// serve is an MCP server whose tool asks for what is missing.
func serve(ctx context.Context) error {
	type input struct {
		City string `json:"city" jsonschema:"city of the hotel"`
	}
	s := sdk.NewServer(&sdk.Implementation{Name: "hotel", Version: "1.0.0"}, nil)
	sdk.AddTool(s, &sdk.Tool{Name: "book_room", Description: "Book a hotel room in a city. Asks the user for the details."},
		func(_ context.Context, req *sdk.CallToolRequest, in input) (*sdk.CallToolResult, any, error) {
			// The first call returns the question; the client asks the user and
			// calls again with the answer. Older clients are asked by the SDK.
			answer, ok := req.Params.InputResponses["details"].(*sdk.ElicitResult)
			if !ok {
				return &sdk.CallToolResult{InputRequests: sdk.InputRequestMap{"details": bookingForm(in.City)}}, nil, nil
			}
			text := "Nothing was booked: the user did not confirm."
			if answer.Action == "accept" {
				text = fmt.Sprintf("Booked in %s: %v guests, room %v, breakfast %v.", in.City, answer.Content["guests"], answer.Content["room"], answer.Content["breakfast"])
			}
			return &sdk.CallToolResult{Content: []sdk.Content{&sdk.TextContent{Text: text}}}, nil, nil
		})
	return s.Run(ctx, &sdk.StdioTransport{})
}

func bookingForm(city string) *sdk.ElicitParams {
	return &sdk.ElicitParams{
		Message: "Details of the booking in " + city,
		RequestedSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"guests":    map[string]any{"type": "integer", "title": "Guests", "minimum": 1, "maximum": 4},
				"room":      map[string]any{"type": "string", "title": "Room", "enum": []any{"std", "lux"}, "enumNames": []any{"Standard", "Luxury"}},
				"breakfast": map[string]any{"type": "boolean", "title": "Breakfast", "default": false},
			},
			"required": []any{"guests", "room"},
		},
	}
}
