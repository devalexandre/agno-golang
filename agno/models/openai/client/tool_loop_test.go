package client

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/devalexandre/agno-golang/agno/models"
	"github.com/devalexandre/agno-golang/agno/tools/toolkit"
)

type loopParams struct {
	Product string `json:"product" description:"product name" required:"true"`
}

type loopRequest struct {
	Stream   bool
	Messages []struct {
		Role       string
		Content    string
		ToolCallID string           `json:"tool_call_id"`
		ToolCalls  []map[string]any `json:"tool_calls"`
	}
}

// roles lists the conversation as "role:content".
func (r loopRequest) roles() []string {
	var out []string
	for _, m := range r.Messages {
		out = append(out, m.Role+":"+m.Content)
	}
	return out
}

// loopServer asks for one tool call in each of the first rounds requests, then
// answers "done".
func loopServer(t *testing.T, rounds int) (*Client, *[]loopRequest) {
	t.Helper()
	var requests []loopRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req loopRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode request: %v", err)
		}
		requests = append(requests, req)

		n := len(requests)
		message, finish := `"role":"assistant","content":"done"`, "stop"
		if n <= rounds {
			finish = "tool_calls"
			message = fmt.Sprintf(`"role":"assistant","content":"","tool_calls":[{"index":0,"id":"call%d","type":"function","function":{"name":"stock_get","arguments":"{\"product\":\"p%d\"}"}}]`, n, n)
		}
		if !req.Stream {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"id":"1","object":"chat.completion","created":1,"model":"m","choices":[{"index":0,"finish_reason":"`+finish+`","message":{`+message+`}}]}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		const chunk = `data: {"id":"1","object":"chat.completion.chunk","created":1,"model":"m","choices":[{"index":0,"delta":{%s},"finish_reason":%s}]}` + "\n\n"
		_, _ = fmt.Fprintf(w, chunk, message, "null")
		_, _ = fmt.Fprintf(w, chunk, "", `"`+finish+`"`)
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	t.Cleanup(server.Close)

	c, err := NewClient(models.WithID("m"), models.WithBaseURL(server.URL), models.WithAPIKey("k"))
	require.NoError(t, err)
	return c, &requests
}

func TestToolLoop(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%v", stream), func(t *testing.T) {
			c, requests := loopServer(t, 2)

			var products []string
			tk := toolkit.NewToolkit()
			tk.Name = "stock"
			tk.Description = "stock"
			tk.Register("get", "stock of a product", &tk, func(p loopParams) (string, error) {
				products = append(products, p.Product)
				return "42 of " + p.Product, nil
			}, loopParams{})

			// Spare capacity: the loop must not write into the caller's array.
			messages := make([]models.Message, 0, 10)
			messages = append(messages,
				models.Message{Role: models.TypeSystemRole, Content: "be brief"},
				models.Message{Role: models.TypeUserRole, Content: "hi"},
				models.Message{Role: models.TypeAssistantRole, Content: "hello"},
				models.Message{Role: models.TypeUserRole, Content: "how many?"},
			)
			opts := []models.Option{models.WithTools([]toolkit.Tool{&tk})}

			var text strings.Builder
			if stream {
				opts = append(opts, models.WithStreamingFunc(func(_ context.Context, chunk []byte) error {
					text.Write(chunk)
					return nil
				}))
				require.NoError(t, c.StreamChatCompletion(context.Background(), messages, opts...))
			} else {
				resp, err := c.CreateChatCompletion(context.Background(), messages, opts...)
				require.NoError(t, err)
				text.WriteString(resp.Choices[0].Message.Content)

				message := resp.Choices[0].Message
				assert.Len(t, message.ToolCalls, 2)
				assert.Equal(t, []models.ToolResult{
					{ToolName: "stock_get", ToolInput: `{"product":"p1"}`, Result: "42 of p1"},
					{ToolName: "stock_get", ToolInput: `{"product":"p2"}`, Result: "42 of p2"},
				}, message.ToolResults)
			}

			assert.Equal(t, "done", text.String())
			assert.Equal(t, []string{"p1", "p2"}, products, "each tool call runs once")

			require.Len(t, *requests, 3)
			want := []string{"system:be brief", "user:hi", "assistant:hello", "user:how many?"}
			assert.Equal(t, want, (*requests)[0].roles())
			want = append(want, "assistant:", "tool:42 of p1")
			assert.Equal(t, want, (*requests)[1].roles())
			want = append(want, "assistant:", "tool:42 of p2")
			last := (*requests)[2]
			assert.Equal(t, want, last.roles())
			assert.Equal(t, "call1", last.Messages[5].ToolCallID)
			assert.Equal(t, "call2", last.Messages[7].ToolCallID)
			assert.Len(t, last.Messages[4].ToolCalls, 1)

			assert.Empty(t, messages[:cap(messages)][4].Role, "caller's messages were overwritten")
		})
	}
}

// A server may send parallel calls in pieces, interleaved and with an empty
// content in every chunk.
func TestStreamParallelToolCalls(t *testing.T) {
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		w.Header().Set("Content-Type", "text/event-stream")
		deltas := []string{`"content":"done"`}
		if requests == 1 {
			deltas = []string{
				`"content":"","tool_calls":[{"index":0,"id":"a","type":"function","function":{"name":"stock_get","arguments":"{\"prod"}},{"index":1,"id":"b","type":"function","function":{"name":"stock_get","arguments":""}}]`,
				`"content":"","tool_calls":[{"index":1,"function":{"arguments":"{\"product\":\"p2\"}"}}]`,
				`"content":"","tool_calls":[{"index":0,"function":{"arguments":"uct\":\"p1\"}"}}]`,
			}
		}
		for _, d := range deltas {
			_, _ = fmt.Fprintf(w, `data: {"id":"1","object":"chat.completion.chunk","choices":[{"index":0,"delta":{%s}}]}`+"\n\n", d)
		}
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	}))
	defer server.Close()
	c, err := NewClient(models.WithID("m"), models.WithBaseURL(server.URL), models.WithAPIKey("k"))
	require.NoError(t, err)

	var products []string
	tk := toolkit.NewToolkit()
	tk.Name = "stock"
	tk.Register("get", "stock of a product", &tk, func(p loopParams) (string, error) {
		products = append(products, p.Product)
		return "42", nil
	}, loopParams{})

	var text strings.Builder
	err = c.StreamChatCompletion(context.Background(), []models.Message{{Role: models.TypeUserRole, Content: "q"}},
		models.WithTools([]toolkit.Tool{&tk}),
		models.WithStreamingFunc(func(_ context.Context, chunk []byte) error { text.Write(chunk); return nil }))
	require.NoError(t, err)
	assert.Equal(t, []string{"p1", "p2"}, products)
	assert.Equal(t, "done", text.String())
}
