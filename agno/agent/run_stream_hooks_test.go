package agent

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/devalexandre/agno-golang/agno/guardrails"
	"github.com/devalexandre/agno-golang/agno/models"
)

// Both ways of running the agent must apply the same checks, in the same order.
func TestHooksAndGuardrailsRunInEveryMode(t *testing.T) {
	var order []string
	step := func(name string) { order = append(order, name) }
	a := isolationAgent(t, AgentConfig{
		PreHooks: []func(context.Context, interface{}) error{func(context.Context, interface{}) error { step("pre"); return nil }},
		PreRunHooks: []Hook{HookFunc(func(_ context.Context, args *HookArgs) error {
			step("pre-run:" + args.Metadata["k"].(string))
			args.Input.Content = "rewritten"
			return nil
		})},
		InputGuardrails: []Guardrail{guardFunc(func(v interface{}) error { step("in:" + v.(string)); return nil })},
		OutputGuardrails: []Guardrail{guardFunc(func(v interface{}) error {
			step("out:" + v.(models.RunResponse).TextContent)
			return nil
		})},
		PostHooks: []func(context.Context, *models.RunResponse) error{func(_ context.Context, r *models.RunResponse) error {
			step("post")
			r.TextContent += "!"
			return nil
		}},
		PostRunHooks: []Hook{HookFunc(func(context.Context, *HookArgs) error { step("post-run"); return nil })},
	})
	want := []string{"pre", "pre-run:v", "in:rewritten", "out:rewritten", "post", "post-run"}
	meta := WithMetadata(map[string]interface{}{"k": "v"})
	for name, run := range map[string]func() (models.RunResponse, error){
		"run":    func() (models.RunResponse, error) { return a.Run("original", meta) },
		"stream": func() (models.RunResponse, error) { return a.RunStreamWithResponse("original", nil, meta) },
	} {
		order = nil
		r, err := run()
		if err != nil || r.TextContent != "rewritten!" {
			t.Errorf("%s: %q %v", name, r.TextContent, err)
		}
		if !reflect.DeepEqual(order, want) {
			t.Errorf("%s: got %v, want %v", name, order, want)
		}
	}
}

func TestInputGuardrailStopsStreamBeforeTheModel(t *testing.T) {
	blocked := errors.New("blocked")
	a := isolationAgent(t, AgentConfig{
		AddHistoryToMessages: true,
		InputGuardrails: []Guardrail{guardFunc(func(v interface{}) error {
			if strings.Contains(v.(string), "attack") {
				return blocked
			}
			return nil
		})},
	})
	called := false
	err := a.RunStream("attack", func([]byte) error { called = true; return nil })
	if !errors.Is(err, blocked) || called {
		t.Fatalf("err=%v, streamed=%v", err, called)
	}
	if r := mustRun(t, a, "next"); r.TextContent != "next" {
		t.Fatalf("blocked input reached the history: %q", r.TextContent)
	}
}

func TestOutputGuardrailHoldsStreamedText(t *testing.T) {
	blocked := errors.New("blocked")
	a := isolationAgent(t, AgentConfig{OutputGuardrails: []Guardrail{guardFunc(func(v interface{}) error {
		if strings.Contains(v.(models.RunResponse).TextContent, "secret") {
			return blocked
		}
		return nil
	})}})
	var got strings.Builder
	fn := func(b []byte) error { got.Write(b); return nil }
	if err := a.RunStream("secret", fn); !errors.Is(err, blocked) || got.Len() != 0 {
		t.Fatalf("err=%v, leaked %q", err, got.String())
	}
	if err := a.RunStream("fine", fn); err != nil || got.String() != "fine" {
		t.Fatalf("err=%v, streamed %q", err, got.String())
	}
}

func guardFunc(check func(data interface{}) error) Guardrail {
	return &GuardrailFunc{Name: "test", CheckFunc: func(_ context.Context, data interface{}) error { return check(data) }}
}

// The guardrails shipped with the library must be able to read the response.
func TestBuiltInGuardrailsInspectTheOutput(t *testing.T) {
	for _, g := range []Guardrail{
		guardrails.NewKeywordGuardrail([]string{"forbidden"}),
		guardrails.NewPIIDetectionGuardrail(),
	} {
		a := isolationAgent(t, AgentConfig{OutputGuardrails: []Guardrail{g}})
		const text = "forbidden: mail john@example.com"
		if _, err := a.Run(text); err == nil {
			t.Errorf("%s: Run returned a forbidden answer", g.GetName())
		}
		if err := a.RunStream(text, nil); err == nil {
			t.Errorf("%s: RunStream returned a forbidden answer", g.GetName())
		}
		if _, err := a.Run("fine"); err != nil {
			t.Errorf("%s: %v", g.GetName(), err)
		}
	}
}
