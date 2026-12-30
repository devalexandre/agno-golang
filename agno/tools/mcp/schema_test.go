package mcp_test

import (
	"context"
	"slices"
	"testing"

	"github.com/devalexandre/agno-golang/agno/tools/toolkit"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The model must get the description and the required list the server declared.
func TestToolKeepsDescriptionAndRequired(t *testing.T) {
	srv := mcp.NewServer(&mcp.Implementation{Name: "fake", Version: "1"}, nil)
	schema := map[string]any{
		"type":       "object",
		"properties": map[string]any{"code": map[string]any{"type": "string"}},
		"required":   []string{"code"},
	}
	h := func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{}, nil
	}
	srv.AddTool(&mcp.Tool{Name: "track", Description: "Tracks a parcel", InputSchema: schema}, h)
	srv.AddTool(&mcp.Tool{Name: "bare", InputSchema: schema}, h)
	st, ct := mcp.NewInMemoryTransports()
	ss, err := srv.Connect(context.Background(), st, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ss.Close() })
	tool := connectTool(t, "Parcels", ct)

	if got := tool.GetDescriptionOfMethod("track"); got != "Tracks a parcel" {
		t.Errorf("description: %q", got)
	}
	if got := tool.GetDescriptionOfMethod("bare"); got != "MCP integration for bare" {
		t.Errorf("fallback: %q", got)
	}
	if got := toolkit.RequiredParams(tool.GetParameterStruct("track")); !slices.Equal(got, []string{"code"}) {
		t.Errorf("required: %v", got)
	}
}
