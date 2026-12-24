package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync/atomic"

	"github.com/devalexandre/agno-golang/agno/guardrails"
	"github.com/devalexandre/agno-golang/agno/models"
	"github.com/devalexandre/agno-golang/agno/tools/toolkit"
)

// ErrToolCallLimit is the error a tool call gets once the run has used its
// AgentConfig.ToolCallLimit. It goes back to the model, which can still answer
// with what it has.
var ErrToolCallLimit = errors.New("tool call limit reached")

// toolBudget counts the tool calls of one run. Calls may run in parallel.
type toolBudget struct {
	limit int64 // 0 means no limit
	used  atomic.Int64
}

// take spends one call, or fails when none is left.
func (b *toolBudget) take() error {
	if n := b.used.Add(1); b.limit > 0 && n > b.limit {
		b.used.Add(-1)
		return fmt.Errorf("%w (%d per run): this call was not executed; do not call more tools and answer with the results you already have", ErrToolCallLimit, b.limit)
	}
	return nil
}

// runTool is the outermost wrapper of every tool of a run: it enforces the
// tool call limit and records the calls for the RunResponse and ContinueRun.
type runTool struct {
	toolkit.Tool
	agent *Agent
}

// Unwrap returns the wrapped tool.
func (t *runTool) Unwrap() toolkit.Tool { return t.Tool }

// Execute runs the call when the run still has budget for it.
func (t *runTool) Execute(methodName string, input json.RawMessage) (interface{}, error) {
	m := t.Tool.GetMethods()[methodName]
	if err := t.agent.toolBudget.take(); err != nil {
		t.agent.currentHITL().record(methodName, input, m, nil, err)
		return nil, err
	}
	// A tool that panics is recorded too, as the error the model receives.
	result, err := toolkit.SafeExecute(t.Tool, methodName, input)
	if !errors.Is(err, errRunPaused) {
		t.agent.currentHITL().record(methodName, input, m, result, err)
	}
	return result, err
}

// record adds a finished call to the invocation. It is a no-op outside of one.
func (r *hitlRecorder) record(methodName string, input json.RawMessage, m toolkit.Method, result interface{}, err error) {
	if r == nil {
		return
	}
	te := newToolExecution(methodName, input, m)
	te.RequiresConfirmation, te.RequiresUserInput, te.ExternalExecutionRequired = false, false, false
	res := formatToolValue(result)
	if err != nil {
		res = fmt.Sprintf("Error executing tool: %v", err)
		te.ToolCallError = true
	}
	te.Result = &res
	te.StopAfterToolCall = m.StopAfterCall && !errors.Is(err, ErrToolCallLimit)
	r.mu.Lock()
	r.executed = append(r.executed, te)
	r.mu.Unlock()
}

// calls returns the calls recorded so far.
func (r *hitlRecorder) calls() []*models.ToolExecution {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]*models.ToolExecution(nil), r.executed...)
}

// bindRunTools wraps the tools of a run copy. See runTool.
func (a *Agent) bindRunTools() {
	a.toolBudget = &toolBudget{limit: int64(max(a.toolCallLimit, 0))}
	for i, t := range a.tools {
		if t != nil {
			a.tools[i] = &runTool{Tool: t, agent: a}
		}
	}
}

// withRunIdentity puts the run's user, ID and session where guardrails look for
// them. A run ID the caller put in AgentConfig.Context is kept, with everything
// counted under it: it may group several runs.
func (a *Agent) withRunIdentity(ctx context.Context, runID string) context.Context {
	if a.userID != "" {
		ctx = context.WithValue(ctx, guardrails.UserIDKey, a.userID)
	}
	if id, ok := ctx.Value(guardrails.RunIDKey).(string); ok && id != "" {
		return ctx
	}
	ctx = context.WithValue(ctx, guardrails.RunIDKey, runID)
	return context.WithValue(ctx, guardrails.SessionIDKey, a.sessionID)
}
