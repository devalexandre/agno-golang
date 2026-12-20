package a2aserver

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/devalexandre/agno-golang/agno/a2a"
	"github.com/devalexandre/agno-golang/agno/agent"
	"github.com/devalexandre/agno-golang/agno/guardrails"
	"github.com/devalexandre/agno-golang/agno/models"
	"github.com/devalexandre/agno-golang/agno/os/component"
	"github.com/devalexandre/agno-golang/agno/os/internal/hitltest"
	"github.com/devalexandre/agno-golang/agno/team"
	v2 "github.com/devalexandre/agno-golang/agno/workflow/v2"
)

// okModel records its input and answers "ok".
type okModel struct {
	hitltest.Model
	asked *string
}

func (m okModel) Invoke(_ context.Context, msgs []models.Message, _ ...models.Option) (*models.MessageResponse, error) {
	*m.asked += msgs[len(msgs)-1].Content
	return &models.MessageResponse{Role: "assistant", Content: "ok"}, nil
}

func post(t *testing.T, url, method string, params any) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.Post(url, "application/json", bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func stored(t *testing.T, s *Server, c component.Component) (string, *TaskRecord) {
	t.Helper()
	recs, _, total, err := s.Store().List(context.Background(), TaskQuery{ComponentID: c.ID(), Kind: c.Kind()})
	if err != nil || total != 1 {
		t.Fatalf("%d tasks, %v", total, err)
	}
	b, _ := json.Marshal(recs)
	return string(b), recs[0]
}

func TestTaskHistoryHidesWhatGuardrailsHide(t *testing.T) {
	const card = 4111111111111111
	secrets := []string{"john@example.com", "mary@example.com", "ann@example.com", fmt.Sprint(card)}
	params := map[string]any{"message": map[string]any{"messageId": "m", "role": "ROLE_USER", "parts": []any{
		map[string]any{"text": "I am john@example.com"},
		map[string]any{"data": map[string]any{"list": []any{"mary@example.com", 7, true}, "card": card}},
		map[string]any{"url": "https://x.test/?u=ann@example.com", "filename": "ann@example.com.pdf"},
	}}}
	for mode, state := range map[guardrails.PIIMode]a2a.TaskState{
		guardrails.PIIModeRedact: a2a.StateCompleted,
		guardrails.PIIModeBlock:  a2a.StateFailed,
		"":                       a2a.StateCompleted, // no guardrail
	} {
		var asked string
		var gs []agent.Guardrail
		if mode != "" {
			gs = append(gs, guardrails.NewPIIDetectionGuardrail(guardrails.WithPIIMode(mode)))
		}
		ag, err := agent.NewAgent(agent.AgentConfig{Context: context.Background(), Name: "a", Model: okModel{asked: &asked}, InputGuardrails: gs})
		if err != nil {
			t.Fatal(err)
		}
		step, err := v2.NewStep(v2.WithName("s"), v2.WithAgent(ag), v2.WithMaxRetries(0))
		if err != nil {
			t.Fatal(err)
		}
		for _, comp := range []component.Component{
			component.FromAgent(ag),
			component.FromTeam(team.NewTeam(team.TeamConfig{
				Context: context.Background(), Name: "t", Model: okModel{asked: &asked}, Members: []*agent.Agent{ag}, InputGuardrails: gs,
			})),
			component.FromWorkflow(v2.NewWorkflow(v2.WithWorkflowName("w"), v2.WithWorkflowSteps([]*v2.Step{step}))),
		} {
			for _, method := range []string{a2a.MethodSendMessage, a2a.MethodSendStreamingMessage} {
				t.Run(fmt.Sprintf("%s/%s/%s", mode, comp.Kind(), method), func(t *testing.T) {
					asked = ""
					srv, err := New(component.NewRegistry(comp), nil)
					if err != nil {
						t.Fatal(err)
					}
					ts := httptest.NewServer(srv)
					defer ts.Close()
					url := ts.URL + "/a2a/" + comp.Kind().Plural() + "/" + comp.ID()
					body := post(t, url, method, params)
					text, rec := stored(t, srv, comp)
					body += post(t, url, a2a.MethodListTasks, map[string]any{})
					if rec.Task.Status.State != state {
						t.Fatalf("state %s: %s", rec.Task.Status.State, text)
					}
					for _, secret := range secrets {
						if hidden := !strings.Contains(text+body+asked, secret); hidden != (mode != "") {
							t.Errorf("%s hidden=%v\nstored %s\nreplies %s\nasked %s", secret, hidden, text, body, asked)
						}
					}
					if mode != "" && (!strings.Contains(text, "I am [REDACTED_EMAIL]") || !strings.Contains(text, `["[REDACTED_EMAIL]",7,true]`)) {
						t.Errorf("stored %s", text)
					}
				})
			}
		}
	}
}

// The answer to a paused task is redacted in the history, but reaches the run.
func TestContinuedTaskHistoryIsRedacted(t *testing.T) {
	ag, files, err := hitltest.NewAgent("cleaner")
	if err != nil {
		t.Fatal(err)
	}
	comp := redactingComponent{component.FromAgent(ag)}
	srv, err := New(component.NewRegistry(comp), nil)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv)
	defer ts.Close()
	c := a2a.NewClient(ts.URL + "/a2a/agents/" + comp.ID())
	ctx := context.Background()
	res, err := c.SendMessage(ctx, "delete /tmp/x", a2a.SendOptions{})
	if err != nil || !res.IsInputRequired() {
		t.Fatalf("%+v %v", res, err)
	}
	// Nothing to continue with: the message is only stored.
	if _, err := c.SendMessage(ctx, "ask john@example.com", a2a.SendOptions{TaskID: res.TaskID}); err != nil {
		t.Fatal(err)
	}
	reqs := res.Data.(map[string]any)["requirements"].([]any)
	reqs[0].(map[string]any)["confirmation"] = true
	done, err := c.SendMessage(ctx, "yes, mary@example.com", a2a.SendOptions{TaskID: res.TaskID, Data: map[string]any{"requirements": reqs}})
	if err != nil || !done.IsCompleted() || len(files.Deleted()) != 1 {
		t.Fatalf("%+v %v", done, err)
	}
	if text, _ := stored(t, srv, comp); strings.Contains(text, "@example.com") || !strings.Contains(text, "ask [REDACTED_EMAIL]") || !strings.Contains(text, "yes, [REDACTED_EMAIL]") {
		t.Errorf("stored %s", text)
	}
}

type redactingComponent struct{ *component.AgentComponent }

func (redactingComponent) RedactInput(text string) string {
	return guardrails.NewPIIDetectionGuardrail().Redact(text)
}
