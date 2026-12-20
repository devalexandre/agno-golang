package agent

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/devalexandre/agno-golang/agno/models"
	"github.com/devalexandre/agno-golang/agno/models/openai/chat"
	"github.com/devalexandre/agno-golang/agno/tools/toolkit"
)

// The OpenAI client runs the tools itself: the agent must not run them again,
// nor replace the model's answer with the tool's output.
func TestOpenAIToolRunsOnceAndKeepsAnswer(t *testing.T) {
	for _, stream := range []bool{false, true} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			message, finish := `"role":"assistant","content":"","tool_calls":[{"index":0,"id":"c1","type":"function","function":{"name":"stock_get","arguments":"{\"product\":\"keyboard\"}"}}]`, "tool_calls"
			if strings.Contains(string(body), `"role":"tool"`) {
				if !strings.Contains(string(body), "how many keyboards?") {
					t.Error("the question is missing from the follow-up request")
				}
				message, finish = `"role":"assistant","content":"We have 42 keyboards."`, "stop"
			}
			var req struct{ Stream bool }
			_ = json.Unmarshal(body, &req)
			if req.Stream {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, `data: {"id":"1","choices":[{"index":0,"delta":{`+message+`},"finish_reason":"`+finish+`"}]}`+"\n\ndata: [DONE]\n\n")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"1","choices":[{"index":0,"finish_reason":"`+finish+`","message":{`+message+`}}]}`)
		}))

		model, err := chat.NewOpenAIChat(models.WithID("m"), models.WithAPIKey("k"), models.WithBaseURL(server.URL))
		if err != nil {
			t.Fatal(err)
		}
		type params struct {
			Product string `json:"product" description:"product" required:"true"`
		}
		runs := 0
		tk := toolkit.NewToolkit()
		tk.Name = "stock"
		tk.Register("get", "stock of a product", &tk, func(params) (string, error) {
			runs++
			return "42", nil
		}, params{})
		a, err := NewAgent(AgentConfig{Context: context.Background(), Model: model, Tools: []toolkit.Tool{&tk}})
		if err != nil {
			t.Fatal(err)
		}

		var answer string
		if stream {
			err = a.RunStream("how many keyboards?", func(chunk []byte) error { answer += string(chunk); return nil })
		} else {
			var resp models.RunResponse
			resp, err = a.Run("how many keyboards?")
			answer = resp.TextContent
		}
		server.Close()
		if err != nil {
			t.Fatalf("stream=%v: %v", stream, err)
		}
		if runs != 1 {
			t.Errorf("stream=%v: tool ran %d times, want 1", stream, runs)
		}
		if answer != "We have 42 keyboards." {
			t.Errorf("stream=%v: answer = %q", stream, answer)
		}
	}
}
