package agent

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync/atomic"
	"time"

	"github.com/devalexandre/agno-golang/agno/guardrails"
	"github.com/devalexandre/agno-golang/agno/metrics"
	"github.com/devalexandre/agno-golang/agno/models"
	"github.com/google/uuid"
)

// runState carries per-run bookkeeping that is attached to the RunResponse
// once the run finishes.
type runState struct {
	id         string
	prompt     string
	compaction *models.CompactionRecord
	metrics    *metrics.RunMetrics
	// hitl records the tool calls of the model invocation in progress.
	hitl atomic.Pointer[hitlRecorder]
	// learningIDs are the learnings retrieved into this run's context.
	learningIDs []string
}

// applyRunOptions collects run options. It accepts both RunOption values and
// plain func(*RunOptions) values.
func applyRunOptions(opts []interface{}) *RunOptions {
	options := &RunOptions{}
	for _, opt := range opts {
		switch o := opt.(type) {
		case RunOption:
			if o != nil {
				o(options)
			}
		case func(*RunOptions):
			if o != nil {
				o(options)
			}
		}
	}
	return options
}

// WithRunID sets the run ID, so the caller can cancel the run with
// Agent.CancelRun while it executes.
func WithRunID(runID string) RunOption {
	return func(o *RunOptions) {
		o.RunID = &runID
	}
}

// WithContext stops the run when ctx is done, as Agent.CancelRun does. The run
// keeps the values of the agent's own context; only the cancellation of ctx is
// used. A team uses it to stop its members with the team run.
func WithContext(ctx context.Context) RunOption {
	return func(o *RunOptions) {
		o.Context = ctx
	}
}

// WithOnInput calls fn with the input as the model will receive it, after the
// hooks and input guardrails accepted it and before the model is called. fn is
// not called when the input is rejected.
func WithOnInput(fn func(input string)) RunOption {
	return func(o *RunOptions) {
		o.OnInput = fn
	}
}

// executeRun executes fn on a copy of the agent that belongs to this run, with
// cancellation tracking and status bookkeeping: the response carries RunID,
// Status (COMPLETED / ERROR / CANCELLED) and, for cancelled runs, the
// CancellationStage at which cancellation hit. parent overrides the agent's
// context when not nil.
func (a *Agent) executeRun(parent context.Context, options *RunOptions, fn func(run *Agent) (models.RunResponse, error)) (models.RunResponse, error) {
	runID := ""
	if options != nil && options.RunID != nil && *options.RunID != "" {
		runID = *options.RunID
	} else {
		runID = uuid.New().String()
	}
	if parent == nil {
		parent = a.ctxOrBackground()
		if options != nil && options.Context != nil {
			linked, cancel := context.WithCancelCause(parent)
			if options.Context.Err() != nil {
				cancel(context.Cause(options.Context))
			}
			stop := context.AfterFunc(options.Context, func() { cancel(context.Cause(options.Context)) })
			defer func() {
				stop()
				cancel(nil)
			}()
			parent = linked
		}
	}

	run, release := a.fork(options)
	defer release()
	state := &runState{id: runID, metrics: run.newRunMetrics()}
	run.currentRun = state
	runCtx, untrack := run.trackRun(runID, parent)
	defer untrack()
	run.ctx = run.withRunIdentity(runCtx, runID)

	finish := func(resp models.RunResponse) models.RunResponse {
		if resp.RunID == "" {
			resp.RunID = runID
		}
		if resp.SessionID == "" {
			resp.SessionID = run.sessionID
		}
		if resp.CreatedAt == 0 {
			resp.CreatedAt = time.Now().Unix()
		}
		if resp.Compaction == nil {
			resp.Compaction = state.compaction
		}
		attachRunMetrics(&resp, state.metrics)
		return resp
	}

	// Cancelled before the run started executing.
	if err := runCtx.Err(); err != nil {
		return finish(models.RunResponse{
			Status:            models.RunStatusCancelled,
			CancellationStage: models.CancellationStagePending,
		}), err
	}

	run.openSession()
	resp, err := fn(run)
	resp = finish(resp)
	switch {
	case err == nil && resp.Status == models.RunStatusPaused:
		// Human-in-the-loop pause: the run continues through ContinueRun.
		resp.CancellationStage = ""
	case err == nil:
		resp.Status = models.RunStatusCompleted
		resp.CancellationStage = ""
		run.generateFollowups(runCtx, state, &resp)
	case runCtx.Err() != nil || errors.Is(err, context.Canceled):
		resp.Status = models.RunStatusCancelled
		resp.CancellationStage = models.CancellationStageExecuting
	default:
		resp.Status = models.RunStatusError
	}
	return resp, err
}

// checkCancelled returns the run context's error when the run was cancelled.
func (a *Agent) checkCancelled() error {
	if a.ctx == nil {
		return nil
	}
	return a.ctx.Err()
}

// sleepOrCancel waits for d or until the run is cancelled.
func (a *Agent) sleepOrCancel(d time.Duration) error {
	if a.ctx == nil {
		time.Sleep(d)
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-a.ctx.Done():
		return a.ctx.Err()
	}
}

// generateFollowups fills resp.Followups when follow-ups are enabled. A
// failure is logged and never affects the answer.
func (a *Agent) generateFollowups(ctx context.Context, state *runState, resp *models.RunResponse) {
	resp.Followups = nil
	if a.followups == nil || resp.TextContent == "" {
		return
	}
	suggestions, err := GenerateFollowups(ctx, a.model, a.followups, state.prompt, resp.TextContent)
	if err != nil {
		log.Printf("Warning: error generating followups: %v", err)
		return
	}
	resp.Followups = suggestions
}

