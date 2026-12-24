package gemini

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/devalexandre/agno-golang/agno/models"
	"github.com/devalexandre/agno-golang/agno/tools"
	"github.com/devalexandre/agno-golang/agno/tools/toolkit"
	"github.com/devalexandre/agno-golang/agno/utils"
	"google.golang.org/genai"
)

// Client represents the Gemini API client
type Client struct {
	model       string
	apiKey      string
	genaiClient *genai.Client
	options     models.ClientOptions
}

// NewClient creates a new Gemini client
func NewClient(options ...models.OptionClient) (*Client, error) {
	opts := models.ClientOptions{}
	for _, option := range options {
		option(&opts)
	}

	if opts.ID == "" {
		opts.ID = "gemini-2.0-flash"
	}

	ctx := context.Background()

	// Vertex AI backend: configured via ClientParams (set by the vertexai package).
	// Uses Application Default Credentials (ADC) — project/location, no API key.
	if useVertex, _ := opts.ClientParams["vertex"].(bool); useVertex {
		project, _ := opts.ClientParams["project"].(string)
		location, _ := opts.ClientParams["location"].(string)
		if project == "" {
			return nil, fmt.Errorf("vertexai: project is required")
		}
		if location == "" {
			location = "us-central1"
		}
		client, err := genai.NewClient(ctx, &genai.ClientConfig{
			Backend:     genai.BackendVertexAI,
			Project:     project,
			Location:    location,
			HTTPClient:  opts.HTTPClient,
			HTTPOptions: genai.HTTPOptions{BaseURL: opts.BaseURL},
		})
		if err != nil {
			return nil, fmt.Errorf("failed to create Vertex AI client: %w", err)
		}
		return &Client{model: opts.ID, genaiClient: client, options: opts}, nil
	}

	apiKey := opts.APIKey
	if apiKey == "" {
		apiKey = os.Getenv("GEMINI_API_KEY")
		if apiKey == "" {
			return nil, fmt.Errorf("GEMINI_API_KEY is not set")
		}
	}

	client, err := genai.NewClient(ctx, &genai.ClientConfig{
		APIKey:      apiKey,
		Backend:     genai.BackendGeminiAPI,
		HTTPClient:  opts.HTTPClient,
		HTTPOptions: genai.HTTPOptions{BaseURL: opts.BaseURL},
	})
	if err != nil {
		return nil, fmt.Errorf("failed to create Gemini client: %w", err)
	}

	return &Client{
		model:       opts.ID,
		apiKey:      apiKey,
		genaiClient: client,
		options:     opts,
	}, nil
}

// maxToolRounds caps how many times in a row the model may ask for tools
// before it must answer in text.
const maxToolRounds = 32

// request is what a call sends: the conversation, its settings and the tools
// the model may call.
type request struct {
	contents []*genai.Content
	config   *genai.GenerateContentConfig
	tools    map[string]toolkit.Tool
	options  *models.CallOptions
	show     bool
}

func (c *Client) newRequest(ctx context.Context, messages []models.Message, options []models.Option) *request {
	callOptions := models.DefaultCallOptions()
	for _, opt := range options {
		opt(callOptions)
	}
	declarations, tools, _ := c.prepareTools(callOptions.ToolCall)

	var system *genai.Content
	for _, msg := range messages {
		if msg.Role == models.TypeSystemRole {
			system = &genai.Content{Parts: []*genai.Part{{Text: msg.Content}}}
		}
	}
	config := &genai.GenerateContentConfig{
		SystemInstruction: system,
		Temperature:       callOptions.Temperature,
		TopP:              callOptions.TopP,
		FrequencyPenalty:  callOptions.FrequencyPenalty,
		PresencePenalty:   callOptions.PresencePenalty,
	}
	if callOptions.MaxTokens != nil {
		config.MaxOutputTokens = int32(*callOptions.MaxTokens)
	}
	if len(declarations) > 0 {
		// AUTO: the model calls tools while it needs them, then answers.
		config.Tools = []*genai.Tool{{FunctionDeclarations: declarations}}
		config.ToolConfig = &genai.ToolConfig{
			FunctionCallingConfig: &genai.FunctionCallingConfig{Mode: genai.FunctionCallingConfigModeAuto},
		}
	}
	contents := toContents(removeSystemMessage(messages))
	if debug, _ := ctx.Value(models.DebugKey).(bool); debug {
		text := "[Gemini] model=" + c.model
		if system != nil {
			text += "\n[System Instruction]\n" + system.Parts[0].Text
		}
		if n := len(contents); n > 0 && len(contents[n-1].Parts) > 0 {
			text += "\n[Prompt]\n" + contents[n-1].Parts[0].Text
		}
		utils.DebugPanel(text)
	}
	show, _ := ctx.Value(models.ShowToolsCallKey).(bool)
	return &request{contents: contents, config: config, tools: tools, options: callOptions, show: show}
}

