package v2

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/devalexandre/agno-golang/agno/models"
	"github.com/devalexandre/agno-golang/agno/utils"
)

// RunStatus represents the status of a workflow run
type RunStatus string

const (
	RunStatusPending   RunStatus = "pending"
	RunStatusRunning   RunStatus = "running"
	RunStatusCompleted RunStatus = "completed"
	RunStatusFailed    RunStatus = "failed"
	RunStatusCancelled RunStatus = "cancelled"
)

// WorkflowRunEvent represents events that can occur during workflow execution
type WorkflowRunEvent string

const (
	WorkflowStartedEvent             WorkflowRunEvent = "WorkflowStarted"
	WorkflowCompletedEvent           WorkflowRunEvent = "WorkflowCompleted"
	StepStartedEvent                 WorkflowRunEvent = "StepStarted"
	StepCompletedEvent               WorkflowRunEvent = "StepCompleted"
	StepOutputEvent                  WorkflowRunEvent = "StepOutput"
	StepsExecutionStartedEvent       WorkflowRunEvent = "StepsExecutionStarted"
	StepsExecutionCompletedEvent     WorkflowRunEvent = "StepsExecutionCompleted"
	LoopExecutionStartedEvent        WorkflowRunEvent = "LoopExecutionStarted"
	LoopExecutionCompletedEvent      WorkflowRunEvent = "LoopExecutionCompleted"
	LoopIterationStartedEvent        WorkflowRunEvent = "LoopIterationStarted"
	LoopIterationCompletedEvent      WorkflowRunEvent = "LoopIterationCompleted"
	ParallelExecutionStartedEvent    WorkflowRunEvent = "ParallelExecutionStarted"
	ParallelExecutionCompletedEvent  WorkflowRunEvent = "ParallelExecutionCompleted"
	ConditionExecutionStartedEvent   WorkflowRunEvent = "ConditionExecutionStarted"
	ConditionExecutionCompletedEvent WorkflowRunEvent = "ConditionExecutionCompleted"
	RouterExecutionStartedEvent      WorkflowRunEvent = "RouterExecutionStarted"
	RouterExecutionCompletedEvent    WorkflowRunEvent = "RouterExecutionCompleted"
)

// WorkflowRunResponse represents the response from a workflow run
type WorkflowRunResponse struct {
	RunID      string      `json:"run_id"`
	WorkflowID string      `json:"workflow_id"`
	Status     RunStatus   `json:"status"`
	Content    interface{} `json:"content,omitempty"`
	// Files holds the workflow input files followed by every file produced by
	// the executed steps, including files produced inside container steps.
	Files     []models.File          `json:"files,omitempty"`
	Event     WorkflowRunEvent       `json:"event,omitempty"`
	Metadata  map[string]interface{} `json:"metadata,omitempty"`
	Metrics   *WorkflowMetrics       `json:"metrics,omitempty"`
	CreatedAt time.Time              `json:"created_at"`
	UpdatedAt time.Time              `json:"updated_at"`
}

// WorkflowRunResponseEvent represents an event during workflow execution
type WorkflowRunResponseEvent struct {
	Event     WorkflowRunEvent       `json:"event"`
	Data      interface{}            `json:"data,omitempty"`
	Timestamp time.Time              `json:"timestamp"`
	Metadata  map[string]interface{} `json:"metadata,omitempty"`
}

// WorkflowSession represents session storage for workflows
type WorkflowSession struct {
	SessionID      string                 `json:"session_id"`
	WorkflowID     string                 `json:"workflow_id"`
	State          map[string]interface{} `json:"state"`
	CreatedAt      time.Time              `json:"created_at"`
	UpdatedAt      time.Time              `json:"updated_at"`
	LastAccessedAt time.Time              `json:"last_accessed_at"`
}

// Storage interface for workflow persistence
type Storage interface {
	SaveSession(ctx context.Context, session *WorkflowSession) error
	LoadSession(ctx context.Context, sessionID string) (*WorkflowSession, error)
	DeleteSession(ctx context.Context, sessionID string) error
	// Checkpoint methods
	SaveCheckpoint(ctx context.Context, sessionID string, checkpoint *WorkflowCheckpoint) error
	LoadCheckpoint(ctx context.Context, sessionID string) (*WorkflowCheckpoint, error)
}

// WorkflowCheckpoint represents the execution state of a workflow to be resumed
type WorkflowCheckpoint struct {
	SessionID   string                 `json:"session_id"`
	RunID       string                 `json:"run_id"`
	NextStepIdx int                    `json:"next_step_idx"`
	StepOutputs map[string]*StepOutput `json:"step_outputs"`
	UpdatedAt   time.Time              `json:"updated_at"`
}

// WorkflowSteps represents the steps configuration for a workflow
type WorkflowSteps interface{}

// Workflow represents a pipeline-based workflow execution
type Workflow struct {
	// Workflow identification
	WorkflowID  string `json:"workflow_id"`
	Name        string `json:"name"`
	Description string `json:"description"`

	// Workflow configuration
	Steps WorkflowSteps `json:"steps"`

	// Storage
	Storage Storage `json:"storage"`

	// Session management
	SessionID            string                 `json:"session_id"`
	SessionName          string                 `json:"session_name"`
	UserID               string                 `json:"user_id"`
	WorkflowSessionID    string                 `json:"workflow_session_id"`
	WorkflowSessionState map[string]interface{} `json:"workflow_session_state"`

	// Runtime state
	RunID       string               `json:"run_id"`
	RunResponse *WorkflowRunResponse `json:"run_response"`

	// Workflow session for storage
	WorkflowSession *WorkflowSession `json:"workflow_session"`

	DebugMode bool `json:"debug_mode"`

	// Streaming configuration
	Stream                  bool `json:"stream"`
	StreamIntermediateSteps bool `json:"stream_intermediate_steps"`

	// Event handling
	StoreEvents  bool               `json:"store_events"`
	EventsToSkip []WorkflowRunEvent `json:"events_to_skip"`

	// Input validation
	InputSchema interface{} `json:"input_schema"`

	// WebSocket streaming
	WebSocketHandler WebSocketHandler `json:"web_socket_handler"`

	// Durability
	Durable bool `json:"durable"`

	// Internal state
	mu            sync.RWMutex
	stepOutputs   map[string]*StepOutput
	metrics       *WorkflowMetrics
	eventHandlers map[WorkflowRunEvent][]func(*WorkflowRunResponseEvent)
	runFiles      []models.File
}