// retrievedLearnings returns the IDs of the learnings used by this run.
func (a *Agent) retrievedLearnings() []string {
	if a.currentRun == nil {
		return nil
	}
	return a.currentRun.learningIDs
}

// checkInput runs the pre-hooks, the pre-run hooks and the input guardrails, and
// returns the text for the model, which hooks and guardrails may have rewritten.
// Every way of running the agent goes through it before the model sees the input.
func (a *Agent) checkInput(input interface{}, metadata map[string]interface{}) (string, error) {
	for i, hook := range a.preHooks {
		if err := hook(a.ctx, input); err != nil {
			return "", fmt.Errorf("pre-hook %d failed: %w", i, err)
		}
	}
	input, err := a.runPreRunHooks(input, metadata)
	if err != nil {
		return "", err
	}
	prompt, isText := input.(string)
	if !isText {
		// Guardrails rewrite the text the model receives.
		if prompt, err = a.prepareInputWithSchema(input); err != nil {
			return "", fmt.Errorf("failed to prepare input: %w", err)
		}
	}
	if len(a.inputGuardrails) == 0 {
		return prompt, nil
	}
	in := guardrails.NewInput(prompt)
	err = guardrails.RunInputData(a.ctx, a.inputGuardrails, in, func() interface{} {
		if isText {
			return in.Content
		}
		return input
	})
	if err != nil {
		return "", fmt.Errorf("input validation failed: %w", err)
	}
	return in.Content, nil
}

// acceptInput records the checked input of the run and reports it to the caller.
func (a *Agent) acceptInput(prompt string, options *RunOptions) {
	if a.currentRun != nil {
		a.currentRun.prompt = prompt
	}
	if options.OnInput != nil {
		options.OnInput(prompt)
	}
}

// ChecksInput reports whether hooks or guardrails may reject or rewrite the
// input of a run. When they may, the original input should not be stored; use
// WithOnInput to get the text to store.
func (a *Agent) ChecksInput() bool {
	return len(a.preHooks)+len(a.preRunHooks)+len(a.inputGuardrails) > 0
}

// RedactInput removes from text what the input guardrails of the agent, including
// those in PreRunHooks, would hide. It only uses guardrails implementing
// guardrails.Redactor, and runs no check.
func (a *Agent) RedactInput(text string) string {
	return guardrails.RedactText(a.inputGuardrails, redactHooks(a.preRunHooks, text))
}

// RedactOutput is the counterpart of RedactInput for the output guardrails and
// PostRunHooks. It is applied to the thinking of the model and to the arguments
// and results of tools in what a run returns and stores. The tools themselves,
// and the model while the run lasts, get the original values.
func (a *Agent) RedactOutput(text string) string {
	return redactHooks(a.postRunHooks, guardrails.RedactText(a.outputGuardrails, text))
}

func redactHooks(hooks []Hook, text string) string {
	for _, h := range hooks {
		if gh, ok := h.(*guardrailHook); ok {
			text = guardrails.RedactText([]Guardrail{gh.g}, text)
		}
	}
	return text
}

// checkOutput runs the output guardrails, the post-hooks and the post-run hooks
// on the final response, which they may change. It runs before the exchange is
// stored, so a rejected answer never reaches the history, and a rewritten one is
// stored as rewritten.
func (a *Agent) checkOutput(resp *models.RunResponse) error {
	original := resp.TextContent
	if len(a.outputGuardrails) > 0 {
		out := guardrails.NewOutput(original)
		err := guardrails.RunOutputData(a.ctx, a.outputGuardrails, out, func() interface{} {
			r := *resp
			r.TextContent = out.Content
			return r
		})
		if err == nil {
			err = a.rewriteOutput(resp, out.Content)
		}
		if err != nil {
			return fmt.Errorf("output validation failed: %w", err)
		}
	}
	for i, hook := range a.postHooks {
		if err := hook(a.ctx, resp); err != nil {
			return fmt.Errorf("post-hook %d failed: %w", i, err)
		}
	}
	if err := a.runPostRunHooks(resp); err != nil {
		return err
	}
	for i := range resp.Messages {
		if resp.Messages[i].Content == original {
			resp.Messages[i].Content = resp.TextContent
		}
	}
	resp.RedactDetails(a.RedactOutput)
	return nil
}

// rewriteOutput replaces the text of the response after a guardrail changed it.
// The structured output is parsed again, as it was built from the old text.
func (a *Agent) rewriteOutput(resp *models.RunResponse, text string) error {
	if text == resp.TextContent {
		return nil
	}
	resp.TextContent = text
	if resp.ParsedOutput == nil {
		return nil
	}
	parsed, err := a.formatResponse(text)
	if err != nil {
		return fmt.Errorf("failed to parse the rewritten output: %w", err)
	}
	resp.ParsedOutput, resp.Output = parsed, nil
	if parsed != text {
		resp.Output = parsed
	}
	return nil
}

// formatResponse applies the parser model and the output schema, when configured.
func (a *Agent) formatResponse(text string) (interface{}, error) {
	if a.parserModel != nil {
		parsed, err := a.parseResponseWithParserModel(text)
		if err != nil {
			log.Printf("Warning: ParserModel failed, using original response: %v", err)
		} else {
			text = parsed
		}
	}
	return a.ApplyOutputFormatting(text)
}

// holdsOutput reports whether a guardrail must approve the answer before anyone
// sees it, so it cannot be streamed live.
func (a *Agent) holdsOutput() bool {
	if len(a.outputGuardrails) > 0 {
		return true
	}
	for _, h := range a.postRunHooks {
		if _, ok := h.(*guardrailHook); ok {
			return true
		}
	}
	return false
}
