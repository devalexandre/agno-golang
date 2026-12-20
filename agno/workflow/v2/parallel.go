package v2

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

// Parallel represents a construct that executes multiple steps concurrently
type Parallel struct {
	Name        string
	Description string
	Steps       []interface{} // Can contain Steps, other Parallels, Loops, etc.

	// Configuration
	MaxConcurrency  int
	FailFast        bool // Stop all if one fails
	WaitForAll      bool // Wait for all to complete even if one fails
	CombineOutputs  bool // Combine outputs into a single output
	TimeoutSeconds  int
	ContinueOnError bool // Continue executing other steps even if some fail

	// Internal state
	outputs map[string]*StepOutput
	mu      sync.Mutex
}

// NewParallel creates a new Parallel instance
func NewParallel(options ...ParallelOption) *Parallel {
	p := &Parallel{
		MaxConcurrency:  10, // Default max concurrency
		WaitForAll:      true,
		CombineOutputs:  true,
		ContinueOnError: false,
		outputs:         make(map[string]*StepOutput),
	}

	for _, opt := range options {
		opt(p)
	}

	return p
}

// ParallelOption is a functional option for configuring a Parallel
type ParallelOption func(*Parallel)

// WithParallelName sets the parallel execution name
func WithParallelName(name string) ParallelOption {
	return func(p *Parallel) {
		p.Name = name
	}
}

// WithParallelDescription sets the parallel execution description
func WithParallelDescription(desc string) ParallelOption {
	return func(p *Parallel) {
		p.Description = desc
	}
}

// WithParallelSteps sets the steps to execute in parallel
func WithParallelSteps(steps ...interface{}) ParallelOption {
	return func(p *Parallel) {
		p.Steps = steps
	}
}

// WithMaxConcurrency sets the maximum number of concurrent executions
func WithMaxConcurrency(max int) ParallelOption {
	return func(p *Parallel) {
		p.MaxConcurrency = max
	}
}

// WithFailFast enables fail-fast mode
func WithFailFast(failFast bool) ParallelOption {
	return func(p *Parallel) {
		p.FailFast = failFast
		if failFast {
			p.WaitForAll = false
		}
	}
}

// WithWaitForAll enables waiting for all steps to complete
func WithWaitForAll(wait bool) ParallelOption {
	return func(p *Parallel) {
		p.WaitForAll = wait
	}
}

// WithCombineOutputs enables combining outputs from all parallel executions
func WithCombineOutputs(combine bool) ParallelOption {
	return func(p *Parallel) {
		p.CombineOutputs = combine
	}
}

// WithParallelTimeout sets the timeout for parallel execution
func WithParallelTimeout(seconds int) ParallelOption {
	return func(p *Parallel) {
		p.TimeoutSeconds = seconds
	}
}

// WithContinueOnError enables continuing execution even if some steps fail
func WithContinueOnError(continueOnError bool) ParallelOption {
	return func(p *Parallel) {
		p.ContinueOnError = continueOnError
	}
}

// Execute runs all steps in parallel with the given input
func (p *Parallel) Execute(ctx context.Context, input *StepInput) (*StepOutput, error) {
	if len(p.Steps) == 0 {
		return &StepOutput{
			StepName:     p.Name,
			ExecutorType: "parallel",
			Event:        string(ParallelExecutionCompletedEvent),
			Metadata: map[string]interface{}{
				"message": "no steps to execute",
			},
		}, nil
	}

	// Apply timeout if configured
	if p.TimeoutSeconds > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(p.TimeoutSeconds)*time.Second)
		defer cancel()
	}

	// Reset outputs
	p.mu.Lock()
	p.outputs = make(map[string]*StepOutput)
	p.mu.Unlock()

	startTime := time.Now()

	// Create channels for coordination
	type result struct {
		name   string
		output *StepOutput
		err    error
	}

	resultChan := make(chan result, len(p.Steps))
	limit := p.MaxConcurrency
	if limit <= 0 || limit > len(p.Steps) {
		limit = len(p.Steps)
	}
	semaphore := make(chan struct{}, limit)

	// Cancelled when the parallel step is done with the others: fail-fast
	// after an error, a race after the first success, or a timeout.
	execCtx, cancelExec := context.WithCancel(ctx)
	defer cancelExec()

	for i, item := range p.Steps {
		stepName := p.getStepName(item, i)

		go func(stepItem interface{}, name string) {
			// Acquire semaphore (limit concurrency)
			select {
			case semaphore <- struct{}{}:
				defer func() { <-semaphore }()
			case <-execCtx.Done():
				resultChan <- result{name: name, err: execCtx.Err()}
				return
			}
			if err := execCtx.Err(); err != nil {
				resultChan <- result{name: name, err: err}
				return
			}

			// Create a copy of input for this step
			stepInput := &StepInput{
				Message:             input.Message,
				PreviousStepContent: input.PreviousStepContent,
				AdditionalData:      input.AdditionalData,
				Images:              input.Images,
				Videos:              input.Videos,
				Audio:               input.Audio,
				PreviousStepOutputs: make(map[string]*StepOutput),
			}
			stepInput.inheritRuntime(input)
			for k, v := range input.PreviousStepOutputs {
				stepInput.PreviousStepOutputs[k] = v
			}

			output, err := p.safeExecuteStep(execCtx, stepItem, stepInput)
			if output != nil && output.StepName == "" {
				output.StepName = name
			}
			if err != nil {
				err = fmt.Errorf("parallel step '%s' failed: %w", name, err)
			}
			// The channel holds one result per step, so this never blocks,
			// even after the parallel step has returned.
			resultChan <- result{name: name, output: output, err: err}
		}(item, stepName)
	}

	race := !p.WaitForAll && !p.FailFast
	var errs []error
	successCount := 0
	failureCount := 0
	won := false

