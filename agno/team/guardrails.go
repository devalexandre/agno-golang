package team

import (
	"context"
	"fmt"

	"github.com/devalexandre/agno-golang/agno/guardrails"
	"github.com/devalexandre/agno-golang/agno/models"
)

// checkInput runs the input guardrails of the team and returns the prompt, which
// they may have rewritten.
func (t *Team) checkInput(ctx context.Context, prompt string) (string, error) {
	in := guardrails.NewInput(prompt)
	err := guardrails.RunInputData(ctx, t.inputGuardrails, in, func() interface{} { return in.Content })
	if err != nil {
		return "", fmt.Errorf("input validation failed: %w", err)
	}
	return in.Content, nil
}

// checkOutput runs the output guardrails of the team on the final answer and
// returns the response, which they may have rewritten. A rejected answer is not
// part of the returned response.
func (t *Team) checkOutput(ctx context.Context, resp models.RunResponse) (models.RunResponse, error) {
	out := guardrails.NewOutput(resp.TextContent)
	err := guardrails.RunOutputData(ctx, t.outputGuardrails, out, func() interface{} {
		r := resp
		r.TextContent = out.Content
		return r
	})
	if err != nil {
		return models.RunResponse{}, fmt.Errorf("output validation failed: %w", err)
	}
	// In route mode the messages belong to the response of the member.
	resp.RedactDetails(func(text string) string { return guardrails.RedactText(t.outputGuardrails, text) })
	for i := range resp.Messages {
		if resp.Messages[i].Content == resp.TextContent {
			resp.Messages[i].Content = out.Content
		}
	}
	resp.TextContent = out.Content
	return resp, nil
}

// baseContext is the context of the team, which every run derives from.
func (t *Team) baseContext() context.Context {
	if t.ctx == nil {
		return context.Background()
	}
	return t.ctx
}
