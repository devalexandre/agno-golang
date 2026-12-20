package gemini

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/devalexandre/agno-golang/agno/models"
	"github.com/devalexandre/agno-golang/agno/tools"
	"github.com/devalexandre/agno-golang/agno/tools/toolkit"
)

type cityParams struct {
	City string `json:"city" description:"the city" required:"true"`
}

func weatherTool(t *testing.T) (*toolkit.Toolkit, string) {
	t.Helper()
	tk := toolkit.NewToolkit()
	tk.Name = "weather"
	tk.Register("today", "Weather today", &tk, func(_ context.Context, p cityParams) (string, error) {
		if p.City == "Atlantis" {
			return "", fmt.Errorf("no such city")
		}
		return p.City + ": 21C", nil
	}, cityParams{})
	for name := range tk.GetMethods() {
		return &tk, name
	}
	return nil, ""
}

// fakeGemini answers the first request with two function calls and the next
// with text, and keeps the requests it got.
type fakeGemini struct {
	mu       sync.Mutex
	requests []map[string]any
	tool     string
}

func (f *fakeGemini) turn(n int) map[string]any {
	if n == 1 {
		return map[string]any{"candidates": []any{map[string]any{"content": map[string]any{"role": "model", "parts": []any{
			map[string]any{"text": "Checking. "},
			map[string]any{"functionCall": map[string]any{"id": "c1", "name": f.tool, "args": map[string]any{"city": "Lisbon"}}, "thoughtSignature": "c2lnbmF0dXJl"},
			map[string]any{"functionCall": map[string]any{"id": "c2", "name": f.tool, "args": map[string]any{"city": "Atlantis"}}},
		}}}}}
	}
	return map[string]any{"candidates": []any{map[string]any{"content": map[string]any{"role": "model", "parts": []any{
		map[string]any{"text": "Lisbon is 21C."},
	}}}}}
}

func (f *fakeGemini) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	var req map[string]any
	_ = json.Unmarshal(body, &req)
	f.mu.Lock()
	f.requests = append(f.requests, req)
	n := len(f.requests)
	f.mu.Unlock()
	data, _ := json.Marshal(f.turn(n))
	if strings.Contains(r.URL.Path, "streamGenerateContent") {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: %s\n\n", data)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write(data)
}

func fakeClient(t *testing.T, f *fakeGemini) *Client {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	c, err := NewClient(models.WithID("gemini-test"), models.WithAPIKey("key"), models.WithBaseURL(srv.URL), models.WithHTTPClient(srv.Client()))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// checkSecondRequest checks that the follow-up keeps the conversation and the
// settings and answers each call with a function response.
func checkSecondRequest(t *testing.T, f *fakeGemini) {
	t.Helper()
	if len(f.requests) != 2 {
		t.Fatalf("%d requests, want 2", len(f.requests))
	}
	second := f.requests[1]
	if second["systemInstruction"] == nil || second["tools"] == nil {
		t.Fatalf("the follow-up lost the system instruction or the tools: %v", second)
	}
	contents := second["contents"].([]any)
	if len(contents) != 3 {
		t.Fatalf("want user, model, function responses; got %d contents: %v", len(contents), contents)
	}
	model := contents[1].(map[string]any)
	if model["role"] != "model" || !strings.Contains(fmt.Sprint(model["parts"]), "c2lnbmF0dXJl") {
		t.Fatalf("the model turn should come back as sent, signature included: %v", model)
	}
	answers := contents[2].(map[string]any)["parts"].([]any)
	got := fmt.Sprint(answers)
	if len(answers) != 2 || !strings.Contains(got, "Lisbon: 21C") || !strings.Contains(got, "no such city") || !strings.Contains(got, "c1") {
		t.Fatalf("function responses: %v", got)
	}
}

func TestToolRoundsKeepTheConversation(t *testing.T) {
	tk, name := weatherTool(t)
	f := &fakeGemini{tool: name}
	resp, err := fakeClient(t, f).CreateChatCompletion(context.Background(),
		[]models.Message{{Role: models.TypeSystemRole, Content: "Be brief."}, {Role: models.TypeUserRole, Content: "Weather?"}},
		models.WithTools([]toolkit.Tool{tk}), models.WithParallelToolCalls(true))
	if err != nil {
		t.Fatal(err)
	}
	msg := resp.Choices[0].Message
	if msg.Content != "Lisbon is 21C." || len(msg.ToolCalls) != 2 || len(msg.ToolResults) != 2 || msg.ToolResults[1].Error == "" {
		t.Fatalf("response: %+v", msg)
	}
	checkSecondRequest(t, f)
}

func TestStreamRunsToolsAndStreamsTheText(t *testing.T) {
	tk, name := weatherTool(t)
	f := &fakeGemini{tool: name}
	var got strings.Builder
	err := fakeClient(t, f).StreamChatCompletion(context.Background(),
		[]models.Message{{Role: models.TypeSystemRole, Content: "Be brief."}, {Role: models.TypeUserRole, Content: "Weather?"}},
		models.WithTools([]toolkit.Tool{tk}),
		models.WithStreamingFunc(func(_ context.Context, b []byte) error { got.Write(b); return nil }))
	if err != nil {
		t.Fatal(err)
	}
	if got.String() != "Checking. Lisbon is 21C." {
		t.Fatalf("streamed %q", got.String())
	}
	checkSecondRequest(t, f)
}

func TestHistoryUsesModelRoleAndFunctionParts(t *testing.T) {
	id := "c9"
	contents := toContents([]models.Message{
		{Role: models.TypeUserRole, Content: "hi"},
		{Role: models.TypeAssistantRole, ToolCalls: []tools.ToolCall{{ID: id, Function: tools.FunctionCall{Name: "w_today", Arguments: `{"city":"Oslo"}`}}}},
		{Role: models.TypeToolRole, Content: "Oslo: 9C", ToolCallID: &id},
		{Role: models.TypeAssistantRole, Content: "Oslo is 9C."},
	})
	roles := []string{}
	for _, c := range contents {
		roles = append(roles, c.Role)
	}
	if strings.Join(roles, ",") != "user,model,user,model" {
		t.Fatalf("roles %v", roles)
	}
	if contents[1].Parts[0].FunctionCall == nil || contents[2].Parts[0].FunctionResponse == nil || contents[2].Parts[0].FunctionResponse.Name != "w_today" {
		t.Fatalf("tool turns: %+v %+v", contents[1].Parts[0], contents[2].Parts[0])
	}
}
