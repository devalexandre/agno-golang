package client

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/devalexandre/agno-golang/agno/models"
	"github.com/devalexandre/agno-golang/agno/tools/toolkit"
	"github.com/devalexandre/agno-golang/agno/utils"
	"github.com/ollama/ollama/api"
)

var (
	FALSE = false
	TRUE  = true
)

// Client represents the client for the Ollama API
type Client struct {
	model string
	api   *api.Client
}

func NewClient(model, baseURL string, client *http.Client) *Client {
	url, _ := url.Parse(baseURL)
	api := api.NewClient(url, client)
	return &Client{
		model: model,
		api:   api,
	}
}

func (c *Client) CreateChatCompletion(ctx context.Context, messages []models.Message, options ...models.Option) (*CompletionResponse, error) {
	// Get debug and tools flags from context
	debugmod := ctx.Value(models.DebugKey)
	showToolsCall := ctx.Value(models.ShowToolsCallKey)
	var msgs []api.Message

	//parse messages to msgs
	for _, msg := range messages {
		msgs = append(msgs, api.Message{
			Role:    string(msg.Role),
			Content: msg.Content,
		})
	}

	req := &api.ChatRequest{
		Model:    c.model,
		Messages: msgs,
		Stream:   &FALSE,
		Options:  make(map[string]interface{}),
	}

	// Process options
	callOptions := models.DefaultCallOptions()
	for _, option := range options {
		option(callOptions)
	}

	callOptions.Tools = nil

	opts, err := utils.StructToMap(callOptions)
	if err != nil {
		return nil, err
	}

	// Convert max_tokens to num_predict for Ollama API
	if val, ok := opts["max_tokens"]; ok && val != nil {
		opts["num_predict"] = val
		delete(opts, "max_tokens")
	}
	mergeRequestParams(opts, callOptions.RequestParams)
	applyThink(req, opts)

	req.Options = opts

	_tools, maptools, _ := c.prepareTools(callOptions.ToolCall)
	req.Tools = _tools

	if showToolsCall != nil && showToolsCall.(bool) {
		toolsJosn, _ := json.MarshalIndent(_tools, "", "  ")
		utils.ToolCallPanel(string(toolsJosn))
	}

	var responseTools []api.Message
	var resp_ api.ChatResponse
	if debugmod != nil && debugmod.(bool) {
		jsonDebugReq, _ := json.MarshalIndent(req, "", "  ")
		utils.DebugPanel(string(jsonDebugReq))
	}

	// Store tool results for returning to caller
	var toolResults []models.ToolResult

	// The model may need several rounds of tool calls (read a file, then
	// another, then answer): keep asking until it answers in text.
	for round := 0; ; round++ {
		responseTools = nil
		err = c.api.Chat(ctx, req, func(resp api.ChatResponse) error {
			resp_ = resp
			if len(resp.Message.ToolCalls) == 0 {
				return nil
			}
			var results []models.ToolResult
			responseTools, results = runTools(resp.Message, maptools, showToolsCall == true, callOptions.ParallelToolCalls)
			toolResults = append(toolResults, results...)
			return nil
		})
		if err != nil {
			return nil, err
		}
		if len(resp_.Message.ToolCalls) == 0 {
			break
		}
		// Add tool responses to request messages after tool execution
		req.Messages = append(req.Messages, responseTools...)
		if round+1 >= maxToolRounds {
			// One last request without tools forces a text answer.
			req.Tools = nil
			err = c.api.Chat(ctx, req, func(resp api.ChatResponse) error {
				resp_ = resp
				return nil
			})
			if err != nil {
				return nil, err
			}
			break
		}
	}

	// Reasoning: se contexto tiver reasoning true, usa API customizada
	if c.model == "deepseek-r1" || c.model == "qwq" || c.model == "qwen2.5-coder" || c.model == "openthinker" || strings.Contains(c.model, "qwen") {
		if ctx.Value("reasoning") == true {
			// Use all messages including tool responses for reasoning
			reasoningMsgs := req.Messages

			// Make a second request with thinking enabled
			thinkingReq := &api.ChatRequest{
				Model:    c.model,
				Messages: reasoningMsgs,
				Stream:   &FALSE,
				Options: map[string]interface{}{
					"think": true,
				},
			}

			var thinkingResp api.ChatResponse
			err = c.api.Chat(ctx, thinkingReq, func(resp api.ChatResponse) error {
				thinkingResp = resp
				return nil
			})
			if err != nil {
				return nil, err
			}

			return &CompletionResponse{
				Model: thinkingResp.Model,
				Message: ChatMessage{
					Role:     thinkingResp.Message.Role,
					Content:  thinkingResp.Message.Content,
					Thinking: "", // Ollama doesn't return thinking field directly
				},
				Done: thinkingResp.Done,
			}, nil
		}
	}

	// Some thinking models stop right after reasoning and leave the answer
	// empty. The reasoning then holds the answer: better to return it than
	// an empty reply.
	if strings.TrimSpace(resp_.Message.Content) == "" && len(resp_.Message.ToolCalls) == 0 {
		resp_.Message.Content = strings.TrimSpace(resp_.Message.Thinking)
	}

	// Always create a response from the initial response
	resp := resp_
	response := &CompletionResponse{
		Model:        resp.Model,
		EvalTime:     int64(resp.Metrics.EvalDuration),
		EvalCount:    resp.Metrics.EvalCount,
		PromptTime:   int64(resp.Metrics.PromptEvalDuration),
		PromptTokens: resp.Metrics.PromptEvalCount,
		TotalTime:    int64(resp.Metrics.TotalDuration),
		Message: ChatMessage{
			Role:     resp.Message.Role,
			Content:  resp.Message.Content,
			Thinking: "", // Will be populated from raw response if available
		},
		Done:        resp.Done,
		ToolResults: toolResults, // Include tool results
	}

	return response, nil

}