// NewWorkflow creates a new Workflow instance
func NewWorkflow(options ...WorkflowOption) *Workflow {
	w := &Workflow{
		WorkflowSessionState: make(map[string]interface{}),
		stepOutputs:          make(map[string]*StepOutput),
		eventHandlers:        make(map[WorkflowRunEvent][]func(*WorkflowRunResponseEvent)),
		EventsToSkip:         []WorkflowRunEvent{},
	}

	for _, opt := range options {
		opt(w)
	}

	// Generate workflow ID if not provided
	if w.WorkflowID == "" {
		w.WorkflowID = GenerateID()
	}

	// Initialize metrics
	w.metrics = &WorkflowMetrics{
		WorkflowID:    w.WorkflowID,
		StepMetrics:   make(map[string]*StepMetrics),
		CustomMetrics: make(map[string]interface{}),
	}

	return w
}

// WorkflowOption is a functional option for configuring a Workflow
type WorkflowOption func(*Workflow)

// WithWorkflowID sets the workflow ID
func WithWorkflowID(id string) WorkflowOption {
	return func(w *Workflow) {
		w.WorkflowID = id
	}
}

// WithWorkflowName sets the workflow name
func WithWorkflowName(name string) WorkflowOption {
	return func(w *Workflow) {
		w.Name = name
	}
}

// WithWorkflowDescription sets the workflow description
func WithWorkflowDescription(desc string) WorkflowOption {
	return func(w *Workflow) {
		w.Description = desc
	}
}

// WithWorkflowSteps sets the workflow steps
func WithWorkflowSteps(steps WorkflowSteps) WorkflowOption {
	return func(w *Workflow) {
		w.Steps = steps
	}
}

// WithStorage sets the storage backend
func WithStorage(storage Storage) WorkflowOption {
	return func(w *Workflow) {
		w.Storage = storage
	}
}

// WithSessionID sets the session ID
func WithSessionID(id string) WorkflowOption {
	return func(w *Workflow) {
		w.SessionID = id
	}
}

// WithUserID sets the user ID
func WithUserID(id string) WorkflowOption {
	return func(w *Workflow) {
		w.UserID = id
	}
}

// WithDebugMode enables debug mode
func WithDebugMode(debug bool) WorkflowOption {
	return func(w *Workflow) {
		w.DebugMode = debug
	}
}

// WithStreaming configures streaming options
func WithStreaming(stream bool, intermediateSteps bool) WorkflowOption {
	return func(w *Workflow) {
		w.Stream = stream
		w.StreamIntermediateSteps = intermediateSteps
	}
}

// WithEventStorage configures event storage
func WithEventStorage(store bool, skip ...WorkflowRunEvent) WorkflowOption {
	return func(w *Workflow) {
		w.StoreEvents = store
		w.EventsToSkip = skip
	}
}

// WithInputSchema sets the input schema for validation
func WithInputSchema(schema interface{}) WorkflowOption {
	return func(w *Workflow) {
		w.InputSchema = schema
	}
}

// WithWebSocketHandler sets the WebSocket handler for real-time event streaming
func WithWebSocketHandler(handler WebSocketHandler) WorkflowOption {
	return func(w *Workflow) {
		w.WebSocketHandler = handler
	}
}

// WithDurable enables durability for the workflow
func WithDurable(durable bool) WorkflowOption {
	return func(w *Workflow) {
		w.Durable = durable
	}
}

// StreamingAgent interface for agents that support streaming
type StreamingAgent interface {
	Agent
	RunStream(prompt string, fn func([]byte) error) error
}

// RunWithStream executes the workflow with streaming support
// When stream is true, it will use the agent's streaming capabilities if available
func (w *Workflow) RunWithStream(ctx context.Context, input interface{}, stream bool) (*WorkflowRunResponse, error) {
	// If not streaming, just use regular Run
	if !stream {
		return w.Run(ctx, input)
	}

	// Validate input if schema is configured
	if err := w.validateInput(input); err != nil {
		return nil, fmt.Errorf("input validation failed: %w", err)
	}

	// Initialize run
	w.RunID = GenerateID()
	w.metrics.RunID = w.RunID
	w.metrics.StartTime = time.Now()
	w.resetRunFiles()

	// Create workflow execution input
	execInput := w.createExecutionInput(input)

	// Resume from checkpoint if durable
	startStepIdx := 0
	if w.Durable && w.Storage != nil && w.SessionID != "" {
		checkpoint, err := w.Storage.LoadCheckpoint(ctx, w.SessionID)
		if err == nil && checkpoint != nil {
			fmt.Printf("Resuming workflow %s from step index %d\n", w.WorkflowID, checkpoint.NextStepIdx)
			w.RunID = checkpoint.RunID
			w.metrics.RunID = w.RunID
			startStepIdx = checkpoint.NextStepIdx
			w.mu.Lock()
			for k, v := range checkpoint.StepOutputs {
				w.stepOutputs[k] = v
			}
			w.mu.Unlock()

			// Emit workflow resumed event
			w.emitEvent(&WorkflowRunResponseEvent{
				Event:     "WorkflowResumed",
				Timestamp: time.Now(),
				Metadata: map[string]interface{}{
					"workflow_id":   w.WorkflowID,
					"run_id":        w.RunID,
					"next_step_idx": startStepIdx,
				},
			})
		}
	}

	// Emit workflow started event
	w.emitEvent(&WorkflowRunResponseEvent{
		Event:     WorkflowStartedEvent,
		Timestamp: time.Now(),
		Metadata: map[string]interface{}{
			"workflow_id": w.WorkflowID,
			"run_id":      w.RunID,
			"input":       execInput.ToMap(),
		},
	})

	// Execute workflow steps with streaming
	var finalOutput *StepOutput
	var err error

	switch steps := w.Steps.(type) {
	case []*Step:
		finalOutput, err = w.executeStepSequenceWithStream(ctx, steps, execInput, startStepIdx)
	case []interface{}:
		finalOutput, err = w.executeInterfaceSequenceWithStream(ctx, steps, execInput, startStepIdx)
	case []ExecutorFunc:
		// Convert to interface slice
		interfaceSteps := make([]interface{}, len(steps))
		for i, s := range steps {
			interfaceSteps[i] = s
		}
		finalOutput, err = w.executeInterfaceSequenceWithStream(ctx, interfaceSteps, execInput, startStepIdx)
	case ExecutorFunc:
		finalOutput, err = w.executeFunctionWorkflowWithStream(ctx, steps, execInput)
	case func(*StepInput) (*StepOutput, error):
		finalOutput, err = w.executeFunctionWorkflowWithStream(ctx, ExecutorFunc(steps), execInput)
	default:
		err = fmt.Errorf("unsupported workflow steps type: %T", steps)
	}

	// Update metrics
	w.metrics.EndTime = time.Now()
	w.metrics.DurationMs = w.metrics.EndTime.Sub(w.metrics.StartTime).Milliseconds()

	// Determine status
	status := RunStatusCompleted
	if err != nil {
		status = RunStatusFailed
		w.metrics.Success = false
		w.metrics.Error = err.Error()
	} else {
		w.metrics.Success = true
	}

	// Create response
	var content interface{}
	if finalOutput != nil {
		content = finalOutput.Content
	}

	response := &WorkflowRunResponse{
		RunID:      w.RunID,
		WorkflowID: w.WorkflowID,
		Status:     status,
		Content:    content,
		Files:      w.collectRunFiles(execInput),
		Metrics:    w.metrics,
		CreatedAt:  w.metrics.StartTime,
		UpdatedAt:  w.metrics.EndTime,
	}

	// Create final output if nil
	if finalOutput == nil {
		finalOutput = &StepOutput{
			Content: "Workflow completed with no output",
		}
	}

	// Emit workflow completed event
	w.emitEvent(&WorkflowRunResponseEvent{
		Event:     WorkflowCompletedEvent,
		Timestamp: time.Now(),
		Metadata: map[string]interface{}{
			"workflow_id": w.WorkflowID,
			"run_id":      w.RunID,
			"status":      status,
			"metrics":     w.metrics.ToMap(),
		},
	})

	// Save session if storage is configured
	if w.Storage != nil && w.SessionID != "" {
		w.saveSession(ctx)
	}

	w.RunResponse = response
	return response, err
}

