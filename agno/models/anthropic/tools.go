package anthropic

import (
	"encoding/json"
	"fmt"
	"regexp"

	sdk "github.com/anthropics/anthropic-sdk-go"
	"github.com/devalexandre/agno-golang/agno/models"
)

// maxToolRounds bounds the tool-use loop, as in the other providers.
const maxToolRounds = 32

// invalidIDChars are the characters the API rejects in a tool_use ID.
var invalidIDChars = regexp.MustCompile(`[^a-zA-Z0-9_-]`)

// toolTurn converts an assistant message and the tool messages right after it
// into the blocks of the assistant turn and of the user turn that answers it.
//
// The API requires every tool_use to be answered in the next turn, and every
// tool_result to have its tool_use. A call without an answer is left out, and
// an answer without its call is sent as text.
func toolTurn(m models.Message, results []models.Message) (assistant, answers []sdk.ContentBlockParamUnion) {
	if m.Content != "" {
		assistant = append(assistant, sdk.NewTextBlock(m.Content))
	}
	answered := map[string]bool{}
	for _, r := range results {
		if r.ToolCallID != nil && *r.ToolCallID != "" {
			answered[*r.ToolCallID] = true
		}
	}
	called := map[string]bool{}
	for _, tc := range m.ToolCalls {
		if !answered[tc.ID] || called[tc.ID] {
			continue
		}
		called[tc.ID] = true
		input := map[string]any{}
		_ = json.Unmarshal([]byte(tc.Function.Arguments), &input)
		if input == nil { // the arguments were "null"
			input = map[string]any{}
		}
		assistant = append(assistant, sdk.NewToolUseBlock(invalidIDChars.ReplaceAllString(tc.ID, "_"), input, tc.Function.Name))
	}
	var texts []sdk.ContentBlockParamUnion
	for _, r := range results {
		if r.ToolCallID != nil && called[*r.ToolCallID] {
			called[*r.ToolCallID] = false // one answer per call
			answers = append(answers, sdk.NewToolResultBlock(invalidIDChars.ReplaceAllString(*r.ToolCallID, "_"), r.Content, false))
			continue
		}
		texts = append(texts, userBlocks(r)...)
	}
	// tool_result blocks come first in the turn.
	return assistant, append(answers, texts...)
}

// toolText is what the model reads of a tool's result: text as it is, anything
// else as JSON, so that json tags apply (a `json:"-"` field stays out).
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
