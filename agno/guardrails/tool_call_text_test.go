package guardrails

import (
	"context"
	"testing"
)

func toolCall(arguments interface{}) map[string]interface{} {
	return map[string]interface{}{"tool_name": "Shell.Run", "method_name": "Run", "arguments": arguments}
}

func TestDefaultToolGuardrailsReadTheArguments(t *testing.T) {
	for name, tc := range map[string]struct {
		arguments interface{}
		rejected  bool
	}{
		"dangerous value":        {map[string]interface{}{"command": "cat /etc/shadow"}, true},
		"nested dangerous value": {map[string]interface{}{"steps": []interface{}{"ls", map[string]interface{}{"sql": "DROP TABLE users"}}}, true},
		"harmless":               {map[string]interface{}{"command": "ls", "n": 3.0, "x": nil}, false},
		// The name of a parameter is not a leaked credential.
		"parameter called token": {map[string]interface{}{"token": "abc", "password": "x"}, false},
	} {
		err := NewChain("tools", NewDefaultToolGuardrails()...).Check(context.Background(), toolCall(tc.arguments))
		if (err != nil) != tc.rejected {
			t.Errorf("%s: err = %v, want rejected = %v", name, err, tc.rejected)
		}
	}
}

func TestExtractTextKeepsTextFieldsFirst(t *testing.T) {
	if text, _ := ExtractText(map[string]interface{}{"content": "hi", "tool_name": "t", "arguments": "secret"}); text != "hi" {
		t.Errorf("text = %q, want the content field", text)
	}
	if text, ok := ExtractText(map[string]interface{}{"arguments": "x"}); ok {
		t.Errorf("a map that is not a tool call gave %q", text)
	}
}