// Run executes the workflow with the given input
func (w *Workflow) Run(ctx context.Context, input interface{}) (*WorkflowRunResponse, error) {
	// Validate input if schema is configured
	if err := w.validateInput(input); err != nil {
		return nil, fmt.Errorf("input validation failed: %w", err)
	}

	// Initialize run
	w.RunID = GenerateID()
	w.metrics.RunID = w.RunID
	w.metrics.StartTime = time.Now()
	w.resetRunFiles()

	// Create workflow execution input
	execInput := w.createExecutionInput(input)

	// Resume from checkpoint if durable
	startStepIdx := 0
	if w.Durable && w.Storage != nil && w.SessionID != "" {
		checkpoint, err := w.Storage.LoadCheckpoint(ctx, w.SessionID)
		if err == nil && checkpoint != nil {
			fmt.Printf("Resuming workflow %s from step index %d\n", w.WorkflowID, checkpoint.NextStepIdx)
			w.RunID = checkpoint.RunID
			w.metrics.RunID = w.RunID
			startStepIdx = checkpoint.NextStepIdx
			w.mu.Lock()
			for k, v := range checkpoint.StepOutputs {
				w.stepOutputs[k] = v
			}
			w.mu.Unlock()

			// Emit workflow resumed event
			w.emitEvent(&WorkflowRunResponseEvent{
				Event:     "WorkflowResumed",
				Timestamp: time.Now(),
				Metadata: map[string]interface{}{
					"workflow_id":   w.WorkflowID,
					"run_id":        w.RunID,
					"next_step_idx": startStepIdx,
				},
			})
		}
	}

	// Emit workflow started event
	w.emitEvent(&WorkflowRunResponseEvent{
		Event:     WorkflowStartedEvent,
		Timestamp: time.Now(),
		Metadata: map[string]interface{}{
			"workflow_id": w.WorkflowID,
			"run_id":      w.RunID,
			"input":       execInput.ToMap(),
		},
	})

	// Execute workflow steps
	var finalOutput *StepOutput
	var err error

	switch steps := w.Steps.(type) {
	case []*Step:
		finalOutput, err = w.executeStepSequence(ctx, steps, execInput, startStepIdx)
	case []interface{}:
		finalOutput, err = w.executeInterfaceSequence(ctx, steps, execInput, startStepIdx)
	case []ExecutorFunc:
		// Convert to interface slice
		interfaceSteps := make([]interface{}, len(steps))
		for i, s := range steps {
			interfaceSteps[i] = s
		}
		finalOutput, err = w.executeInterfaceSequence(ctx, interfaceSteps, execInput, startStepIdx)
	case ExecutorFunc:
		finalOutput, err = w.executeFunctionWorkflow(ctx, steps, execInput)
	case func(*StepInput) (*StepOutput, error):
		finalOutput, err = w.executeFunctionWorkflow(ctx, ExecutorFunc(steps), execInput)
	default:
		err = fmt.Errorf("unsupported workflow steps type: %T", steps)
	}

	// Update metrics
	w.metrics.EndTime = time.Now()
	w.metrics.DurationMs = w.metrics.EndTime.Sub(w.metrics.StartTime).Milliseconds()

	// Determine status
	status := RunStatusCompleted
	if err != nil {
		status = RunStatusFailed
		w.metrics.Success = false
		w.metrics.Error = err.Error()
	} else {
		w.metrics.Success = true
	}

	// Create response
	var content interface{}
	if finalOutput != nil {
		content = finalOutput.Content
	}

	response := &WorkflowRunResponse{
		RunID:      w.RunID,
		WorkflowID: w.WorkflowID,
		Status:     status,
		Content:    content,
		Files:      w.collectRunFiles(execInput),
		Metrics:    w.metrics,
		CreatedAt:  w.metrics.StartTime,
		UpdatedAt:  w.metrics.EndTime,
	}

	// Create final output if nil
	if finalOutput == nil {
		finalOutput = &StepOutput{
			Content: "Workflow completed with no output",
		}
	}

	// Emit workflow completed event
	w.emitEvent(&WorkflowRunResponseEvent{
		Event:     WorkflowCompletedEvent,
		Timestamp: time.Now(),
		Metadata: map[string]interface{}{
			"workflow_id": w.WorkflowID,
			"run_id":      w.RunID,
			"status":      status,
			"metrics":     w.metrics.ToMap(),
		},
	})

	// Save session if storage is configured
	if w.Storage != nil && w.SessionID != "" {
		w.saveSession(ctx)
	}

	w.RunResponse = response
	return response, err
}

