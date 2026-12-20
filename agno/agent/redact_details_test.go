package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/devalexandre/agno-golang/agno/guardrails"
	"github.com/devalexandre/agno-golang/agno/models"
	"github.com/devalexandre/agno-golang/agno/tools"
	"github.com/devalexandre/agno-golang/agno/tools/toolkit"
)

type mailParams struct {
	To string `json:"to" description:"Recipient" required:"true"`
}

// mailer records the recipients it really got.
type mailer struct {
	toolkit.Toolkit
	sent []string
}

func (m *mailer) Send(p mailParams) (interface{}, error) {
	m.sent = append(m.sent, p.To)
	return map[string]string{"sent_to": p.To}, nil
}

func newMailer(opts ...toolkit.MethodOption) *mailer {
	m := &mailer{Toolkit: toolkit.NewToolkit()}
	m.Name, m.Description = "Mail", "mail"
	m.RegisterWithOptions("Send", "Send a mail", m, m.Send, mailParams{}, opts...)
	return m
}

// mailModel thinks about an address and returns a call to the mail tool, raw or
// executed as the real clients do.
type mailModel struct {
	echoModel
	execute bool
	results []string // tool results the model received
}

func (m *mailModel) Invoke(ctx context.Context, msgs []models.Message, opts ...models.Option) (*models.MessageResponse, error) {
	last := msgs[len(msgs)-1]
	if last.Role == models.TypeToolRole {
		m.results = append(m.results, last.Content)
		return &models.MessageResponse{Role: "assistant", Content: "done", Thinking: "sent to mary@example.com"}, nil
	}
	call := tools.ToolCall{ID: "c1", Type: "function", Function: tools.FunctionCall{Name: "Mail_Send", Arguments: `{"to":"mary@example.com"}`}}
	if !m.execute {
		return &models.MessageResponse{Role: "assistant", Thinking: "mail mary@example.com", ToolCalls: []tools.ToolCall{call}}, nil
	}
	co := &models.CallOptions{}
	for _, o := range opts {
		o(co)
	}
	for _, t := range co.ToolCall {
		if _, ok := t.GetMethods()[call.Function.Name]; ok {
			if _, err := t.Execute(call.Function.Name, json.RawMessage(call.Function.Arguments)); err != nil {
				return nil, err
			}
		}
	}
	return &models.MessageResponse{Role: "assistant", Content: "done", Thinking: "sent to mary@example.com"}, nil
}

func TestThinkingAndToolsAreRedacted(t *testing.T) {
	const secret = "mary@example.com"
	for _, mode := range []guardrails.PIIMode{guardrails.PIIModeRedact, guardrails.PIIModeBlock} {
		pii := guardrails.NewPIIDetectionGuardrail(guardrails.WithPIIMode(mode))
		for setup, cfg := range map[string]AgentConfig{
			"guardrails": {OutputGuardrails: []Guardrail{pii}},
			"hooks":      {PostRunHooks: GuardrailHooks(pii)},
		} {
			for _, kind := range []string{"raw call", "executed call", "confirmed call"} {
				if kind == "raw call" && mode == guardrails.PIIModeBlock {
					continue // the tool result is the answer, so it is rejected
				}
				t.Run(string(mode)+"/"+setup+"/"+kind, func(t *testing.T) {
					var opts []toolkit.MethodOption
					switch kind {
					case "executed call":
						opts = append(opts, toolkit.WithShowResult())
					case "confirmed call":
						opts = append(opts, toolkit.WithConfirmation())
					}
					if kind == "executed call" && mode == guardrails.PIIModeBlock {
						t.Skip("a shown result is part of the answer, so it is rejected")
					}
					mail, db := newMailer(opts...), testSQLite(t)
					m := &mailModel{execute: kind != "raw call"}
					cfg.Model, cfg.DB, cfg.SessionID, cfg.AddHistoryToMessages = m, db, "s", true
					cfg.Tools = []toolkit.Tool{mail}
					a := isolationAgent(t, cfg)
					resp, err := a.Run("write to her")
					if kind == "confirmed call" && err == nil {
						if !resp.IsPaused() || resp.Requirements[0].ToolExecution.ToolArgs["to"] != secret {
							t.Fatalf("a person must see what they approve: %+v", resp)
						}
						if err := resp.Requirements[0].Confirm(); err != nil {
							t.Fatal(err)
						}
						resp, err = a.ContinueRun(context.Background(), &resp)
					}
					if err != nil {
						t.Fatal(err)
					}
					if len(mail.sent) != 1 || mail.sent[0] != secret {
						t.Fatalf("the tool received %v", mail.sent)
					}
					if kind == "confirmed call" && (len(m.results) != 1 || !strings.Contains(m.results[0], secret)) {
						t.Errorf("the model received %v", m.results)
					}
					full, _ := json.Marshal(resp)
					if strings.Contains(string(full), secret) || !strings.Contains(string(full), "[REDACTED_EMAIL]") {
						t.Errorf("response %s", full)
					}
					if s := storedText(t, a, db); strings.Contains(s, secret) {
						t.Errorf("stored %s", s)
					}
				})
			}
		}
	}
}
