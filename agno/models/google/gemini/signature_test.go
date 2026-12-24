package gemini

import (
	"testing"

	"github.com/devalexandre/agno-golang/agno/models"
	"github.com/devalexandre/agno-golang/agno/tools"
)

// Gemini 3 answers 400 when the first function call of a turn has no thought
// signature, and agno messages do not carry the original one.
func TestReplayedCallsHaveASignature(t *testing.T) {
	id1, id2 := "a", "b"
	contents := toContents([]models.Message{
		{Role: models.TypeUserRole, Content: "refund"},
		{Role: models.TypeAssistantRole, ToolCalls: []tools.ToolCall{
			{ID: id1, Function: tools.FunctionCall{Name: "lookup", Arguments: `{}`}},
			{ID: id2, Function: tools.FunctionCall{Name: "refund", Arguments: `{}`}},
		}},
		{Role: models.TypeToolRole, Content: "1", ToolCallID: &id1},
		{Role: models.TypeToolRole, Content: "2", ToolCallID: &id2},
	})
	parts := contents[1].Parts
	if string(parts[0].ThoughtSignature) != "skip_thought_signature_validator" {
		t.Errorf("first call: signature %q", parts[0].ThoughtSignature)
	}
	if len(parts[1].ThoughtSignature) != 0 {
		t.Errorf("only the first call of a turn is signed; second has %q", parts[1].ThoughtSignature)
	}
}