// executeStepSequenceWithStream executes a sequence of steps with streaming support
func (w *Workflow) executeStepSequenceWithStream(ctx context.Context, steps []*Step, execInput *WorkflowExecutionInput, startIdx int) (*StepOutput, error) {
	var lastOutput *StepOutput
	stepInput := &StepInput{
		Message:             execInput.Message,
		AdditionalData:      execInput.AdditionalData,
		Images:              execInput.Images,
		Videos:              execInput.Videos,
		Audio:               execInput.Audio,
		Files:               append([]models.File(nil), execInput.Files...),
		PreviousStepOutputs: make(map[string]*StepOutput),
	}

	for i := startIdx; i < len(steps); i++ {
		step := steps[i]
		// Check context cancellation
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		default:
		}

		// 🔁 Atualiza PreviousStepOutputs com TODAS as saídas armazenadas no workflow
		w.mu.RLock()
		for k, v := range w.stepOutputs {
			stepInput.PreviousStepOutputs[k] = v
		}
		w.mu.RUnlock()

		// 🔄 Atualiza PreviousStepContent com a saída do passo anterior
		if lastOutput != nil {
			stepInput.PreviousStepContent = lastOutput.Content
		}

		// Get step name for events
		stepName := fmt.Sprintf("step_%d", i)
		if step.Name != "" {
			stepName = step.Name
		}

		w.attachProgress(stepInput, stepName, i)

		// Emit step started event
		w.emitEvent(&WorkflowRunResponseEvent{
			Event:     StepStartedEvent,
			Timestamp: time.Now(),
			Metadata: map[string]interface{}{
				"step_name":  stepName,
				"step_index": i,
			},
		})

		// Execute step
		stepMetrics := &StepMetrics{
			StartTime: time.Now(),
		}

		// Check if step agent supports streaming
		var output *StepOutput
		var err error

		if step.Agent != nil {
			// Try to cast to streaming agent
			if streamingAgent, ok := step.Agent.(interface {
				RunStream(prompt string, fn func([]byte) error) error
			}); ok {
				// Use streaming
				contentChan := make(chan string, 100)
				errChan := make(chan error, 1)

				// Start streaming in goroutine
				go func() {
					err := streamingAgent.RunStream(stepInput.GetMessageAsString(), func(chunk []byte) error {
						select {
						case contentChan <- string(chunk):
						case <-ctx.Done():
							return ctx.Err()
						}
						return nil
					})
					errChan <- err
				}()

				// Collect streaming content
				var fullContent string
				streamingDone := false
				for !streamingDone {
					select {
					case chunk := <-contentChan:
						fullContent += chunk
						// Emit streaming event
						w.emitEvent(&WorkflowRunResponseEvent{
							Event:     StepOutputEvent,
							Timestamp: time.Now(),
							Data: &StepOutput{
								Content:      chunk,
								StepName:     stepName,
								ExecutorName: step.GetExecutorName(),
								ExecutorType: step.GetExecutorType(),
							},
							Metadata: map[string]interface{}{
								"step_name":  stepName,
								"step_index": i,
							},
						})
					case err := <-errChan:
						if err != nil {
							stepMetrics.Success = false
							stepMetrics.Error = err.Error()
							w.metrics.StepsFailed++
							if !step.SkipOnFailure {
								return nil, fmt.Errorf("step '%s' failed: %w", stepName, err)
							}
						} else {
							stepMetrics.Success = true
							w.metrics.StepsSucceeded++
						}
						streamingDone = true
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				}

				output = &StepOutput{
					Content:      fullContent,
					StepName:     stepName,
					ExecutorName: step.GetExecutorName(),
					ExecutorType: step.GetExecutorType(),
				}
			} else {
				// Fallback to regular execution
				output, err = step.Execute(ctx, stepInput)
				if err != nil {
					stepMetrics.Success = false
					stepMetrics.Error = err.Error()
					w.metrics.StepsFailed++
					if !step.SkipOnFailure {
						return nil, fmt.Errorf("step '%s' failed: %w", stepName, err)
					}
				} else {
					stepMetrics.Success = true
					w.metrics.StepsSucceeded++
				}
			}
		} else {
			// Non-agent steps use regular execution
			output, err = step.Execute(ctx, stepInput)
			if err != nil {
				stepMetrics.Success = false
				stepMetrics.Error = err.Error()
				w.metrics.StepsFailed++
				if !step.SkipOnFailure {
					return nil, fmt.Errorf("step '%s' failed: %w", stepName, err)
				}
			} else {
				stepMetrics.Success = true
				w.metrics.StepsSucceeded++
			}
		}

		stepMetrics.EndTime = time.Now()
		stepMetrics.DurationMs = stepMetrics.EndTime.Sub(stepMetrics.StartTime).Milliseconds()

		// Store step output and metrics
		w.mu.Lock()
		w.stepOutputs[stepName] = output
		w.metrics.StepMetrics[stepName] = stepMetrics
		w.metrics.StepsExecuted++
		w.mu.Unlock()

		// Update step input for next iteration
		stepInput.PreviousStepOutputs[stepName] = output
		stepInput.Files = appendFiles(stepInput.Files, output)
		w.recordFiles(output)

		// Emit step completed event
		w.emitEvent(&WorkflowRunResponseEvent{
			Event:     StepCompletedEvent,
			Timestamp: time.Now(),
			Data:      output,
			Metadata: map[string]interface{}{
				"step_name":  stepName,
				"step_index": i,
				"metrics":    stepMetrics.ToMap(),
			},
		})

		lastOutput = output
	}

	return lastOutput, nil
}

