package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/devalexandre/agno-golang/agno/models"
)

// jsonModel answers with JSON naming what it was asked.
type jsonModel struct{}

func (jsonModel) Invoke(_ context.Context, msgs []models.Message, _ ...models.Option) (*models.MessageResponse, error) {
	asked := msgs[len(msgs)-1].Content
	data, _ := json.Marshal(map[string]string{"name": asked})
	return &models.MessageResponse{Role: "assistant", Content: "```json\n" + string(data) + "\n```"}, nil
}
func (jsonModel) AInvoke(context.Context, []models.Message, ...models.Option) (<-chan *models.MessageResponse, <-chan error) {
	return nil, nil
}
func (jsonModel) InvokeStream(context.Context, []models.Message, ...models.Option) error { return nil }
func (jsonModel) AInvokeStream(context.Context, []models.Message, ...models.Option) (<-chan *models.MessageResponse, <-chan error) {
	return nil, nil
}
func (jsonModel) GetID() string { return "json" }

type named struct {
	Name string `json:"name"`
}

// Concurrent runs of one agent each get their own answer, even with a pointer
// OutputSchema, which runs used to fill in place.
func TestRunAsGivesEachRunItsOwnValue(t *testing.T) {
	shared := &named{}
	a, err := NewAgent(AgentConfig{Context: context.Background(), Model: jsonModel{}, OutputSchema: shared})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			prompt := fmt.Sprintf("item %d", i)
			got, resp, err := RunAs[named](a, prompt)
			if err != nil {
				t.Error(err)
				return
			}
			if !strings.Contains(got.Name, prompt) {
				t.Errorf("run %q got %q", prompt, got.Name)
			}
			if resp.Output.(*named) == shared {
				t.Error("the run's output is the shared pointer")
			}
		})
	}
	wg.Wait()
	// The pointer is still filled, with one of the runs, for older callers.
	if !strings.Contains(shared.Name, "item ") {
		t.Fatalf("the shared pointer was not filled: %q", shared.Name)
	}
}

func TestRunAsChecksTheSchemaType(t *testing.T) {
	a, err := NewAgent(AgentConfig{Context: context.Background(), Model: jsonModel{}, OutputSchema: named{}})
	if err != nil {
		t.Fatal(err)
	}
	if got, _, err := RunAs[named](a, "x"); err != nil || !strings.Contains(got.Name, "x") {
		t.Fatalf("value schema: %q %v", got.Name, err)
	}
	if _, _, err := RunAs[struct{ Other int }](a, "x"); err == nil || !strings.Contains(err.Error(), "OutputSchema is agent.named") {
		t.Fatalf("a wrong type should fail before running: %v", err)
	}
}
