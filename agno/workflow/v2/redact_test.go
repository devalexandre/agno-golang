package v2

import (
	"strings"
	"testing"

	"github.com/devalexandre/agno-golang/agno/models"
)

// hider hides one word from the input.
type hider struct{ word string }

func (hider) Run(interface{}, ...interface{}) (models.RunResponse, error) {
	return models.RunResponse{}, nil
}
func (hider) RunStream(string, func([]byte) error) error { return nil }
func (hider) GetName() string                            { return "hider" }
func (h hider) RedactInput(s string) string              { return strings.ReplaceAll(s, h.word, "*") }

func TestRedactInputReachesEveryStep(t *testing.T) {
	step := func(word string) *Step { return &Step{Name: word, Agent: hider{word}} }
	fn := ExecutorFunc(func(*StepInput) (*StepOutput, error) { return nil, nil })
	list := func(s ...interface{}) []interface{} { return s }
	w := NewWorkflow(WithWorkflowSteps([]interface{}{
		fn,
		step("a1"),
		&Steps{StepList: list(step("b2"))},
		&Loop{Steps: list(step("c3"), &Parallel{Steps: list(step("d4"))})},
		&Condition{Then: list(step("e5")), Else: list(step("f6"))},
		&Router{Routes: map[string][]interface{}{"x": list(step("g7"))}, DefaultRoute: list(step("h8"))},
	}))
	if got := w.RedactInput("a1 b2 c3 d4 e5 f6 g7 h8 keep"); got != "* * * * * * * * keep" {
		t.Errorf("got %q", got)
	}
	if got := NewWorkflow(WithWorkflowSteps([]*Step{step("a1")})).RedactInput("a1 b2"); got != "* b2" {
		t.Errorf("got %q", got)
	}
	if got := NewWorkflow(WithWorkflowSteps(fn)).RedactInput("a1"); got != "a1" {
		t.Errorf("got %q", got)
	}
}
