package agent

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/devalexandre/agno-golang/agno/guardrails"
	"github.com/devalexandre/agno-golang/agno/models"
	"github.com/devalexandre/agno-golang/agno/tools"
	"github.com/devalexandre/agno-golang/agno/tools/toolkit"
)

func lookups(n int) []tools.FunctionCall {
	calls := make([]tools.FunctionCall, n)
	for i := range calls {
		calls[i] = call("Ops_Lookup", `{"to":"bob","subject":"x"}`)
	}
	return calls
}

func TestToolCallLimitStopsTheToolsNotTheRun(t *testing.T) {
	for _, tc := range []struct{ limit, want int }{{2, 2}, {0, 6}, {6, 6}} {
		tool := newOpsTool(nil)
		a := newHITLAgent(t, &toolCallingModel{planned: lookups(6)}, tool, func(c *AgentConfig) { c.ToolCallLimit = tc.limit })
		// The limit is per run: the second one starts afresh.
		for run := 1; run <= 2; run++ {
			resp, err := a.Run("look bob up")
			if err != nil {
				t.Fatal(err)
			}
			if got := len(tool.called()); got != tc.want*run {
				t.Errorf("limit %d, run %d: %d calls executed in all, want %d", tc.limit, run, got, tc.want*run)
			}
			if refused := strings.Count(resp.TextContent, "tool call limit reached"); refused != 6-tc.want {
				t.Errorf("limit %d: the model saw %d refusals, want %d: %s", tc.limit, refused, 6-tc.want, resp.TextContent)
			}
		}
	}
}

// The calls made before a pause count after it, and the approved call, which
// was counted when the model asked for it, still runs.
func TestToolCallLimitSpansContinueRun(t *testing.T) {
	tool := newOpsTool(map[string][]toolkit.MethodOption{"Send": {toolkit.WithConfirmation()}})
	m := &loopingModel{calls: []tools.FunctionCall{
		call("Ops_Lookup", `{"to":"bob"}`), call("Ops_Send", `{"to":"bob"}`), call("Ops_Lookup", `{"to":"eve"}`),
	}}
	a := newHITLAgent(t, m, tool, func(c *AgentConfig) { c.ToolCallLimit = 2 })
	resp, err := a.Run("email bob")
	if err != nil {
		t.Fatal(err)
	}
	if err := resp.Requirements[0].Confirm(); err != nil {
		t.Fatal(err)
	}
	out, err := a.ContinueRun(context.Background(), &resp)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(tool.called(), " "); got != "lookup:bob send:bob:" {
		t.Errorf("calls executed: %s", got)
	}
	if n := len(out.ToolExecutions); n != 3 || !out.ToolExecutions[2].ToolCallError {
		t.Errorf("want 3 recorded calls, the last refused: %+v", out.ToolExecutions)
	}
}

// loopingModel makes one tool call per turn, counting the tool messages it was
// given to know where it is.
type loopingModel struct {
	toolCallingModel
	calls []tools.FunctionCall
}

func (m *loopingModel) Invoke(ctx context.Context, msgs []models.Message, opts ...models.Option) (*models.MessageResponse, error) {
	co := &models.CallOptions{}
	for _, o := range opts {
		o(co)
	}
	done := 0
	for _, msg := range msgs {
		if msg.Role == models.TypeToolRole {
			done++
		}
	}
	for _, fc := range m.calls[done:] {
		for _, tk := range co.ToolCall {
			if _, ok := tk.GetMethods()[fc.Name]; ok {
				_, _ = tk.Execute(fc.Name, []byte(fc.Arguments))
			}
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	return &models.MessageResponse{Role: "assistant", Model: "fake", Content: "done"}, nil
}

func TestRunResponseCarriesTheToolCalls(t *testing.T) {
	a := newHITLAgent(t, &toolCallingModel{planned: lookups(2)}, newOpsTool(nil), nil)
	resp, err := a.Run("look bob up")
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.ToolExecutions) != 2 {
		t.Fatalf("%d tool executions, want 2", len(resp.ToolExecutions))
	}
	te := resp.ToolExecutions[0]
	if te.ToolName != "Ops_Lookup" || te.ToolArgs["to"] != "bob" || te.ResultString() != "found bob" || te.IsPaused() {
		t.Errorf("tool execution: %+v", te)
	}
}

// Calls to a toolkit without HITL methods are part of the conversation the
// model resumes with.
func TestContinueRunKeepsTheCallsOfEveryToolkit(t *testing.T) {
	plain := newOpsTool(nil)
	guarded := &opsTool{Toolkit: toolkit.NewToolkit()}
	guarded.Name = "Mail"
	guarded.RegisterWithOptions("Send", "Send an email", guarded, guarded.Send, sendParams{}, toolkit.WithConfirmation())
	m := &toolCallingModel{planned: []tools.FunctionCall{
		call("Ops_Lookup", `{"to":"bob","subject":"x"}`), call("Mail_Send", `{"to":"bob","subject":"hi"}`),
	}}
	a := newHITLAgent(t, m, plain, func(c *AgentConfig) { c.Tools = append(c.Tools, guarded) })
	resp, err := a.Run("email bob")
	if err != nil {
		t.Fatal(err)
	}
	if err := resp.Requirements[0].Confirm(); err != nil {
		t.Fatal(err)
	}
	out, err := a.ContinueRun(context.Background(), &resp)
	if err != nil {
		t.Fatal(err)
	}
	if out.TextContent != "final: found bob | sent to bob" {
		t.Errorf("the model did not see both results: %q", out.TextContent)
	}
}

func TestRateLimitCountsEachUser(t *testing.T) {
	a := newHITLAgent(t, &toolCallingModel{}, newOpsTool(nil), func(c *AgentConfig) {
		c.UserID = "default-user"
		c.InputGuardrails = []Guardrail{guardrails.NewRateLimitGuardrail(1, time.Minute)}
	})
	for _, user := range []string{"ana", "bia"} {
		if _, err := a.Run("hi", WithUserID(user)); err != nil {
			t.Errorf("first request of %s: %v", user, err)
		}
	}
	if _, err := a.Run("hi"); err != nil {
		t.Errorf("first request of the agent's own user: %v", err)
	}
	if _, err := a.Run("hi", WithUserID("ana")); err == nil || !strings.Contains(err.Error(), "ana") {
		t.Errorf("second request of ana: err = %v, want a rate limit naming the user", err)
	}
}