// executeInterfaceSequenceWithStream executes a sequence of mixed step types with streaming
func (w *Workflow) executeInterfaceSequenceWithStream(ctx context.Context, steps []interface{}, execInput *WorkflowExecutionInput, startIdx int) (*StepOutput, error) {
	var lastOutput *StepOutput
	stepInput := &StepInput{
		Message:             execInput.Message,
		AdditionalData:      execInput.AdditionalData,
		Images:              execInput.Images,
		Videos:              execInput.Videos,
		Audio:               execInput.Audio,
		Files:               append([]models.File(nil), execInput.Files...),
		PreviousStepOutputs: make(map[string]*StepOutput),
	}

	// Emit steps execution started event
	w.emitEvent(&WorkflowRunResponseEvent{
		Event:     StepsExecutionStartedEvent,
		Timestamp: time.Now(),
		Metadata: map[string]interface{}{
			"total_steps": len(steps),
		},
	})

	for i := startIdx; i < len(steps); i++ {
		item := steps[i]
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		default:
		}

		// Atualiza o conteúdo anterior com a saída do passo anterior
		// 🔁 Atualiza PreviousStepOutputs com TODAS as saídas armazenadas no workflow
		w.mu.RLock()
		for k, v := range w.stepOutputs {
			stepInput.PreviousStepOutputs[k] = v
		}
		w.mu.RUnlock()

		if lastOutput != nil {
			stepInput.PreviousStepContent = lastOutput.Content
		}

		var output *StepOutput
		var err error

		w.attachProgress(stepInput, stepItemName(item, i), i)

		// Executa o passo com base no tipo
		switch v := item.(type) {
		case *Step:
			// Check if step agent supports streaming
			if v.Agent != nil {
				// Try to cast to streaming agent
				if streamingAgent, ok := v.Agent.(interface {
					RunStream(prompt string, fn func([]byte) error) error
				}); ok {
					// Use streaming
					contentChan := make(chan string, 100)
					errChan := make(chan error, 1)

					// Start streaming in goroutine
					go func() {
						err := streamingAgent.RunStream(stepInput.GetMessageAsString(), func(chunk []byte) error {
							select {
							case contentChan <- string(chunk):
							case <-ctx.Done():
								return ctx.Err()
							}
							return nil
						})
						errChan <- err
					}()

					// Collect streaming content
					var fullContent string
					streamingDone := false
					for !streamingDone {
						select {
						case chunk := <-contentChan:
							fullContent += chunk
							// Emit streaming event
							w.emitEvent(&WorkflowRunResponseEvent{
								Event:     StepOutputEvent,
								Timestamp: time.Now(),
								Data: &StepOutput{
									Content:      chunk,
									StepName:     v.Name,
									ExecutorName: v.GetExecutorName(),
									ExecutorType: v.GetExecutorType(),
								},
								Metadata: map[string]interface{}{
									"step_name":  v.Name,
									"step_index": i,
								},
							})
						case err := <-errChan:
							if err != nil {
								w.metrics.StepsFailed++
								return nil, err
							} else {
								w.metrics.StepsSucceeded++
							}
							streamingDone = true
						case <-ctx.Done():
							return nil, ctx.Err()
						}
					}

					output = &StepOutput{
						Content:      fullContent,
						StepName:     v.Name,
						ExecutorName: v.GetExecutorName(),
						ExecutorType: v.GetExecutorType(),
					}
				} else {
					// Fallback to regular execution
					output, err = v.Execute(ctx, stepInput)
				}
			} else {
				// Non-agent steps use regular execution
				output, err = v.Execute(ctx, stepInput)
			}
		case ExecutorFunc:
			output, err = v(stepInput)
		case func(*StepInput) (*StepOutput, error):
			output, err = v(stepInput)
		case *Loop:
			// Executa o loop
			output, err = v.Execute(ctx, stepInput)
			if err != nil {
				return nil, err
			}
			// ✅ Armazena a saída do loop inteiro
			w.mu.Lock()
			w.stepOutputs[v.Name] = output
			w.mu.Unlock()
			// ✅ Armazena todas as saídas internas do loop (ex: "research")
			if v.CollectOutputs {
				for _, innerOutput := range v.outputs {
					if innerOutput.StepName != "" {
						w.mu.Lock()
						w.stepOutputs[innerOutput.StepName] = innerOutput
						w.mu.Unlock()
					}
				}
			}
			// ✅ Atualiza lastOutput para o próximo passo
			lastOutput = output
		case *Parallel:
			output, err = v.Execute(ctx, stepInput)
		case *Condition:
			output, err = v.Execute(ctx, stepInput)
		case *Router:
			output, err = v.Execute(ctx, stepInput)
		default:
			return nil, fmt.Errorf("unsupported step type at index %d: %T", i, v)
		}

		// Determina o nome do passo
		stepName := fmt.Sprintf("step_%d", i)
		if output != nil && output.StepName != "" {
			stepName = output.StepName
		}

		// Trata erro
		if err != nil {
			w.metrics.StepsFailed++
			return nil, err
		}

		// Atualiza métricas
		w.metrics.StepsExecuted++
		w.metrics.StepsSucceeded++

		// Emite eventos
		w.emitEvent(&WorkflowRunResponseEvent{
			Event:     StepStartedEvent,
			Timestamp: time.Now(),
			Metadata: map[string]interface{}{
				"step_name":  stepName,
				"step_index": i,
			},
		})

		w.emitEvent(&WorkflowRunResponseEvent{
			Event:     StepCompletedEvent,
			Timestamp: time.Now(),
			Data:      output,
			Metadata: map[string]interface{}{
				"step_name":  stepName,
				"step_index": i,
			},
		})

		// Armazena a saída do passo atual (incluindo loops, steps, etc)
		if output != nil {
			w.mu.Lock()
			w.stepOutputs[stepName] = output
			if w.metrics.StepMetrics == nil {
				w.metrics.StepMetrics = make(map[string]*StepMetrics)
			}
			w.metrics.StepMetrics[stepName] = &StepMetrics{
				Success: true,
			}
			w.mu.Unlock()

			// Save checkpoint if durable
			if w.Durable && w.Storage != nil && w.SessionID != "" {
				w.mu.RLock()
				checkpoint := &WorkflowCheckpoint{
					SessionID:   w.SessionID,
					RunID:       w.RunID,
					NextStepIdx: i + 1,
					StepOutputs: make(map[string]*StepOutput),
					UpdatedAt:   time.Now(),
				}
				for k, v := range w.stepOutputs {
					checkpoint.StepOutputs[k] = v
				}
				w.mu.RUnlock()
				w.Storage.SaveCheckpoint(ctx, w.SessionID, checkpoint)
			}

			// Atualiza o PreviousStepOutputs para os próximos passos
			stepInput.PreviousStepOutputs[stepName] = output
			stepInput.Files = appendFiles(stepInput.Files, output)
			w.recordFiles(output)
			lastOutput = output
		}
	}

	return lastOutput, nil
}

// executeFunctionWorkflowWithStream executes a function-based workflow with streaming
func (w *Workflow) executeFunctionWorkflowWithStream(ctx context.Context, fn ExecutorFunc, execInput *WorkflowExecutionInput) (*StepOutput, error) {
	stepInput := &StepInput{
		Message:        execInput.Message,
		AdditionalData: execInput.AdditionalData,
		Images:         execInput.Images,
		Videos:         execInput.Videos,
		Audio:          execInput.Audio,
		Files:          append([]models.File(nil), execInput.Files...),
	}
	w.attachProgress(stepInput, "function_workflow", 0)

	// Emit step started event
	w.emitEvent(&WorkflowRunResponseEvent{
		Event:     StepStartedEvent,
		Timestamp: time.Now(),
		Metadata: map[string]interface{}{
			"step_name": "function_workflow",
		},
	})

	output, err := fn(stepInput)
	w.recordFiles(output)
	if err != nil {
		w.metrics.StepsFailed++
	} else {
		w.metrics.StepsExecuted++
		w.metrics.StepsSucceeded++
	}

	// Emit step completed event
	w.emitEvent(&WorkflowRunResponseEvent{
		Event:     StepCompletedEvent,
		Timestamp: time.Now(),
		Data:      output,
		Metadata: map[string]interface{}{
			"step_name": "function_workflow",
		},
	})

	return output, err
}

