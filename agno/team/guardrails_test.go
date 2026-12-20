package team

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/devalexandre/agno-golang/agno/agent"
	"github.com/devalexandre/agno-golang/agno/guardrails"
	"github.com/devalexandre/agno-golang/agno/models"
	"github.com/devalexandre/agno-golang/agno/storage"
	"github.com/devalexandre/agno-golang/agno/tools"
	"github.com/devalexandre/agno-golang/agno/tools/toolkit"
)

// spyModel answers with a fixed text and records what it was asked. Members run
// concurrently in async mode, but each has a model of its own.
type spyModel struct {
	memberModel
	asked []string
}

func (m *spyModel) Invoke(_ context.Context, msgs []models.Message, _ ...models.Option) (*models.MessageResponse, error) {
	for _, msg := range msgs {
		m.asked = append(m.asked, msg.Content)
	}
	return &models.MessageResponse{Role: "assistant", Content: m.answer}, nil
}

// spyStorage keeps what the team saved.
type spyStorage struct {
	storage.Storage
	saved string
}

func (s *spyStorage) Read(string, *string) (interface{}, error) { return nil, nil }
func (s *spyStorage) Upsert(v interface{}) (interface{}, error) {
	b, err := json.Marshal(v)
	s.saved = string(b)
	return v, err
}

type spies struct {
	leader, member *spyModel
	store          *spyStorage
}

func (s spies) asked() string {
	return strings.Join(append(append([]string{}, s.leader.asked...), s.member.asked...), "|")
}

func guardedTeam(t *testing.T, answer string, cfg TeamConfig) (*Team, spies) {
	t.Helper()
	s := spies{
		leader: &spyModel{memberModel: memberModel{answer: answer}},
		member: &spyModel{memberModel: memberModel{answer: answer}},
		store:  &spyStorage{},
	}
	a, err := agent.NewAgent(agent.AgentConfig{Name: "member", Model: s.member})
	if err != nil {
		t.Fatal(err)
	}
	cfg.Context, cfg.Name, cfg.SessionID = context.Background(), "desk", "s"
	cfg.Model, cfg.Members, cfg.Storage = s.leader, []*agent.Agent{a}, s.store
	return NewTeam(cfg), s
}

var teamModes = map[string]TeamConfig{
	"route":       {Mode: RouteMode},
	"coordinate":  {Mode: CoordinateMode},
	"collaborate": {Mode: CollaborateMode},
	"async":       {Mode: CollaborateMode, Async: true},
}

func TestTeamGuardrailsMaskPII(t *testing.T) {
	redact := guardrails.NewPIIDetectionGuardrail(guardrails.WithPIIMode(guardrails.PIIModeRedact))
	for name, cfg := range teamModes {
		for _, stream := range []bool{false, true} {
			cfg.InputGuardrails, cfg.OutputGuardrails = []guardrails.Guardrail{redact}, []guardrails.Guardrail{redact}
			tm, s := guardedTeam(t, "write to mary@example.com", cfg)
			var seen string
			var err error
			if stream {
				err = tm.RunStream("I am john@example.com", func(b []byte) error { seen += string(b); return nil })
			} else {
				var r models.RunResponse
				r, err = tm.Run("I am john@example.com")
				full, _ := json.Marshal(r)
				if strings.Contains(string(full), "mary@") {
					t.Errorf("%s: response leaks: %s", name, full)
				}
				seen = r.TextContent
			}
			if err != nil || seen != "write to [REDACTED_EMAIL]" {
				t.Errorf("%s stream=%v: got %q, %v", name, stream, seen, err)
			}
			if asked := s.asked(); strings.Contains(asked, "john@") || len(s.leader.asked) == 0 || len(s.member.asked) == 0 {
				t.Errorf("%s stream=%v: models received %q", name, stream, asked)
			}
			if saved := s.store.saved; strings.Contains(saved, "@example.com") || !strings.Contains(saved, "I am [REDACTED_EMAIL]") {
				t.Errorf("%s stream=%v: stored %s", name, stream, saved)
			}
		}
	}
}