func (c *Client) StreamChatCompletion(ctx context.Context, messages []models.Message, options ...models.Option) error {
	// Get debug and tools flags from context
	showToolsCall := ctx.Value(models.ShowToolsCallKey)
	var msgs []api.Message

	//parse messages to msgs
	for _, msg := range messages {
		msgs = append(msgs, api.Message{
			Role:    string(msg.Role),
			Content: msg.Content,
		})
	}

	req := &api.ChatRequest{
		Model:    c.model,
		Messages: msgs,
		Stream:   &TRUE,
	}

	// Process options
	callOptions := models.DefaultCallOptions()
	for _, option := range options {
		option(callOptions)
	}

	_tools, maptools, _ := c.prepareTools(callOptions.ToolCall)
	callOptions.Tools = nil
	req.Tools = _tools
	opts, err := utils.StructToMap(callOptions)
	if err != nil {
		return err
	}

	// Convert max_tokens to num_predict for Ollama API
	if val, ok := opts["max_tokens"]; ok && val != nil {
		opts["num_predict"] = val
		delete(opts, "max_tokens")
	}
	mergeRequestParams(opts, callOptions.RequestParams)
	applyThink(req, opts)

	//remove ToolCall from options
	opts["ToolCall"] = nil
	req.Options = opts

	// The reasoning of thinking models arrives apart from the answer: it is
	// streamed inside <think> tags, as models that write it inline do, so the
	// reader can show it apart. Without it, a model that spends its tokens on
	// reasoning streams nothing at all. Only the reasoning before the first
	// words of the answer is shown as thinking.
	thinking, answered := false, false
	send := func(text string) error { return callOptions.StreamingFunc(ctx, []byte(text)) }
	stream := func(msg api.Message) error {
		if t := msg.Thinking; t != "" && !answered {
			if !thinking {
				thinking = true
				t = "<think>" + t
			}
			if err := send(t); err != nil {
				return err
			}
		}
		if text := msg.Content; text != "" {
			if thinking {
				thinking = false
				text = "</think>" + text
			}
			answered = true
			if err := send(text); err != nil {
				return err
			}
		}
		return nil
	}

	// The model may need several rounds of tool calls before it answers. The
	// text of every round streams as it is written; the tool calls of a round
	// go back to the model with their results, as the non-streaming call does.
	for round := 0; ; round++ {
		var turn api.Message
		err = c.api.Chat(ctx, req, func(resp api.ChatResponse) error {
			turn.Content += resp.Message.Content
			turn.ToolCalls = append(turn.ToolCalls, resp.Message.ToolCalls...)
			return stream(resp.Message)
		})
		if err != nil {
			return err
		}
		if len(turn.ToolCalls) == 0 {
			break
		}
		answer, _ := runTools(turn, maptools, showToolsCall == true, callOptions.ParallelToolCalls)
		req.Messages = append(req.Messages, answer...)
		if round+1 >= maxToolRounds {
			// One last request without tools forces a text answer.
			req.Tools = nil
		}
	}
	if thinking {
		return send("</think>")
	}
	return nil
}

// runTools runs the tool calls of an assistant message, at the same time when
// parallel. It returns the messages that go back to the model, the assistant
// message with its calls and then one tool message for each call in the order
// of the calls, and what each tool returned. A failed, refused, unknown or
// panicking tool answers with its error, so the model can explain it or try
// another way.
func runTools(msg api.Message, tools map[string]toolkit.Tool, show, parallel bool) ([]api.Message, []models.ToolResult) {
	type answer struct {
		msg    api.Message
		result *models.ToolResult
	}
	answers := toolkit.RunCalls(len(msg.ToolCalls), parallel, func(i int) answer {
		tc := msg.ToolCalls[i]
		name := tc.Function.Name
		reply := func(content string, result *models.ToolResult) answer {
			return answer{api.Message{Role: "tool", Content: content, ToolName: name, ToolCallID: tc.ID}, result}
		}
		tool, ok := tools[name]
		if !ok {
			return reply("error: unknown tool "+name, nil)
		}
		args, err := json.Marshal(tc.Function.Arguments)
		if err != nil {
			return reply("error: "+err.Error(), nil)
		}
		if show {
			pretty, _ := json.MarshalIndent(tc.Function.Arguments, "", "  ")
			utils.ToolCallPanel(fmt.Sprintf("🚀 Running tool %s with args:\n%s", name, pretty))
		}
		res, err := toolkit.SafeExecute(tool, name, args)
		result := &models.ToolResult{ToolName: name, ToolInput: string(args), Result: res}
		if err != nil {
			result.Error = err.Error()
			return reply("error: "+err.Error(), result)
		}
		if show {
			utils.ToolCallPanel(fmt.Sprintf("✅ Tool %s finished", name))
		}
		return reply(toolText(res), result)
	})
	out := []api.Message{{Role: "assistant", Content: msg.Content, ToolCalls: msg.ToolCalls}}
	var results []models.ToolResult
	for _, a := range answers {
		out = append(out, a.msg)
		if a.result != nil {
			results = append(results, *a.result)
		}
	}
	return out, results
}

