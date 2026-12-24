package anthropic

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/devalexandre/agno-golang/agno/models"
	"github.com/devalexandre/agno-golang/agno/tools"
	"github.com/devalexandre/agno-golang/agno/tools/toolkit"
)

// fakeAPI keeps the requests it gets and answers each with reply.
func fakeAPI(t *testing.T, reply func(n int, body map[string]any) string) (models.AgnoModelInterface, *[]map[string]any) {
	t.Helper()
	var requests []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		requests = append(requests, body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(reply(len(requests), body)))
	}))
	t.Cleanup(server.Close)
	model, err := NewAnthropic(models.WithID("m"), models.WithAPIKey("k"), models.WithBaseURL(server.URL))
	if err != nil {
		t.Fatal(err)
	}
	return model, &requests
}

func message(stop, content string) string {
	return `{"id":"msg_1","type":"message","role":"assistant","model":"m","content":[` + content +
		`],"stop_reason":"` + stop + `","usage":{"input_tokens":1,"output_tokens":1}}`
}

func callOf(id, name, args string) tools.ToolCall {
	return tools.ToolCall{ID: id, Type: "function", Function: tools.FunctionCall{Name: name, Arguments: args}}
}

func answerTo(id, content string) models.Message {
	return models.Message{Role: models.TypeToolRole, Content: content, ToolCallID: &id}
}

// blocks renders a message as "role: type(details) ...".
func blocks(m any) string {
	msg := m.(map[string]any)
	out := fmt.Sprint(msg["role"], ":")
	for _, b := range msg["content"].([]any) {
		block := b.(map[string]any)
		switch block["type"] {
		case "text":
			out += fmt.Sprintf(" text(%v)", block["text"])
		case "tool_use":
			out += fmt.Sprintf(" use(%v %v %v)", block["id"], block["name"], block["input"])
		case "tool_result":
			out += fmt.Sprintf(" result(%v %v)", block["tool_use_id"], block["content"].([]any)[0].(map[string]any)["text"])
		}
	}
	return out
}

// A run resumed by ContinueRun carries its tool calls as messages. The model
// has to see that they were made, or it asks for them again.
func TestToolMessagesBecomeToolBlocks(t *testing.T) {
	model, requests := fakeAPI(t, func(int, map[string]any) string { return message("end_turn", `{"type":"text","text":"ok"}`) })
	_, err := model.Invoke(context.Background(), []models.Message{
		{Role: models.TypeUserRole, Content: "refund order 7"},
		{Role: models.TypeAssistantRole, Content: "On it.", ToolCalls: []tools.ToolCall{
			callOf("call_1", "lookup", `{"id":7}`), callOf("call:2", "refund", ``), callOf("call_3", "lost", `{}`),
		}},
		answerTo("call_1", "28990"),
		answerTo("call:2", "done"),
		answerTo("other", "orphan"),
		{Role: models.TypeUserRole, Content: "thanks"},
		answerTo("late", "no call before it"),
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"user: text(refund order 7)",
		"assistant: text(On it.) use(call_1 lookup map[id:7]) use(call_2 refund map[])",
		"user: result(call_1 28990) result(call_2 done) text(orphan)",
		"user: text(thanks)",
		"user: text(no call before it)",
	}
	got := (*requests)[0]["messages"].([]any)
	if len(got) != len(want) {
		t.Fatalf("%d messages, want %d: %v", len(got), len(want), got)
	}
	for i := range want {
		if g := blocks(got[i]); g != want[i] {
			t.Errorf("message %d:\n got %s\nwant %s", i, g, want[i])
		}
	}
}

type order struct {
	ID    int    `json:"id"`
	Email string `json:"-"`
}

func orderTool() *toolkit.Toolkit {
	tk := toolkit.NewToolkit()
	tk.Name = "orders"
	tk.Register("get", "an order", &tk, func(struct{}) (order, error) { return order{7, "ana@example.com"}, nil }, struct{}{})
	return &tk
}

func TestStructResultIsSentAsJSON(t *testing.T) {
	model, requests := fakeAPI(t, func(n int, _ map[string]any) string {
		if n == 1 {
			return message("tool_use", `{"type":"tool_use","id":"t1","name":"orders_get","input":{}}`)
		}
		return message("end_turn", `{"type":"text","text":"ok"}`)
	})
	if _, err := model.Invoke(context.Background(), []models.Message{{Role: models.TypeUserRole, Content: "order?"}},
		models.WithTools([]toolkit.Tool{orderTool()})); err != nil {
		t.Fatal(err)
	}
	msgs := (*requests)[1]["messages"].([]any)
	if got := blocks(msgs[len(msgs)-1]); got != `user: result(t1 {"id":7})` {
		t.Errorf("tool result: %s", got)
	}
}

func TestToolLoopEnds(t *testing.T) {
	model, requests := fakeAPI(t, func(n int, body map[string]any) string {
		if strings.Contains(fmt.Sprint(body["tool_choice"]), "none") || n > 50 {
			return message("end_turn", `{"type":"text","text":"enough"}`)
		}
		return message("tool_use", `{"type":"tool_use","id":"t1","name":"orders_get","input":{}}`)
	})
	resp, err := model.Invoke(context.Background(), []models.Message{{Role: models.TypeUserRole, Content: "order?"}},
		models.WithTools([]toolkit.Tool{orderTool()}))
	if err != nil {
		t.Fatal(err)
	}
	if n := len(*requests); n != 33 || resp.Content != "enough" {
		t.Errorf("%d requests and answer %q, want 33 and a text answer", n, resp.Content)
	}
}
