package eval

import (
	"testing"

	"github.com/devalexandre/agno-golang/agno/models"
)

func TestReliabilityEvalReadsToolExecutions(t *testing.T) {
	result, err := (&ReliabilityEval{
		AgentResponse: &models.RunResponse{
			Messages:       []models.Message{{Role: models.TypeAssistantRole, Content: "50"}},
			ToolExecutions: []*models.ToolExecution{{ToolName: "multiply", ToolArgs: map[string]interface{}{"a": 10, "b": 5}}},
		},
		ExpectedToolCalls:         []string{"multiply"},
		ExpectedToolCallArguments: map[string][]map[string]interface{}{"multiply": {{"a": 10}}},
	}).Run()
	if err != nil {
		t.Fatal(err)
	}
	if !result.Passed() {
		t.Errorf("result: %+v", result)
	}
}
