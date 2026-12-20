package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/devalexandre/agno-golang/agno/models"
	"github.com/devalexandre/agno-golang/agno/tools/toolkit"
	"github.com/ollama/ollama/api"
)

type addParams struct {
	A int `json:"a" description:"first" required:"true"`
	B int `json:"b" description:"second" required:"true"`
}

// The streaming call runs the tools the model asks for and sends their
// results back the way Ollama expects: the assistant message with its tool
// calls, then a tool message for each call. The text streams as it arrives.
func TestStreamRunsToolRounds(t *testing.T) {
	tk := toolkit.NewToolkit()
	tk.Name = "calc"
	tk.Register("add", "adds two numbers", &tk, func(_ context.Context, p addParams) (int, error) { return p.A + p.B, nil }, addParams{})
	var name string
	for n := range tk.GetMethods() {
		name = n
	}

	var requests []api.ChatRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req api.ChatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
		}
		requests = append(requests, req)
		line := func(msg api.Message, done bool) {
			data, _ := json.Marshal(api.ChatResponse{Model: req.Model, Message: msg, Done: done})
			fmt.Fprintf(w, "%s\n", data)
			w.(http.Flusher).Flush()
		}
		if len(requests) == 1 {
			line(api.Message{Role: "assistant", Thinking: "I need the sum."}, false)
			line(api.Message{Role: "assistant", Content: "Let me add. "}, false)
			args := api.NewToolCallFunctionArguments()
			args.Set("a", 2)
			args.Set("b", 3)
			line(api.Message{Role: "assistant", ToolCalls: []api.ToolCall{{ID: "call_1", Function: api.ToolCallFunction{Name: name, Arguments: args}}}}, false)
			line(api.Message{Role: "assistant"}, true)
			return
		}
		line(api.Message{Role: "assistant", Content: "The sum "}, false)
		line(api.Message{Role: "assistant", Content: "is 5."}, false)
		line(api.Message{Role: "assistant"}, true)
	}))
	defer srv.Close()

	var got strings.Builder
	err := NewClient("m", srv.URL, srv.Client()).StreamChatCompletion(context.Background(),
		[]models.Message{{Role: models.TypeUserRole, Content: "2+3?"}},
		models.WithTools([]toolkit.Tool{&tk}),
		models.WithStreamingFunc(func(_ context.Context, chunk []byte) error {
			got.Write(chunk)
			return nil
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	if want := "<think>I need the sum.</think>Let me add. The sum is 5."; got.String() != want {
		t.Fatalf("streamed %q, want %q", got.String(), want)
	}
	if len(requests) != 2 {
		t.Fatalf("%d requests, want 2", len(requests))
	}
	msgs := requests[1].Messages
	if len(msgs) != 3 {
		t.Fatalf("second request has %d messages, want user, assistant, tool: %+v", len(msgs), msgs)
	}
	if a := msgs[1]; a.Role != "assistant" || len(a.ToolCalls) != 1 || a.Content != "Let me add. " {
		t.Fatalf("assistant message: %+v", a)
	}
	if tool := msgs[2]; tool.Role != "tool" || tool.Content != "5" || tool.ToolName != name || tool.ToolCallID != "call_1" {
		t.Fatalf("tool message: %+v", tool)
	}
}