// executeStepSequence executes a sequence of steps
func (w *Workflow) executeStepSequence(ctx context.Context, steps []*Step, execInput *WorkflowExecutionInput, startIdx int) (*StepOutput, error) {
	var lastOutput *StepOutput
	stepInput := &StepInput{
		Message:             execInput.Message,
		AdditionalData:      execInput.AdditionalData,
		Images:              execInput.Images,
		Videos:              execInput.Videos,
		Audio:               execInput.Audio,
		Files:               append([]models.File(nil), execInput.Files...),
		PreviousStepOutputs: make(map[string]*StepOutput),
	}

	for i := startIdx; i < len(steps); i++ {
		step := steps[i]
		// Check context cancellation
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		default:
		}

		// 🔁 Atualiza PreviousStepOutputs com TODAS as saídas armazenadas no workflow
		w.mu.RLock()
		for k, v := range w.stepOutputs {
			stepInput.PreviousStepOutputs[k] = v
		}
		w.mu.RUnlock()

		// 🔄 Atualiza PreviousStepContent com a saída do passo anterior
		if lastOutput != nil {
			stepInput.PreviousStepContent = lastOutput.Content
		}

		// Get step name for events
		stepName := fmt.Sprintf("step_%d", i)
		if step.Name != "" {
			stepName = step.Name
		}

		w.attachProgress(stepInput, stepName, i)

		// Emit step started event
		w.emitEvent(&WorkflowRunResponseEvent{
			Event:     StepStartedEvent,
			Timestamp: time.Now(),
			Metadata: map[string]interface{}{
				"step_name":  stepName,
				"step_index": i,
			},
		})

		// Execute step
		stepMetrics := &StepMetrics{
			StartTime: time.Now(),
		}
		output, err := step.Execute(ctx, stepInput)
		stepMetrics.EndTime = time.Now()
		stepMetrics.DurationMs = stepMetrics.EndTime.Sub(stepMetrics.StartTime).Milliseconds()

		if err != nil {
			stepMetrics.Success = false
			stepMetrics.Error = err.Error()
			w.metrics.StepsFailed++
			if !step.SkipOnFailure {
				return nil, fmt.Errorf("step '%s' failed: %w", stepName, err)
			}
		} else {
			stepMetrics.Success = true
			w.metrics.StepsSucceeded++
		}

		// Store step output and metrics
		w.mu.Lock()
		w.stepOutputs[stepName] = output
		w.metrics.StepMetrics[stepName] = stepMetrics
		w.metrics.StepsExecuted++
		w.mu.Unlock()

		// Save checkpoint if durable
		if w.Durable && w.Storage != nil && w.SessionID != "" {
			w.mu.RLock()
			checkpoint := &WorkflowCheckpoint{
				SessionID:   w.SessionID,
				RunID:       w.RunID,
				NextStepIdx: i + 1,
				StepOutputs: make(map[string]*StepOutput),
				UpdatedAt:   time.Now(),
			}
			for k, v := range w.stepOutputs {
				checkpoint.StepOutputs[k] = v
			}
			w.mu.RUnlock()
			w.Storage.SaveCheckpoint(ctx, w.SessionID, checkpoint)
		}

		// Update step input for next iteration
		stepInput.PreviousStepOutputs[stepName] = output
		stepInput.Files = appendFiles(stepInput.Files, output)
		w.recordFiles(output)

		// Emit step completed event
		w.emitEvent(&WorkflowRunResponseEvent{
			Event:     StepCompletedEvent,
			Timestamp: time.Now(),
			Data:      output,
			Metadata: map[string]interface{}{
				"step_name":  stepName,
				"step_index": i,
				"metrics":    stepMetrics.ToMap(),
			},
		})

		lastOutput = output
	}

	return lastOutput, nil
}

// executeInterfaceSequence executes a sequence of mixed step types
func (w *Workflow) executeInterfaceSequence(ctx context.Context, steps []interface{}, execInput *WorkflowExecutionInput, startIdx int) (*StepOutput, error) {
	var lastOutput *StepOutput
	stepInput := &StepInput{
		Message:             execInput.Message,
		AdditionalData:      execInput.AdditionalData,
		Images:              execInput.Images,
		Videos:              execInput.Videos,
		Audio:               execInput.Audio,
		Files:               append([]models.File(nil), execInput.Files...),
		PreviousStepOutputs: make(map[string]*StepOutput),
	}

	// Emit steps execution started event
	w.emitEvent(&WorkflowRunResponseEvent{
		Event:     StepsExecutionStartedEvent,
		Timestamp: time.Now(),
		Metadata: map[string]interface{}{
			"total_steps": len(steps),
		},
	})

	for i := startIdx; i < len(steps); i++ {
		item := steps[i]
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		default:
		}

		// Atualiza o conteúdo anterior com a saída do passo anterior
		// 🔁 Atualiza PreviousStepOutputs com TODAS as saídas armazenadas no workflow
		w.mu.RLock()
		for k, v := range w.stepOutputs {
			stepInput.PreviousStepOutputs[k] = v
		}
		w.mu.RUnlock()

		if lastOutput != nil {
			stepInput.PreviousStepContent = lastOutput.Content
		}

		var output *StepOutput
		var err error

		w.attachProgress(stepInput, stepItemName(item, i), i)

		// Executa o passo com base no tipo
		switch v := item.(type) {
		case *Step:
			output, err = v.Execute(ctx, stepInput)
		case ExecutorFunc:
			output, err = v(stepInput)
		case func(*StepInput) (*StepOutput, error):
			output, err = v(stepInput)
		case *Loop:
			// Executa o loop
			output, err = v.Execute(ctx, stepInput)
			if err != nil {
				return nil, err
			}
			// ✅ Armazena a saída do loop inteiro
			w.mu.Lock()
			w.stepOutputs[v.Name] = output
			w.mu.Unlock()
			// ✅ Armazena todas as saídas internas do loop (ex: "research")
			if v.CollectOutputs {
				for _, innerOutput := range v.outputs {
					if innerOutput.StepName != "" {
						w.mu.Lock()
						w.stepOutputs[innerOutput.StepName] = innerOutput
						w.mu.Unlock()
					}
				}
			}
			// ✅ Atualiza lastOutput para o próximo passo
			lastOutput = output
		case *Parallel:
			output, err = v.Execute(ctx, stepInput)
		case *Condition:
			output, err = v.Execute(ctx, stepInput)
		case *Router:
			output, err = v.Execute(ctx, stepInput)
		default:
			return nil, fmt.Errorf("unsupported step type at index %d: %T", i, v)
		}

		// Determina o nome do passo
		stepName := fmt.Sprintf("step_%d", i)
		if output != nil && output.StepName != "" {
			stepName = output.StepName
		}

		// Trata erro
		if err != nil {
			w.metrics.StepsFailed++
			return nil, err
		}

		// Atualiza métricas
		w.metrics.StepsExecuted++
		w.metrics.StepsSucceeded++

		// Emite eventos
		w.emitEvent(&WorkflowRunResponseEvent{
			Event:     StepStartedEvent,
			Timestamp: time.Now(),
			Metadata: map[string]interface{}{
				"step_name":  stepName,
				"step_index": i,
			},
		})

		w.emitEvent(&WorkflowRunResponseEvent{
			Event:     StepCompletedEvent,
			Timestamp: time.Now(),
			Data:      output,
			Metadata: map[string]interface{}{
				"step_name":  stepName,
				"step_index": i,
			},
		})

		// Armazena a saída do passo atual (incluindo loops, steps, etc)
		if output != nil {
			w.mu.Lock()
			w.stepOutputs[stepName] = output
			if w.metrics.StepMetrics == nil {
				w.metrics.StepMetrics = make(map[string]*StepMetrics)
			}
			w.metrics.StepMetrics[stepName] = &StepMetrics{
				Success: true,
			}
			w.mu.Unlock()

			// Save checkpoint if durable
			if w.Durable && w.Storage != nil && w.SessionID != "" {
				w.mu.RLock()
				checkpoint := &WorkflowCheckpoint{
					SessionID:   w.SessionID,
					RunID:       w.RunID,
					NextStepIdx: i + 1,
					StepOutputs: make(map[string]*StepOutput),
					UpdatedAt:   time.Now(),
				}
				for k, v := range w.stepOutputs {
					checkpoint.StepOutputs[k] = v
				}
				w.mu.RUnlock()
				w.Storage.SaveCheckpoint(ctx, w.SessionID, checkpoint)
			}

			// Atualiza o PreviousStepOutputs para os próximos passos
			stepInput.PreviousStepOutputs[stepName] = output
			stepInput.Files = appendFiles(stepInput.Files, output)
			w.recordFiles(output)
			lastOutput = output
		}
	}

	return lastOutput, nil
}

