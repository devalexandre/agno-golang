// Masks personal data before it reaches the model and before the answer reaches
// the caller. It uses a model that echoes the prompt, so no API key is needed.
package main

import (
	"context"
	"fmt"
	"log"

	"github.com/devalexandre/agno-golang/agno/agent"
	"github.com/devalexandre/agno-golang/agno/guardrails"
	"github.com/devalexandre/agno-golang/agno/models"
)

// echoModel answers with what it received and adds an email of its own.
type echoModel struct{}

func (echoModel) answer(msgs []models.Message) string {
	return fmt.Sprintf("You said %q. Write to support@example.com.", msgs[len(msgs)-1].Content)
}

func (m echoModel) Invoke(_ context.Context, msgs []models.Message, _ ...models.Option) (*models.MessageResponse, error) {
	return &models.MessageResponse{Role: "assistant", Model: "echo", Content: m.answer(msgs)}, nil
}

func (m echoModel) InvokeStream(ctx context.Context, msgs []models.Message, opts ...models.Option) error {
	call := &models.CallOptions{}
	for _, o := range opts {
		o(call)
	}
	return call.StreamingFunc(ctx, []byte(m.answer(msgs)))
}

func (echoModel) AInvoke(context.Context, []models.Message, ...models.Option) (<-chan *models.MessageResponse, <-chan error) {
	return nil, nil
}

func (echoModel) AInvokeStream(context.Context, []models.Message, ...models.Option) (<-chan *models.MessageResponse, <-chan error) {
	return nil, nil
}

func (echoModel) GetID() string { return "echo" }

func main() {
	redact := guardrails.NewPIIDetectionGuardrail(guardrails.WithPIIMode(guardrails.PIIModeRedact))
	ag, err := agent.NewAgent(agent.AgentConfig{
		Context:          context.Background(),
		Name:             "Support",
		Model:            echoModel{},
		InputGuardrails:  []agent.Guardrail{redact},
		OutputGuardrails: []agent.Guardrail{redact},
	})
	if err != nil {
		log.Fatal(err)
	}

	const message = "my email is john@example.com"

	// WithOnInput reports the checked input: the text that is safe to store.
	onInput := agent.WithOnInput(func(input string) { fmt.Println("to store:", input) })

	resp, err := ag.Run(message, onInput)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("run:     ", resp.TextContent)

	// The stream is held until the output guardrails have rewritten the answer.
	_, err = ag.RunStreamWithResponse(message, func(chunk []byte) error {
		fmt.Println("stream:  ", string(chunk))
		return nil
	}, onInput)
	if err != nil {
		log.Fatal(err)
	}
}