// toolText is what the model reads of a tool's result.
func toolText(res interface{}) string {
	if text, ok := res.(string); ok {
		return text
	}
	data, err := json.Marshal(res)
	if err != nil {
		return fmt.Sprint(res)
	}
	return string(data)
}

func stopSentence(text string) bool {
	return strings.HasSuffix(text, ".") || strings.HasSuffix(text, "?") || strings.HasSuffix(text, "!") || strings.HasSuffix(text, "\n") || strings.HasSuffix(text, ":")
}

func (c *Client) prepareTools(toolsCall []toolkit.Tool) ([]api.Tool, map[string]toolkit.Tool, []string) {
	var apiTools []api.Tool
	maptools := make(map[string]toolkit.Tool)
	var names []string

	for _, tool := range toolsCall {
		tooname := tool.GetName()
		if strings.Contains(tooname, "_") {
			fmt.Printf("⚠️ Tool name '%s' contains underscores. It's recommended to use camelCase names for Ollama compatibility.\n", tooname)
			panic("Name Tool can not be Underscore")
		}
		for methodName := range tool.GetMethods() {
			// Get parameter schema
			params := tool.GetParameterStruct(methodName)

			// Extract properties and required fields
			propsMap, ok := params["properties"].(map[string]interface{})
			if !ok {
				fmt.Printf("⚠️ 'properties' is not a map[string]interface{} for method '%s'\n", methodName)
				continue
			}

			requiredFields := []string{}
			if req, ok := params["required"].([]string); ok {
				requiredFields = req
			}

			// Build properties map for Ollama,
			// in a fixed order: ToolPropertiesMap keeps insertion order, and a request
			// that changes on every call defeats the server's prompt cache.
			ollamaProps := api.NewToolPropertiesMap()

			for _, propName := range slices.Sorted(maps.Keys(propsMap)) {
				propObj, ok := propsMap[propName].(map[string]interface{})
				if !ok {
					fmt.Printf("⚠️ Property '%s' is not a map[string]interface{}\n", propName)
					continue
				}

				typeStr := "string"
				if t, ok := propObj["type"].(string); ok {
					typeStr = strings.ToLower(t)
				}

				description := ""
				if d, ok := propObj["description"].(string); ok {
					description = d
				}

				var enumVals []any
				if e, ok := propObj["enum"].([]interface{}); ok {
					enumVals = e
				}

				ollamaProps.Set(propName, api.ToolProperty{
					Type:        api.PropertyType([]string{typeStr}),
					Description: description,
					Enum:        enumVals,
				})
			}

			// Define parameters in the format expected by Ollama
			// Add the tool to the list
			apiTools = append(apiTools, api.Tool{
				Type: "function",
				Function: api.ToolFunction{
					Name:        methodName,
					Description: tool.GetDescriptionOfMethod(methodName),
					Parameters: api.ToolFunctionParameters{
						Type:       "object",
						Required:   requiredFields,
						Properties: ollamaProps,
					},
				},
			})

			maptools[methodName] = tool
			names = append(names, methodName)
		}
	}

	return apiTools, maptools, names
}

// mergeRequestParams copies provider-specific request parameters (num_ctx,
// num_gpu, repeat_penalty, ...) into the Ollama options map. Without it they
// would travel nested under "request_params", a key Ollama ignores, and a
// setting such as the context size would never reach the server.
func mergeRequestParams(opts map[string]interface{}, params map[string]interface{}) {
	delete(opts, "request_params")
	for k, v := range params {
		opts[k] = v
	}
}

// maxToolRounds caps how many times in a row the model may ask for tools
// before it has to answer.
const maxToolRounds = 32

// applyThink moves a "think" request parameter (true/false) out of the
// options map, where Ollama would ignore it, to the request field that turns
// a thinking model's reasoning on or off.
func applyThink(req *api.ChatRequest, opts map[string]interface{}) {
	v, ok := opts["think"]
	if !ok {
		return
	}
	delete(opts, "think")
	if b, ok := v.(bool); ok {
		req.Think = &api.ThinkValue{Value: b}
	}
}