// executeFunctionWorkflow executes a function-based workflow
func (w *Workflow) executeFunctionWorkflow(ctx context.Context, fn ExecutorFunc, execInput *WorkflowExecutionInput) (*StepOutput, error) {
	stepInput := &StepInput{
		Message:        execInput.Message,
		AdditionalData: execInput.AdditionalData,
		Images:         execInput.Images,
		Videos:         execInput.Videos,
		Audio:          execInput.Audio,
		Files:          append([]models.File(nil), execInput.Files...),
	}
	w.attachProgress(stepInput, "function_workflow", 0)

	// Emit step started event
	w.emitEvent(&WorkflowRunResponseEvent{
		Event:     StepStartedEvent,
		Timestamp: time.Now(),
		Metadata: map[string]interface{}{
			"step_name": "function_workflow",
		},
	})

	output, err := fn(stepInput)
	w.recordFiles(output)
	if err != nil {
		w.metrics.StepsFailed++
	} else {
		w.metrics.StepsExecuted++
		w.metrics.StepsSucceeded++
	}

	// Emit step completed event
	w.emitEvent(&WorkflowRunResponseEvent{
		Event:     StepCompletedEvent,
		Timestamp: time.Now(),
		Data:      output,
		Metadata: map[string]interface{}{
			"step_name": "function_workflow",
		},
	})

	return output, err
}

// createExecutionInput creates a WorkflowExecutionInput from various input types
func (w *Workflow) createExecutionInput(input interface{}) *WorkflowExecutionInput {
	switch v := input.(type) {
	case *WorkflowExecutionInput:
		return v
	case WorkflowExecutionInput:
		return &v
	case string:
		return &WorkflowExecutionInput{Message: v}
	case map[string]interface{}:
		// Check if it's already a structured input
		if msg, ok := v["message"]; ok {
			execInput := &WorkflowExecutionInput{Message: msg}
			if additionalData, ok := v["additional_data"].(map[string]interface{}); ok {
				execInput.AdditionalData = additionalData
			}
			if files, ok := v["files"].([]models.File); ok {
				execInput.Files = files
			}
			return execInput
		}
		return &WorkflowExecutionInput{Message: v}
	default:
		return &WorkflowExecutionInput{Message: input}
	}
}

// emitEvent emits a workflow event to registered handlers
func (w *Workflow) emitEvent(event *WorkflowRunResponseEvent) {
	// Skip if event should be skipped
	for _, skipEvent := range w.EventsToSkip {
		if event.Event == skipEvent {
			return
		}
	}

	// Store event if configured
	if w.StoreEvents {
		// TODO: Implement event storage
	}

	// Call registered event handlers
	w.mu.RLock()
	handlers := w.eventHandlers[event.Event]
	w.mu.RUnlock()

	for _, handler := range handlers {
		handler(event)
	}

	// Stream via WebSocket if configured
	if w.WebSocketHandler != nil && w.Stream {
		if w.StreamIntermediateSteps || event.Event == WorkflowCompletedEvent {
			w.WebSocketHandler.SendEvent(event)
		}
	}
}

// OnEvent registers an event handler for a specific event type
func (w *Workflow) OnEvent(event WorkflowRunEvent, handler func(*WorkflowRunResponseEvent)) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.eventHandlers[event] = append(w.eventHandlers[event], handler)
}

// formatAgentOutput formats and displays agent output with visual styling
// This mirrors the improvements made in agno-coder for better UX
func formatAgentOutput(output string, stepName string) string {
	if output == "" {
		return fmt.Sprintf("[No output from agent - %s]", stepName)
	}
	return output
}

// saveSession saves the current workflow session
func (w *Workflow) saveSession(ctx context.Context) error {
	if w.Storage == nil || w.SessionID == "" {
		return nil
	}

	session := &WorkflowSession{
		SessionID:      w.SessionID,
		WorkflowID:     w.WorkflowID,
		State:          w.WorkflowSessionState,
		UpdatedAt:      time.Now(),
		LastAccessedAt: time.Now(),
	}

	if w.WorkflowSession != nil {
		session.CreatedAt = w.WorkflowSession.CreatedAt
	} else {
		session.CreatedAt = time.Now()
	}

	return w.Storage.SaveSession(ctx, session)
}

// loadSession loads a workflow session
func (w *Workflow) loadSession(ctx context.Context) error {
	if w.Storage == nil || w.SessionID == "" {
		return nil
	}

	session, err := w.Storage.LoadSession(ctx, w.SessionID)
	if err != nil {
		return err
	}

	w.WorkflowSession = session
	w.WorkflowSessionState = session.State
	return nil
}

// GetStepOutput returns the output of a specific step
func (w *Workflow) GetStepOutput(stepName string) *StepOutput {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.stepOutputs[stepName]
}