// answerCalls runs the calls of a model turn and adds the turn and the
// answers to the conversation: the model turn as the model sent it (thought
// signatures included, which Gemini requires back), then one function
// response for each call. After the last allowed round the tools are taken
// away, so the model answers in text.
func (r *request) answerCalls(turn *genai.Content, calls []*genai.FunctionCall, round int) []models.ToolResult {
	type answer struct {
		part   *genai.Part
		result models.ToolResult
	}
	answers := toolkit.RunCalls(len(calls), r.options.ParallelToolCalls, func(i int) answer {
		call := calls[i]
		args, _ := json.Marshal(call.Args)
		result := models.ToolResult{ToolName: call.Name, ToolInput: string(args)}
		reply := func(response map[string]any) answer {
			return answer{&genai.Part{FunctionResponse: &genai.FunctionResponse{ID: call.ID, Name: call.Name, Response: response}}, result}
		}
		tool, ok := r.tools[call.Name]
		if !ok {
			result.Error = fmt.Sprintf("tool %q not found", call.Name)
			return reply(map[string]any{"error": result.Error})
		}
		if r.show {
			utils.ToolCallPanel(fmt.Sprintf("🚀 Running tool %s with args: %s", call.Name, args))
		}
		res, err := toolkit.SafeExecute(tool, call.Name, args)
		if err != nil {
			// The model reads the error and can explain it or try another way.
			result.Error = err.Error()
			return reply(map[string]any{"error": err.Error()})
		}
		result.Result = res
		if r.show {
			utils.ToolCallPanel(fmt.Sprintf("✅ Tool %s finished", call.Name))
		}
		return reply(map[string]any{"output": jsonValue(res)})
	})

	if turn.Role == "" {
		turn.Role = genai.RoleModel
	}
	responses := &genai.Content{Role: genai.RoleUser}
	results := make([]models.ToolResult, len(answers))
	for i, a := range answers {
		responses.Parts = append(responses.Parts, a.part)
		results[i] = a.result
	}
	r.contents = append(r.contents, turn, responses)
	if round+1 >= maxToolRounds {
		r.config.Tools, r.config.ToolConfig = nil, nil
	}
	return results
}

// jsonValue turns a tool result into a value the API can carry.
func jsonValue(v interface{}) any {
	if s, ok := v.(string); ok {
		return s
	}
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	var out any
	if json.Unmarshal(data, &out) != nil {
		return string(data)
	}
	return out
}

// CreateChatCompletion asks the model and runs the tools it calls, round after
// round, until it answers in text.
func (c *Client) CreateChatCompletion(ctx context.Context, messages []models.Message, options ...models.Option) (*CompletionResponse, error) {
	r := c.newRequest(ctx, messages, options)
	var calls []tools.ToolCall
	var results []models.ToolResult
	for round := 0; ; round++ {
		resp, err := c.genaiClient.Models.GenerateContent(ctx, c.model, r.contents, r.config)
		if err != nil {
			return nil, err
		}
		fcalls := resp.FunctionCalls()
		if len(fcalls) == 0 || len(resp.Candidates) == 0 || resp.Candidates[0].Content == nil {
			out := buildCompletionResponse(c.model, resp)
			out.Choices[0].Message.ToolCalls = calls
			out.Choices[0].Message.ToolResults = results
			return out, nil
		}
		calls = append(calls, toToolCalls(fcalls)...)
		results = append(results, r.answerCalls(resp.Candidates[0].Content, fcalls, round)...)
	}
}

