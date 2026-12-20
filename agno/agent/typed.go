package agent

import (
	"fmt"

	"github.com/devalexandre/agno-golang/agno/models"
)

// RunAs runs the agent and returns its structured answer as a T, checked by
// the compiler, with the run response for the rest (messages, metrics,
// status). The agent's OutputSchema must be a T or a *T, with ParseResponse
// on. Each run gets its own T, so RunAs is safe to call concurrently on the
// same agent.
//
//	type Recipe struct {
//		Name  string   `json:"name"`
//		Steps []string `json:"steps"`
//	}
//	cook, _ := agent.NewAgent(agent.AgentConfig{Model: m, OutputSchema: Recipe{}, ParseResponse: true})
//	recipe, _, err := agent.RunAs[Recipe](cook, "A quick pasta")
func RunAs[T any](a *Agent, prompt string, opts ...interface{}) (T, models.RunResponse, error) {
	var zero T
	if err := schemaIs[T](a); err != nil {
		return zero, models.RunResponse{}, err
	}
	resp, err := a.Run(prompt, opts...)
	if err != nil {
		return zero, resp, err
	}
	switch out := resp.Output.(type) {
	case *T:
		if out == nil {
			break
		}
		return *out, resp, nil
	case T:
		return out, resp, nil
	}
	if resp.Status == models.RunStatusPaused {
		return zero, resp, nil // no answer yet: continue the run first
	}
	return zero, resp, fmt.Errorf("RunAs: the run returned %T, not %T", resp.Output, zero)
}

// schemaIs checks that the agent's OutputSchema is a T or a *T.
func schemaIs[T any](a *Agent) error {
	switch a.outputSchema.(type) {
	case T, *T:
		if !a.parseResponse {
			return fmt.Errorf("RunAs: the agent does not parse its answer: set ParseResponse")
		}
		return nil
	}
	var zero T
	return fmt.Errorf("RunAs: the agent's OutputSchema is %T, not %T or *%T", a.outputSchema, zero, zero)
}