func TestTeamGuardrailsReject(t *testing.T) {
	keyword := []guardrails.Guardrail{guardrails.NewKeywordGuardrail([]string{"forbidden"})}
	for name, cfg := range teamModes {
		cfg.InputGuardrails, cfg.OutputGuardrails = keyword, nil
		tm, s := guardedTeam(t, "ok", cfg)
		r, err := tm.Run("forbidden")
		if _, ok := guardrails.AsCheckError(err); !ok || r.Status != models.RunStatusError {
			t.Errorf("%s: input: %+v %v", name, r, err)
		}
		if s.asked() != "" || s.store.saved != "" {
			t.Errorf("%s: rejected input was used: %q %s", name, s.asked(), s.store.saved)
		}

		cfg.InputGuardrails, cfg.OutputGuardrails = nil, keyword
		tm, s = guardedTeam(t, "a forbidden answer", cfg)
		r, err = tm.Run("hi")
		if _, ok := guardrails.AsCheckError(err); !ok || r.Status != models.RunStatusError || r.TextContent != "" {
			t.Errorf("%s: output: %+v %v", name, r, err)
		}
		if err := tm.RunStream("hi", func(b []byte) error { t.Errorf("%s: streamed %q", name, b); return nil }); err == nil {
			t.Errorf("%s: stream accepted a forbidden answer", name)
		}
		if s.store.saved != "" {
			t.Errorf("%s: stored %s", name, s.store.saved)
		}
	}
}

func TestTeamGuardrailsApplyToContinuedRuns(t *testing.T) {
	rt := &refundTool{Toolkit: toolkit.NewToolkit()}
	rt.Name = "Billing"
	rt.RegisterWithOptions("Refund", "Refund an order", rt, rt.Refund, refundParams{}, toolkit.WithConfirmation())
	billing, err := agent.NewAgent(agent.AgentConfig{
		Name:  "billing",
		Model: &memberModel{planned: &tools.FunctionCall{Name: "Billing_Refund", Arguments: `{"order":"42"}`}, answer: "done"},
		Tools: []toolkit.Tool{rt},
	})
	if err != nil {
		t.Fatal(err)
	}
	run := func(out guardrails.Guardrail) (models.RunResponse, *spyModel, error) {
		leader := &spyModel{memberModel: memberModel{answer: "told mary@example.com"}}
		tm := NewTeam(TeamConfig{
			Context: context.Background(), Name: "desk", Model: leader, Members: []*agent.Agent{billing},
			InputGuardrails:  []guardrails.Guardrail{guardrails.NewPIIDetectionGuardrail(guardrails.WithPIIMode(guardrails.PIIModeRedact))},
			OutputGuardrails: []guardrails.Guardrail{out},
		})
		resp, err := tm.Run("refund john@example.com")
		if err != nil || resp.Status != models.RunStatusPaused {
			t.Fatalf("expected a pause: %s %v", resp.Status, err)
		}
		if err := resp.Requirements[0].Confirm(); err != nil {
			t.Fatal(err)
		}
		resp, err = tm.ContinueRun(context.Background(), &resp)
		return resp, leader, err
	}

	resp, leader, err := run(guardrails.NewPIIDetectionGuardrail(guardrails.WithPIIMode(guardrails.PIIModeRedact)))
	if err != nil || resp.TextContent != "told [REDACTED_EMAIL]" {
		t.Errorf("got %q, %v", resp.TextContent, err)
	}
	if asked := strings.Join(leader.asked, "|"); strings.Contains(asked, "john@") {
		t.Errorf("the leader received %q", asked)
	}
	if resp, _, err = run(guardrails.NewPIIDetectionGuardrail()); err == nil || resp.Status != models.RunStatusError || resp.TextContent != "" {
		t.Errorf("rejected answer returned: %+v %v", resp, err)
	}
}

// thinkingModel adds a thought to its answer.
type thinkingModel struct{ memberModel }

func (*thinkingModel) Invoke(context.Context, []models.Message, ...models.Option) (*models.MessageResponse, error) {
	return &models.MessageResponse{Role: "assistant", Content: "ok", Thinking: "ask mary@example.com"}, nil
}

func TestTeamGuardrailsRedactTheThinkingOfTheMember(t *testing.T) {
	a, err := agent.NewAgent(agent.AgentConfig{Name: "member", Model: &thinkingModel{}})
	if err != nil {
		t.Fatal(err)
	}
	for _, gs := range [][]guardrails.Guardrail{nil, {guardrails.NewPIIDetectionGuardrail()}} {
		r, err := NewTeam(TeamConfig{
			Context: context.Background(), Name: "desk", Mode: RouteMode, Model: &thinkingModel{}, Members: []*agent.Agent{a}, OutputGuardrails: gs,
		}).Run("hi")
		if err != nil {
			t.Fatal(err)
		}
		want := "ask mary@example.com"
		if gs != nil {
			want = "ask [REDACTED_EMAIL]"
		}
		if got := r.Messages[0].Thinking; got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}