// StreamChatCompletion streams the answer as it is written. When the model
// calls tools, they run and the model goes on, streaming the text of every
// round. Reasoning the model shares (thought parts) streams inside <think>
// tags.
func (c *Client) StreamChatCompletion(ctx context.Context, messages []models.Message, options ...models.Option) error {
	r := c.newRequest(ctx, messages, options)
	send := func(text string) error {
		if r.options.StreamingFunc == nil || text == "" {
			return nil
		}
		return r.options.StreamingFunc(ctx, []byte(text))
	}
	thinking := false
	for round := 0; ; round++ {
		turn := &genai.Content{Role: genai.RoleModel}
		var fcalls []*genai.FunctionCall
		for chunk, err := range c.genaiClient.Models.GenerateContentStream(ctx, c.model, r.contents, r.config) {
			if err != nil {
				return err
			}
			if len(chunk.Candidates) == 0 || chunk.Candidates[0].Content == nil {
				continue
			}
			for _, part := range chunk.Candidates[0].Content.Parts {
				turn.Parts = append(turn.Parts, part)
				switch {
				case part.FunctionCall != nil:
					fcalls = append(fcalls, part.FunctionCall)
				case part.Thought && part.Text != "":
					text := part.Text
					if !thinking {
						thinking, text = true, "<think>"+text
					}
					if err := send(text); err != nil {
						return err
					}
				case part.Text != "":
					text := part.Text
					if thinking {
						thinking, text = false, "</think>"+text
					}
					if err := send(text); err != nil {
						return err
					}
				}
			}
		}
		if len(fcalls) == 0 {
			break
		}
		r.answerCalls(turn, fcalls, round)
	}
	if thinking {
		return send("</think>")
	}
	return nil
}

// toToolCalls reports the calls the model made, in the shape of the other
// providers.
func toToolCalls(calls []*genai.FunctionCall) []tools.ToolCall {
	out := make([]tools.ToolCall, len(calls))
	for i, call := range calls {
		args, _ := json.Marshal(call.Args)
		out[i] = tools.ToolCall{ID: call.ID, Type: "function", Function: tools.FunctionCall{Name: call.Name, Arguments: string(args)}}
	}
	return out
}

// noSignature stands for the thought signature of a function call that is
// replayed from agno messages, which do not carry the original one (a run
// resumed by ContinueRun, history of another provider). Gemini 3 answers 400
// ("Function call is missing a thought_signature") when the first call of a
// turn has none, and accepts this value in its place.
const noSignature = "skip_thought_signature_validator"

// toContents turns the conversation into Gemini contents. The assistant is the
// "model" role; its tool calls become function calls, and the tool messages
// that answer them become function responses, together in one user turn.
func toContents(messages []models.Message) []*genai.Content {
	var contents []*genai.Content
	names := map[string]string{} // tool call ID -> tool name
	for _, msg := range messages {
		switch msg.Role {
		case models.TypeToolRole:
			name, id := "", ""
			if msg.ToolCallID != nil {
				id = *msg.ToolCallID
				name = names[id]
			}
			if name == "" {
				// Without its call the answer can only be read as text.
				contents = append(contents, &genai.Content{Role: genai.RoleUser, Parts: []*genai.Part{{Text: msg.Content}}})
				continue
			}
			part := &genai.Part{FunctionResponse: &genai.FunctionResponse{ID: id, Name: name, Response: map[string]any{"output": msg.Content}}}
			if n := len(contents); n > 0 && contents[n-1].Role == genai.RoleUser && contents[n-1].Parts[0].FunctionResponse != nil {
				contents[n-1].Parts = append(contents[n-1].Parts, part)
			} else {
				contents = append(contents, &genai.Content{Role: genai.RoleUser, Parts: []*genai.Part{part}})
			}
			continue
		case models.TypeAssistantRole:
			parts := []*genai.Part{}
			if msg.Content != "" {
				parts = append(parts, &genai.Part{Text: msg.Content})
			}
			for i, tc := range msg.ToolCalls {
				var args map[string]any
				_ = json.Unmarshal([]byte(tc.Function.Arguments), &args)
				names[tc.ID] = tc.Function.Name
				part := &genai.Part{FunctionCall: &genai.FunctionCall{ID: tc.ID, Name: tc.Function.Name, Args: args}}
				if i == 0 {
					part.ThoughtSignature = []byte(noSignature)
				}
				parts = append(parts, part)
			}
			if len(parts) == 0 {
				parts = append(parts, &genai.Part{Text: ""})
			}
			contents = append(contents, &genai.Content{Role: genai.RoleModel, Parts: parts})
			continue
		}
		parts := make([]*genai.Part, 0, 1)
		if msg.Content != "" {
			parts = append(parts, &genai.Part{Text: msg.Content})
		}
		parts = append(parts, mediaParts(msg)...)
		if len(parts) == 0 {
			// Keep the turn even when empty, so role alternation is preserved.
			parts = append(parts, &genai.Part{Text: msg.Content})
		}
		contents = append(contents, &genai.Content{Role: genai.RoleUser, Parts: parts})
	}
	return contents
}

