package agent

import (
	"context"
	"strings"
	"time"

	"github.com/devalexandre/agno-golang/agno/models"
	"github.com/devalexandre/agno-golang/agno/utils"
)

// runWithStreaming executes the agent with streaming UI and returns the response
func (a *Agent) runWithStreaming(prompt string, messages []models.Message) (*models.MessageResponse, error) {
	start := time.Now()

	// Show prompt
	utils.PromptPanel(prompt)

	// Start streaming panel for thinking and response
	contentChan := utils.StartSimplePanel(nil, start, true) // Always use markdown for CLI

	live := utils.NewLiveWriter(contentChan)
	var fullResponse strings.Builder

	callOptions := []models.Option{
		models.WithTools(a.tools),
		models.WithStreamingFunc(func(ctx context.Context, chunk []byte) error {
			fullResponse.Write(chunk)
			live.Write(string(chunk))
			return nil
		}),
	}
	if len(a.modelOptions) > 0 {
		callOptions = append(callOptions, a.modelOptions...)
	}

	err := a.model.InvokeStream(a.ctx, messages, callOptions...)
	live.End()

	// Wait until the panel is on the screen.
	utils.ClosePanel(contentChan)

	if err != nil {
		return nil, err
	}

	// Construct response object
	return &models.MessageResponse{
		Model:   a.model.GetID(), // Assuming GetID exists or we use a.model.ID if available
		Role:    "assistant",
		Content: fullResponse.String(),
		// Note: We might miss some metrics here as InvokeStream doesn't return them directly
	}, nil
}
