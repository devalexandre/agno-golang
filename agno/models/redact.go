package models

import (
	"github.com/devalexandre/agno-golang/agno/guardrails"
	"github.com/devalexandre/agno-golang/agno/tools"
)

// RedactDetails applies redact to what comes with the answer of a run: the
// thinking of the model and the arguments and results of the tool calls. The
// answer itself is not changed. The details are copied first, because a run may
// share them with other responses.
func (r *RunResponse) RedactDetails(redact func(string) string) {
	if r.Messages != nil {
		messages := make([]Message, len(r.Messages))
		for i, m := range r.Messages {
			m.Thinking = redact(m.Thinking)
			m.ToolCalls = RedactToolCalls(m.ToolCalls, redact)
			messages[i] = m
		}
		r.Messages = messages
	}
	if r.ToolExecutions != nil {
		executions := make([]*ToolExecution, len(r.ToolExecutions))
		for i, te := range r.ToolExecutions {
			executions[i] = te.redacted(redact)
		}
		r.ToolExecutions = executions
	}
	if r.Requirements != nil {
		requirements := make([]*RunRequirement, len(r.Requirements))
		for i, req := range r.Requirements {
			if req != nil {
				c := *req
				c.ToolExecution = c.ToolExecution.redacted(redact)
				c.ConfirmationNote = redact(c.ConfirmationNote)
				c.ExternalExecutionResult = redactResult(c.ExternalExecutionResult, redact)
				req = &c
			}
			requirements[i] = req
		}
		r.Requirements = requirements
	}
}

// RedactToolCalls returns a copy of calls with redacted arguments.
func RedactToolCalls(calls []tools.ToolCall, redact func(string) string) []tools.ToolCall {
	if calls == nil {
		return nil
	}
	out := make([]tools.ToolCall, len(calls))
	for i, call := range calls {
		call.Function.Arguments = guardrails.RedactJSON(redact, call.Function.Arguments)
		out[i] = call
	}
	return out
}

func (t *ToolExecution) redacted(redact func(string) string) *ToolExecution {
	if t == nil {
		return nil
	}
	c := *t
	c.ToolArgs, _ = guardrails.RedactValue(redact, t.ToolArgs).(map[string]interface{})
	c.Result = redactResult(t.Result, redact)
	c.ConfirmationNote = redact(t.ConfirmationNote)
	c.UserInputSchema = nil
	for _, f := range t.UserInputSchema {
		if f != nil {
			field := *f
			field.Description = redact(f.Description)
			field.Value = guardrails.RedactValue(redact, f.Value)
			f = &field
		}
		c.UserInputSchema = append(c.UserInputSchema, f)
	}
	c.UserFeedbackSchema = nil
	for _, q := range t.UserFeedbackSchema {
		if q != nil {
			question := *q
			question.Question, question.Header = redact(q.Question), redact(q.Header)
			if q.SelectedOptions != nil {
				question.SelectedOptions = guardrails.RedactValue(redact, q.SelectedOptions).([]string)
			}
			question.Options = nil
			for _, o := range q.Options {
				if o != nil {
					option := *o
					option.Label, option.Description = redact(o.Label), redact(o.Description)
					o = &option
				}
				question.Options = append(question.Options, o)
			}
			q = &question
		}
		c.UserFeedbackSchema = append(c.UserFeedbackSchema, q)
	}
	return &c
}

func redactResult(result *string, redact func(string) string) *string {
	if result == nil {
		return nil
	}
	s := guardrails.RedactJSON(redact, *result)
	return &s
}