func (c *Client) prepareTools(toolsCall []toolkit.Tool) ([]*genai.FunctionDeclaration, map[string]toolkit.Tool, []string) {
	var functionDeclarations []*genai.FunctionDeclaration
	maptools := make(map[string]toolkit.Tool)
	var names []string

	for _, tool := range toolsCall {
		for methodName := range tool.GetMethods() {

			// Get the function schema already generated in the toolkit
			params := tool.GetParameterStruct(methodName)

			propsMap, ok := params["properties"].(map[string]interface{})
			if !ok {
				fmt.Printf("⚠️ params['properties'] is not a map[string]interface{}\n")
				continue
			}

			schema := &genai.Schema{
				Type:       genai.TypeObject,
				Properties: make(map[string]*genai.Schema),
				Required:   []string{},
			}

			// Extract required properties
			var requiredProps []string
			if requiredArr, ok := params["required"].([]string); ok {
				requiredProps = requiredArr
			}

			// Map all properties
			for propName, propValue := range propsMap {
				propObj, ok := propValue.(map[string]interface{})
				if !ok {
					fmt.Printf("⚠️ propObj is not map[string]interface{} for field '%s'\n", propName)
					continue
				}

				typeStr := "string"
				if typeVal, ok := propObj["type"].(string); ok {
					typeStr = strings.ToLower(typeVal)
				}

				description := ""
				if descVal, ok := propObj["description"].(string); ok {
					description = descVal
				}

				fieldSchema := &genai.Schema{
					Type:        parseSchemaType(typeStr),
					Description: description,
				}

				// Special handling for arrays
				if typeStr == "array" {
					if itemsValRaw, ok := propObj["items"]; ok {
						if itemsVal, ok := itemsValRaw.(map[string]interface{}); ok {
							if itemTypeVal, ok := itemsVal["type"].(string); ok {
								fieldSchema.Items = &genai.Schema{
									Type: parseSchemaType(strings.ToLower(itemTypeVal)),
								}
							}
						} else {
							fmt.Printf("⚠️ Missing 'items' for array field '%s'\n", propName)
							continue
						}
					}
				}

				schema.Properties[propName] = fieldSchema
				schema.Required = requiredProps

			}

			// Create the final function declaration
			functionDeclarations = append(functionDeclarations, &genai.FunctionDeclaration{
				Name:        methodName,
				Description: tool.GetDescription(),
				Parameters:  schema,
			})

			maptools[methodName] = tool

			names = append(names, methodName)
		}
	}

	return functionDeclarations, maptools, names
}

// Maps schema types to Gemini API types
func parseSchemaType(typeStr string) genai.Type {
	// Normalize to lowercase
	switch strings.ToLower(typeStr) {
	case "string":
		return genai.TypeString
	case "integer":
		return genai.TypeInteger
	case "number":
		return genai.TypeNumber
	case "boolean":
		return genai.TypeBoolean
	case "array":
		return genai.TypeArray
	case "object":
		return genai.TypeObject
	default:
		return genai.TypeString
	}
}

// Builds completion response
func buildCompletionResponse(model string, resp *genai.GenerateContentResponse) *CompletionResponse {
	return &CompletionResponse{
		ID:      resp.ResponseID,
		Object:  "chat.completion",
		Created: 0,
		Model:   model,
		Choices: []Choices{{
			Index: 0,
			Message: models.MessageResponse{
				Model:   model,
				Role:    string(models.TypeAssistantRole),
				Content: resp.Text(),
			},
			FinishReason: "stop",
		}},
	}
}

func removeSystemMessage(messages []models.Message) []models.Message {
	var filteredMessages []models.Message
	for _, msg := range messages {
		if msg.Role != models.TypeSystemRole {
			filteredMessages = append(filteredMessages, msg)
		}
	}
	return filteredMessages
}
