package agent

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/devalexandre/agno-golang/agno/guardrails"
	"github.com/devalexandre/agno-golang/agno/models"
	"github.com/devalexandre/agno-golang/agno/storage/sqlite"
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

// runModes are the ways of running an agent; each returns what the caller saw.
var runModes = map[string]func(a *Agent, in string) (string, models.RunResponse, error){
	"run": func(a *Agent, in string) (string, models.RunResponse, error) {
		r, err := a.Run(in)
		return r.TextContent, r, err
	},
	"options": func(a *Agent, in string) (string, models.RunResponse, error) {
		r, err := a.RunWithOptions(in)
		return r.TextContent, r, err
	},
	"stream": func(a *Agent, in string) (string, models.RunResponse, error) {
		var got strings.Builder
		r, err := a.RunStreamWithResponse(in, func(b []byte) error { got.Write(b); return nil })
		return got.String(), r, err
	},
}

// fixedModel always gives the same answer and records what it was asked.
type fixedModel struct {
	echoModel
	answer string
	asked  []string
}

func (m *fixedModel) Invoke(_ context.Context, msgs []models.Message, _ ...models.Option) (*models.MessageResponse, error) {
	for _, msg := range msgs {
		m.asked = append(m.asked, msg.Content)
	}
	return &models.MessageResponse{Role: "assistant", Content: m.answer}, nil
}

func (m *fixedModel) InvokeStream(ctx context.Context, msgs []models.Message, opts ...models.Option) error {
	co := &models.CallOptions{}
	for _, o := range opts {
		o(co)
	}
	r, _ := m.Invoke(ctx, msgs)
	half := len(r.Content) / 2 // split in the middle, as a provider would
	if err := co.StreamingFunc(ctx, []byte(r.Content[:half])); err != nil {
		return err
	}
	return co.StreamingFunc(ctx, []byte(r.Content[half:]))
}

func testSQLite(t *testing.T) *sqlite.SqliteStorage {
	t.Helper()
	path := filepath.Join(t.TempDir(), "a.db")
	db, err := sqlite.NewSqliteStorage(sqlite.SqliteStorageConfig{DBFile: &path, TableName: "agno_sessions"})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.CreateTables(context.Background()); err != nil {
		t.Fatal(err)
	}
	return db
}

func storedText(t *testing.T, a *Agent, db *sqlite.SqliteStorage) string {
	t.Helper()
	mem, release := a.shared.sessions.acquire(a.sessionID, a.userID)
	defer release()
	runs, err := db.GetRunsForSession(context.Background(), a.sessionID)
	if err != nil {
		t.Fatal(err)
	}
	out, err := json.Marshal([]interface{}{mem.history().messages, mem.runsCopy(), runs})
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestPIIIsMaskedEverywhere(t *testing.T) {
	const in, out = "john@example.com", "mary@example.com"
	for _, mode := range []guardrails.PIIMode{guardrails.PIIModeRedact, guardrails.PIIModeMask} {
		pii := guardrails.NewPIIDetectionGuardrail(guardrails.WithPIIMode(mode))
		for setup, cfg := range map[string]AgentConfig{
			"guardrails": {InputGuardrails: []Guardrail{pii}, OutputGuardrails: []Guardrail{pii}},
			"chain": {
				InputGuardrails:  []Guardrail{guardrails.NewChain("c", pii)},
				OutputGuardrails: []Guardrail{guardrails.NewChain("c", pii)},
			},
			"hooks": {PreRunHooks: GuardrailHooks(pii), PostRunHooks: GuardrailHooks(pii)},
		} {
			for name, run := range runModes {
				t.Run(string(mode)+"/"+setup+"/"+name, func(t *testing.T) {
					m := &fixedModel{answer: "write to " + out + " now"}
					db := testSQLite(t)
					cfg.Model, cfg.DB, cfg.SessionID, cfg.AddHistoryToMessages = m, db, "s", true
					a := isolationAgent(t, cfg)
					for i := 0; i < 2; i++ {
						seen, resp, err := run(a, "I am "+in+" ok")
						if err != nil {
							t.Fatal(err)
						}
						if !strings.HasPrefix(seen, "write to ") || !strings.HasSuffix(seen, " now") {
							t.Fatalf("the caller got %q", seen)
						}
						full, _ := json.Marshal(resp)
						if strings.Contains(seen+string(full), out) {
							t.Fatalf("output leaked: %q %s", seen, full)
						}
					}
					if asked := strings.Join(m.asked, "|"); strings.Contains(asked, in) || strings.Contains(asked, out) || !strings.Contains(asked, "I am ") {
						t.Fatalf("the model received %q", asked)
					}
					stored := storedText(t, a, db)
					if strings.Contains(stored, in) || strings.Contains(stored, out) || !strings.Contains(stored, "write to ") {
						t.Fatalf("stored %s", stored)
					}
				})
			}
		}
	}
}

func TestRejectedAnswerIsNotStored(t *testing.T) {
	for name, run := range runModes {
		t.Run(name, func(t *testing.T) {
			m := &fixedModel{answer: "the secret"}
			db := testSQLite(t)
			a := isolationAgent(t, AgentConfig{
				Model: m, DB: db, SessionID: "s", AddHistoryToMessages: true,
				OutputGuardrails: []Guardrail{guardrails.NewKeywordGuardrail([]string{"secret"})},
			})
			if seen, _, err := run(a, "first"); err == nil || seen != "" {
				t.Fatalf("got %q, %v", seen, err)
			}
			if s := storedText(t, a, db); strings.Contains(s, "first") || strings.Contains(s, "secret") {
				t.Fatalf("stored %s", s)
			}
			m.answer, m.asked = "fine", nil
			if _, _, err := run(a, "second"); err != nil {
				t.Fatal(err)
			}
			if asked := strings.Join(m.asked, "|"); strings.Contains(asked, "secret") {
				t.Fatalf("the model saw the rejected answer: %q", asked)
			}
			if s := storedText(t, a, db); !strings.Contains(s, "second") {
				t.Fatalf("approved exchange not stored: %s", s)
			}
		})
	}
}

func TestMaskedStructuredInputAndOutput(t *testing.T) {
	type contact struct {
		Name  string `json:"name"`
		Email string `json:"email"`
	}
	pii := guardrails.NewPIIDetectionGuardrail(guardrails.WithPIIMode(guardrails.PIIModeRedact))
	m := &fixedModel{answer: `{"name":"Mary","email":"mary@example.com"}`}
	a := isolationAgent(t, AgentConfig{
		Model: m, InputSchema: &contact{}, OutputSchema: &contact{}, ParseResponse: true,
		InputGuardrails: []Guardrail{pii}, OutputGuardrails: []Guardrail{pii},
	})
	r, err := a.Run(&contact{Name: "John", Email: "john@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := r.Output.(*contact); !ok || got.Name != "Mary" || got.Email != "[REDACTED_EMAIL]" {
		t.Errorf("output %+v", r.Output)
	}
	if asked := strings.Join(m.asked, "|"); strings.Contains(asked, "john@") || !strings.Contains(asked, "John") {
		t.Errorf("the model received %q", asked)
	}
}