// validateInput validates the input against the InputSchema if configured
func (w *Workflow) validateInput(input interface{}) error {
	if w.InputSchema == nil {
		return nil
	}

	// Get the schema type
	schemaType := reflect.TypeOf(w.InputSchema)
	if schemaType == nil {
		return fmt.Errorf("input schema is nil")
	}

	// Handle pointer types
	if schemaType.Kind() == reflect.Ptr {
		schemaType = schemaType.Elem()
	}

	// Get the input type
	inputType := reflect.TypeOf(input)
	if inputType == nil {
		return fmt.Errorf("input is nil, expected %s", schemaType.Name())
	}

	// Handle pointer types in input
	if inputType.Kind() == reflect.Ptr {
		inputType = inputType.Elem()
	}

	// Check if types match
	if inputType != schemaType {
		return fmt.Errorf("input type mismatch: expected %s, got %s", schemaType.Name(), inputType.Name())
	}

	// If input is a struct, validate required fields
	if schemaType.Kind() == reflect.Struct {
		inputValue := reflect.ValueOf(input)
		if inputValue.Kind() == reflect.Ptr {
			inputValue = inputValue.Elem()
		}

		// Iterate through struct fields
		for i := 0; i < schemaType.NumField(); i++ {
			field := schemaType.Field(i)
			fieldValue := inputValue.Field(i)

			// Check for required tag
			if tag := field.Tag.Get("validate"); tag == "required" {
				// Check if field is zero value
				if fieldValue.IsZero() {
					return fmt.Errorf("required field '%s' is missing or zero", field.Name)
				}
			}
		}
	}

	return nil
}

// GetMetrics returns the workflow metrics
func (w *Workflow) GetMetrics() *WorkflowMetrics {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.metrics
}

// PrintResponse prints the workflow response in a formatted way
func (w *Workflow) PrintResponse(input interface{}, markdown bool) {
	utils.SetMarkdownMode(markdown)
	if w.Stream {
		w.printStreamingResponse(input, markdown, w.Stream)
	} else {
		w.printStaticResponse(input, markdown)
	}
}

// printStaticResponse prints a static workflow response with improved output visibility
func (w *Workflow) printStaticResponse(input interface{}, markdown bool) {
	start := time.Now()
	ctx := context.Background()

	// Thinking panel use input
	msg := input
	switch v := input.(type) {
	case string:
		msg = v
	case *WorkflowExecutionInput:
		msg = v.Message
	case WorkflowExecutionInput:
		msg = v.Message
	}

	spinnerResponse := utils.ThinkingPanel(msg.(string))
	response, err := w.Run(ctx, input)
	if err != nil {
		utils.ErrorPanel(err)
		return
	}

	// Response panel - ensure content is always visible (improvement from agno-coder)
	content := ""
	if response.Content != nil {
		switch v := response.Content.(type) {
		case string:
			content = v
		default:
			// Try to extract text content from complex objects
			if contentMap, ok := v.(map[string]interface{}); ok {
				if textContent, exists := contentMap["text_content"]; exists {
					if textStr, ok := textContent.(string); ok {
						content = textStr
					} else {
						content = fmt.Sprintf("%v", textContent)
					}
				} else if parsedOutput, exists := contentMap["parsed_output"]; exists {
					if parsedStr, ok := parsedOutput.(string); ok {
						content = parsedStr
					} else {
						content = fmt.Sprintf("%v", parsedOutput)
					}
				} else {
					// Fallback: try to find any string field
					for _, value := range contentMap {
						if strValue, ok := value.(string); ok && len(strValue) > 10 {
							content = strValue
							break
						}
					}
					if content == "" {
						data, _ := json.MarshalIndent(v, "", "  ")
						content = string(data)
					}
				}
			} else {
				content = fmt.Sprintf("%v", v)
			}
		}
	}

	// Format output to ensure it's always visible
	if content == "" {
		content = formatAgentOutput("", "Workflow Result")
	}

	utils.ResponsePanel(content, spinnerResponse, start, markdown)
}

// printStreamingResponse prints a streaming workflow response with real-time UI updates
func (w *Workflow) printStreamingResponse(input interface{}, markdown bool, stream bool) {
	start := time.Now()
	ctx := context.Background()

	msg := input
	switch v := input.(type) {
	case string:
		msg = v
	case *WorkflowExecutionInput:
		msg = v.Message
	case WorkflowExecutionInput:
		msg = v.Message
	}

	// Thinking panel
	spinnerResponse := utils.ThinkingPanel(msg.(string))

	// Start streaming panel
	contentChan := utils.StartSimplePanel(spinnerResponse, start, markdown)

	// Shared state for accumulating ALL content from ALL steps
	var globalContent strings.Builder
	var mu sync.Mutex
	var currentStepName string

	// Map of step names to colors for professional visual distinction
	stepColors := map[string]string{
		"Analysis":   "cyan",
		"Planning":   "blue",
		"Execution":  "green",
		"Validation": "yellow",
		"Debugging":  "magenta",
	}

	// Clear any existing StepOutputEvent handlers to prevent accumulation
	w.mu.Lock()
	w.eventHandlers[StepOutputEvent] = nil
	w.mu.Unlock()

	// Create an event handler to capture streaming events from ALL steps
	// This event handler now uses formatAgentOutput to ensure all outputs are visible
	w.OnEvent(StepOutputEvent, func(event *WorkflowRunResponseEvent) {
		if output, ok := event.Data.(*StepOutput); ok {
			if content, ok := output.Content.(string); ok {
				mu.Lock()
				defer mu.Unlock()

				// Check if we're starting a new step
				if output.StepName != "" && output.StepName != currentStepName {
					// New step starting - add a separator if not the first step
					if currentStepName != "" && globalContent.Len() > 0 {
						globalContent.WriteString("\n\n")
					}
					currentStepName = output.StepName
				}

				// Format output to ensure it's always visible (improvement from agno-coder)
				formattedContent := formatAgentOutput(content, output.StepName)

				// Add this chunk to the global content
				globalContent.WriteString(formattedContent)

				// Get color for this step
				color := stepColors[output.StepName]
				if color == "" {
					color = "white"
				}

				// Send only the new chunk to the panel with agent info and color
				select {
				case contentChan <- utils.ContentUpdateMsg{
					PanelName: "Response",
					Content:   formattedContent,
					AgentName: output.StepName,
					Color:     color,
				}:
				default:
					// Channel is full or closed, skip
				}
			}
		}
	})

	// Run workflow with streaming
	_, err := w.RunWithStream(ctx, input, stream)

	// Wait until the panel is on the screen.
	utils.ClosePanel(contentChan)

	// Clear the event handler after use to prevent memory leaks
	w.mu.Lock()
	w.eventHandlers[StepOutputEvent] = nil
	w.mu.Unlock()

	if err != nil {
		utils.ErrorPanel(err)
		return
	}

	// Response is already shown through streaming events
	// No need to print final content
}