collect:
	for received := 0; received < len(p.Steps); received++ {
		var r result
		select {
		case r = <-resultChan:
		case <-ctx.Done():
			// Timeout or cancellation of the run: steps that ignore the
			// context are left to finish on their own.
			return nil, fmt.Errorf("parallel '%s': %w", p.Name, context.Cause(ctx))
		}
		if r.err != nil {
			if won && errors.Is(r.err, context.Canceled) {
				continue // a loser of the race, stopped
			}
			failureCount++
			errs = append(errs, r.err)
			if p.FailFast && !p.ContinueOnError {
				cancelExec()
				break collect
			}
			continue
		}
		successCount++
		p.mu.Lock()
		p.outputs[r.name] = r.output
		p.mu.Unlock()
		if race && !won {
			won = true
			cancelExec() // the first answer wins; stop the others
			break collect
		}
	}

	switch {
	case race && !won && len(errs) > 0:
		return nil, fmt.Errorf("parallel '%s': every step failed: %w", p.Name, errors.Join(errs...))
	case !race && len(errs) > 0 && !p.ContinueOnError:
		return nil, fmt.Errorf("parallel execution failed with %d errors: %w", len(errs), errors.Join(errs...))
	}

	endTime := time.Now()

	// Create final output
	output := &StepOutput{
		StepName:     p.Name,
		ExecutorType: "parallel",
		Event:        string(ParallelExecutionCompletedEvent),
		Metadata: map[string]interface{}{
			"duration_ms":     endTime.Sub(startTime).Milliseconds(),
			"total_steps":     len(p.Steps),
			"success_count":   successCount,
			"failure_count":   failureCount,
			"max_concurrency": p.MaxConcurrency,
		},
	}

	// Files produced by any member flow on to the next step, in declaration order.
	for i, item := range p.Steps {
		output.Files = appendFiles(output.Files, p.outputs[p.getStepName(item, i)])
	}

	if p.CombineOutputs {
		output.ParallelStepOutputs = p.outputs

		// Combine content from all outputs
		if len(p.outputs) > 0 {
			contents := make(map[string]interface{})
			for name, stepOutput := range p.outputs {
				if stepOutput.Content != nil {
					contents[name] = stepOutput.Content
				}
			}
			if len(contents) > 0 {
				output.Content = contents
			}
		}
	}

	if race {
		// A race has one answer: the winner's, as it is.
		for name, winner := range p.outputs {
			output.Content = winner.Content
			output.Metadata["winner"] = name
		}
	}

	return output, nil
}

// safeExecuteStep runs one step and turns a panic into its error, so a step
// that panics fails alone instead of taking the program down.
func (p *Parallel) safeExecuteStep(ctx context.Context, item interface{}, input *StepInput) (out *StepOutput, err error) {
	defer func() {
		if r := recover(); r != nil {
			out, err = nil, fmt.Errorf("panic: %v", r)
		}
	}()
	return p.executeStep(ctx, item, input)
}

// executeStep executes a single step
func (p *Parallel) executeStep(ctx context.Context, item interface{}, input *StepInput) (*StepOutput, error) {
	switch v := item.(type) {
	case *Step:
		return v.Execute(ctx, input)
	case ExecutorFunc:
		return v(input)
	case func(*StepInput) (*StepOutput, error):
		return v(input)
	case *Loop:
		return v.Execute(ctx, input)
	case *Parallel:
		return v.Execute(ctx, input)
	case *Condition:
		return v.Execute(ctx, input)
	case *Router:
		return v.Execute(ctx, input)
	default:
		return nil, fmt.Errorf("unsupported step type in parallel: %T", v)
	}
}

// getStepName extracts or generates a name for the step
func (p *Parallel) getStepName(item interface{}, index int) string {
	switch v := item.(type) {
	case *Step:
		if v.Name != "" {
			return v.Name
		}
	case *Loop:
		if v.Name != "" {
			return v.Name
		}
	case *Parallel:
		if v.Name != "" {
			return v.Name
		}
	case *Condition:
		if v.Name != "" {
			return v.Name
		}
	case *Router:
		if v.Name != "" {
			return v.Name
		}
	case ExecutorFunc, func(*StepInput) (*StepOutput, error):
		// For functions, check if they return a StepName in their output
		// For now, generate a name based on index
		return fmt.Sprintf("%s_func_%d", p.Name, index)
	}

	return fmt.Sprintf("%s_step_%d", p.Name, index)
}

// ParallelGroup creates a simple parallel execution group
func ParallelGroup(steps ...interface{}) *Parallel {
	return NewParallel(
		WithParallelSteps(steps...),
		WithCombineOutputs(true),
	)
}

// ParallelRace runs the steps at the same time and returns the first one that
// succeeds; the others are cancelled. Its Content is the winner's, and
// Metadata["winner"] names it. It fails only when every step fails.
func ParallelRace(steps ...interface{}) *Parallel {
	return NewParallel(
		WithParallelSteps(steps...),
		WithFailFast(false),
		WithWaitForAll(false),
	)
}
