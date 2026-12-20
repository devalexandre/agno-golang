package agent

import (
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/devalexandre/agno-golang/agno/guardrails"
	"github.com/devalexandre/agno-golang/agno/models"
)

// printed returns what PrintResponse wrote to the terminal.
func printed(t *testing.T, a *Agent, prompt string, stream bool) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = stdout }()
	out := make(chan string)
	go func() {
		b, _ := io.ReadAll(r)
		out <- string(b)
	}()
	a.PrintResponse(prompt, stream, false)
	w.Close()
	return <-out
}

func TestPrintResponseAppliesGuardrails(t *testing.T) {
	redact := guardrails.NewPIIDetectionGuardrail(guardrails.WithPIIMode(guardrails.PIIModeRedact))
	for _, stream := range []bool{false, true} {
		m := &fixedModel{answer: "write mary@example.com"}
		a := isolationAgent(t, AgentConfig{Model: m, InputGuardrails: []Guardrail{redact}, OutputGuardrails: []Guardrail{redact}})
		out := printed(t, a, "from john@example.com", stream)
		if strings.Contains(out, "@example.com") || strings.Count(out, "[REDACTED_EMAIL]") != 2 {
			t.Errorf("stream=%v: printed %s", stream, out)
		}
		if asked := strings.Join(m.asked, "|"); strings.Contains(asked, "john@") {
			t.Errorf("stream=%v: the model received %q", stream, asked)
		}

		keyword := guardrails.NewKeywordGuardrail([]string{"forbidden"})
		m = &fixedModel{answer: "unused"}
		a = isolationAgent(t, AgentConfig{Model: m, InputGuardrails: []Guardrail{keyword}})
		if out := printed(t, a, "forbidden", stream); !strings.Contains(out, "input validation failed") || len(m.asked) != 0 {
			t.Errorf("stream=%v: printed %s, asked %v", stream, out, m.asked)
		}

		m = &fixedModel{answer: "a forbidden answer"}
		a = isolationAgent(t, AgentConfig{Model: m, OutputGuardrails: []Guardrail{keyword}})
		if out := printed(t, a, "hi", stream); !strings.Contains(out, "output validation failed") || strings.Contains(out, "a forbidden answer") {
			t.Errorf("stream=%v: printed %s", stream, out)
		}
	}
}

func TestPrintResponseRunsHooks(t *testing.T) {
	for _, stream := range []bool{false, true} {
		var order []string
		a := isolationAgent(t, AgentConfig{
			Model: &fixedModel{answer: "the answer"},
			PreHooks: []func(context.Context, interface{}) error{func(context.Context, interface{}) error {
				order = append(order, "pre")
				return nil
			}},
			PostHooks: []func(context.Context, *models.RunResponse) error{func(_ context.Context, r *models.RunResponse) error {
				order = append(order, "post:"+r.TextContent)
				return errors.New("hook error")
			}},
		})
		out := printed(t, a, "hi", stream)
		if got := strings.Join(order, ","); got != "pre,post:the answer" || !strings.Contains(out, "hook error") {
			t.Errorf("stream=%v: order %q, printed %s", stream, got, out)
		}
	}
}

// The end of the answer is buffered, in case it is the start of a tag.
func TestPrintResponseStreamShowsTheWholeAnswer(t *testing.T) {
	for answer, want := range map[string][]string{
		"the whole answer":              {"the whole answer"},
		"short":                         {"short"},
		"1 <thin":                       {"1 <thin"},
		"<think>idea</think>the answer": {"idea", "the answer"},
		"<think>unfinished thought":     {"unfinished thought"},
	} {
		out := printed(t, isolationAgent(t, AgentConfig{Model: &fixedModel{answer: answer}}), "hi", true)
		for _, w := range want {
			if !strings.Contains(out, w) {
				t.Errorf("%q: %q missing from %s", answer, w, out)
			}
		}
	}
}
