package client

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/devalexandre/agno-golang/agno/tools/toolkit"
)

// jsonSchemaTool has a schema that came from JSON, as an MCP tool does.
type jsonSchemaTool struct{ toolkit.Toolkit }

func (jsonSchemaTool) GetName() string                      { return "Parcels" }
func (jsonSchemaTool) GetDescription() string               { return "whole toolkit" }
func (jsonSchemaTool) GetDescriptionOfMethod(string) string { return "tracks a parcel" }
func (jsonSchemaTool) GetMethods() map[string]toolkit.Method {
	return map[string]toolkit.Method{"track": {}}
}
func (jsonSchemaTool) GetParameterStruct(string) map[string]interface{} {
	var s map[string]interface{}
	_ = json.Unmarshal([]byte(`{"type":"object","properties":{"code":{"type":"string"}},"required":["code"]}`), &s)
	return s
}

func TestToolDescriptionAndRequiredReachTheRequest(t *testing.T) {
	defs, _, _ := (&Client{}).buildOpenAITools([]toolkit.Tool{&jsonSchemaTool{}})
	b, err := json.Marshal(defs)
	if err != nil {
		t.Fatal(err)
	}
	if s := string(b); !strings.Contains(s, "tracks a parcel") || !strings.Contains(s, `"required":["code"]`) {
		t.Fatal(s)
	}
}
