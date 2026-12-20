package agent

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sync/atomic"
	"time"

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
	}

	run, release := a.fork(options)
	defer release()
	state := &runState{id: runID, metrics: run.newRunMetrics()}
	run.currentRun = state
	runCtx, untrack := run.trackRun(runID, parent)
	defer untrack()
	run.ctx = runCtx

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

// checkInput runs the pre-hooks, the pre-run hooks (which may rewrite the
// input) and the input guardrails. Every way of running the agent goes through
// it before the model sees the input.
func (a *Agent) checkInput(input interface{}, metadata map[string]interface{}) (interface{}, error) {
	for i, hook := range a.preHooks {
		if err := hook(a.ctx, input); err != nil {
			return nil, fmt.Errorf("pre-hook %d failed: %w", i, err)
		}
	}
	input, err := a.runPreRunHooks(input, metadata)
	if err != nil {
		return nil, err
	}
	if len(a.inputGuardrails) > 0 {
		if err := RunGuardrails(a.ctx, a.inputGuardrails, input); err != nil {
			return nil, fmt.Errorf("input validation failed: %w", err)
		}
	}
	return input, nil
}

// checkOutput runs the output guardrails, the post-hooks and the post-run hooks
// on the final response, which they may change.
func (a *Agent) checkOutput(resp *models.RunResponse) error {
	if len(a.outputGuardrails) > 0 {
		if err := RunGuardrails(a.ctx, a.outputGuardrails, *resp); err != nil {
			return fmt.Errorf("output validation failed: %w", err)
		}
	}
	for i, hook := range a.postHooks {
		if err := hook(a.ctx, resp); err != nil {
			return fmt.Errorf("post-hook %d failed: %w", i, err)
		}
	}
	return a.runPostRunHooks(resp)
}
