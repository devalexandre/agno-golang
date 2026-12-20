package mcpserver

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strconv"
	"sync"
	"time"

	"github.com/devalexandre/agno-golang/agno/os/component"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// MCP Tasks extension (io.modelcontextprotocol/tasks): a run tool call returns a
// task at once, and the client follows it with tasks/get, answers questions with
// tasks/update and stops it with tasks/cancel.

const (
	// TasksExtension is the extension id, as clients declare it.
	TasksExtension = "io.modelcontextprotocol/tasks"

	methodTasksGet    = "tasks/get"
	methodTasksUpdate = "tasks/update"
	methodTasksCancel = "tasks/cancel"

	// taskPollInterval is the polling pace suggested to clients.
	taskPollInterval = 2 * time.Second
	// taskKeepFor is how long a task is kept once it finished, or while it waits
	// for an answer.
	taskKeepFor = time.Hour
	// maxTasks bounds the tasks kept in memory. A run tool call made when every
	// slot holds a running task is served without a task.
	maxTasks = 1000
)

const (
	taskWorking       = "working"
	taskInputRequired = "input_required"
	taskCompleted     = "completed"
	taskFailed        = "failed"
	taskCancelled     = "cancelled"
)

// runTask is a run started by a tool call that returned a task.
type runTask struct {
	id     string
	caller string // authenticated caller, "" when anonymous
	comp   component.Component
	req    *mcp.CallToolRequest // for the client's capabilities only
	userID string
	runID  string
	ctx    context.Context
	stop   context.CancelFunc

	// Guarded by taskStore.mu.
	status   string
	message  string
	created  time.Time
	updated  time.Time
	expires  time.Time // zero while the run is working
	call     *pausedCall
	asked    map[string]question // outstanding questions by request key
	answered map[string]*mcp.ElicitResult
	result   *mcp.CallToolResult
	failure  *jsonrpc.Error
}

func (t *runTask) finished() bool {
	return t.status == taskCompleted || t.status == taskFailed || t.status == taskCancelled
}

// taskStore keeps the tasks of this process. Like the paused calls, they do not
// survive a restart and are not shared between replicas.
type taskStore struct {
	mu    sync.Mutex
	tasks map[string]*runTask
}

// add stores the task, making room by dropping expired tasks and then the one
// that expires first. It returns false when every slot holds a running task.
func (st *taskStore) add(t *runTask) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	now := time.Now()
	if st.tasks == nil {
		st.tasks = map[string]*runTask{}
	}
	var oldest *runTask
	for id, other := range st.tasks {
		switch {
		case other.expires.IsZero():
		case now.After(other.expires):
			st.dropLocked(id, other)
		case oldest == nil || other.expires.Before(oldest.expires):
			oldest = other
		}
	}
	if len(st.tasks) >= maxTasks {
		if oldest == nil {
			return false
		}
		st.dropLocked(oldest.id, oldest)
	}
	st.tasks[t.id] = t
	return true
}

// dropLocked forgets a task. A task waiting for an answer has no run going, so
// nothing is left behind; its run stays paused.
func (st *taskStore) dropLocked(id string, t *runTask) {
	delete(st.tasks, id)
	t.stop()
}

// lookup returns the task of this caller. A task of another caller is reported
// as missing, so its id cannot be confirmed by trying it.
func (st *taskStore) lookup(id, caller string) (*runTask, error) {
	st.mu.Lock()
	defer st.mu.Unlock()
	t, ok := st.tasks[id]
	if ok && !t.expires.IsZero() && time.Now().After(t.expires) {
		st.dropLocked(id, t)
		ok = false
	}
	if !ok || t.caller != caller {
		return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: fmt.Sprintf("task %q not found: it does not exist, it expired, or the server restarted", id)}
	}
	return t, nil
}

// taskSlot carries a task from the run tool handler to the tools/call
// middleware, which returns it in place of the tool result.
type taskSlot struct{ task *runTask }

type taskSlotKey struct{}

// wantsTask reports whether a run tool call may return a task: the server
// enabled tasks and the client declared the extension on this request.
func (s *Server) wantsTask(ctx context.Context, req *mcp.CallToolRequest) (*taskSlot, bool) {
	if !s.cfg.EnableTasks || req == nil || req.Params == nil || isAnswer(req) || req.ProtocolVersion() < protocolInputRequests {
		return nil, false
	}
	slot, _ := ctx.Value(taskSlotKey{}).(*taskSlot)
	return slot, slot != nil && declaresTasks(req.ClientCapabilities())
}

func declaresTasks(caps *mcp.ClientCapabilities) bool {
	if caps == nil {
		return false
	}
	_, ok := caps.Extensions[TasksExtension]
	return ok
}

// tasksMiddleware returns the task that a run tool handler started, instead of
// its placeholder result.
func (s *Server) tasksMiddleware(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		if method != "tools/call" {
			return next(ctx, method, req)
		}
		slot := &taskSlot{}
		res, err := next(context.WithValue(ctx, taskSlotKey{}, slot), method, req)
		if err != nil || slot.task == nil {
			return res, err
		}
		s.tasks.mu.Lock()
		defer s.tasks.mu.Unlock()
		return &createTaskResult{ResultType: "task", taskFields: slot.task.fieldsLocked()}, nil
	}
}

// startTask runs the component in the background. It returns false, and starts
// nothing, when there is no room for another task.
func (s *Server) startTask(ctx context.Context, slot *taskSlot, req *mcp.CallToolRequest, c component.Component, rr component.RunRequest) bool {
	// The run outlives the call: it keeps the caller's values, not its deadline.
	runCtx, stop := context.WithCancel(context.WithoutCancel(ctx))
	now := time.Now().UTC()
	t := &runTask{
		id: rand.Text(), caller: callerID(ctx), comp: c, req: req, userID: rr.UserID, runID: rr.RunID,
		ctx: runCtx, stop: stop, status: taskWorking, created: now, updated: now,
	}
	if !s.tasks.add(t) {
		stop()
		return false
	}
	slot.task = t
	go func() {
		defer s.recoverTask(t)
		// No progress notifications: the extension does not carry them.
		res, err := component.Stream(runCtx, c, rr, nil)
		s.settle(t, res, err, 0)
	}()
	return true
}

// recoverTask fails the task instead of crashing the server.
func (s *Server) recoverTask(t *runTask) {
	if r := recover(); r != nil {
		log.Printf("mcp: task %s: run panicked: %v", t.id, r)
		s.tasks.mu.Lock()
		defer s.tasks.mu.Unlock()
		s.endLocked(t, taskFailed, "", nil, &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: "the run stopped unexpectedly"})
	}
}

// settle records what a run returned: a question for the client's user, or the
// result. Errors end the task as completed with an error result, as they do
// without tasks.
func (s *Server) settle(t *runTask, res *component.RunResult, err error, round int) {
	if err == nil && res.Status == component.StatusPaused && round < maxElicitationRounds {
		if questions := s.questionsFor(t.req, t.comp, res); questions != nil {
			s.tasks.mu.Lock()
			defer s.tasks.mu.Unlock()
			if t.finished() {
				return
			}
			t.status, t.message = taskInputRequired, "Waiting for the user's answer."
			t.call = &pausedCall{comp: t.comp, res: res, userID: t.userID, caller: t.caller, questions: questions, round: round}
			t.asked, t.answered = map[string]question{}, map[string]*mcp.ElicitResult{}
			for _, q := range questions {
				// Keys are never reused within a task, as the extension requires.
				t.asked[strconv.Itoa(round)+":"+q.id] = q
			}
			t.updated = time.Now().UTC()
			t.expires = t.updated.Add(taskKeepFor)
			return
		}
	}
	var result *mcp.CallToolResult
	if err != nil {
		result = errorResult(err)
	} else {
		result = s.runResult(t.comp, res)
	}
	s.tasks.mu.Lock()
	defer s.tasks.mu.Unlock()
	s.endLocked(t, taskCompleted, "", result, nil)
}

// endLocked moves the task to a final status, unless it already has one (a
// cancelled task keeps that status when its run returns).
func (s *Server) endLocked(t *runTask, status, message string, result *mcp.CallToolResult, failure *jsonrpc.Error) {
	if t.finished() {
		return
	}
	t.status, t.message, t.result, t.failure = status, message, result, failure
	t.call, t.asked, t.answered = nil, nil, nil
	t.updated = time.Now().UTC()
	t.expires = t.updated.Add(taskKeepFor)
	t.stop()
}

// ---------------------------------------------------------------- wire

type taskFields struct {
	TaskID         string `json:"taskId"`
	Status         string `json:"status"`
	StatusMessage  string `json:"statusMessage,omitempty"`
	CreatedAt      string `json:"createdAt"`
	LastUpdatedAt  string `json:"lastUpdatedAt"`
	TTLMs          *int64 `json:"ttlMs"`
	PollIntervalMs int64  `json:"pollIntervalMs,omitempty"`
}

type createTaskResult struct {
	mcp.ResultBase
	ResultType string `json:"resultType"`
	taskFields
}

type getTaskResult struct {
	mcp.ResultBase
	ResultType string `json:"resultType"`
	taskFields
	InputRequests mcp.InputRequestMap `json:"inputRequests,omitempty"`
	Result        *mcp.CallToolResult `json:"result,omitempty"`
	Error         *jsonrpc.Error      `json:"error,omitempty"`
}

type ackResult struct {
	mcp.ResultBase
	ResultType string `json:"resultType"`
}

type taskIDParams struct {
	mcp.ParamsBase
	TaskID string `json:"taskId"`
}

type updateTaskParams struct {
	mcp.ParamsBase
	TaskID         string               `json:"taskId"`
	InputResponses mcp.InputResponseMap `json:"inputResponses"`
}

// fieldsLocked describes the task. ttlMs is null while the run works, since a
// working task is never dropped; then it says when the task will be.
func (t *runTask) fieldsLocked() taskFields {
	f := taskFields{
		TaskID: t.id, Status: t.status, StatusMessage: t.message,
		CreatedAt: t.created.Format(time.RFC3339Nano), LastUpdatedAt: t.updated.Format(time.RFC3339Nano),
		PollIntervalMs: taskPollInterval.Milliseconds(),
	}
	if !t.expires.IsZero() {
		f.TTLMs = ptr(t.expires.Sub(t.created).Milliseconds())
	}
	return f
}

// ---------------------------------------------------------------- methods

// registerTasks declares the extension's methods. Each one needs the caller to
// declare the extension, and only reaches the caller's own tasks.
func (s *Server) registerTasks() error {
	if !s.cfg.EnableTasks {
		return nil
	}
	s.mcp.AddReceivingMiddleware(s.tasksMiddleware)
	if err := mcp.AddReceivingCustomRequestHandler(s.mcp, methodTasksGet, func(ctx context.Context, req *mcp.ServerRequest[*taskIDParams]) (*getTaskResult, error) {
		t, err := taskFor(s, ctx, req, req.Params.taskID())
		if err != nil {
			return nil, err
		}
		return s.getTask(t), nil
	}); err != nil {
		return err
	}
	if err := mcp.AddReceivingCustomRequestHandler(s.mcp, methodTasksUpdate, func(ctx context.Context, req *mcp.ServerRequest[*updateTaskParams]) (*ackResult, error) {
		id := ""
		if req.Params != nil {
			id = req.Params.TaskID
		}
		t, err := taskFor(s, ctx, req, id)
		if err != nil {
			return nil, err
		}
		if err := s.updateTask(t, req.Params.InputResponses); err != nil {
			return nil, err
		}
		return &ackResult{ResultType: "complete"}, nil
	}); err != nil {
		return err
	}
	return mcp.AddReceivingCustomRequestHandler(s.mcp, methodTasksCancel, func(ctx context.Context, req *mcp.ServerRequest[*taskIDParams]) (*ackResult, error) {
		t, err := taskFor(s, ctx, req, req.Params.taskID())
		if err != nil {
			return nil, err
		}
		s.cancelTask(t)
		return &ackResult{ResultType: "complete"}, nil
	})
}

func (p *taskIDParams) taskID() string {
	if p == nil {
		return ""
	}
	return p.TaskID
}

// taskFor checks the request and finds the caller's task.
func taskFor[P mcp.Params](s *Server, ctx context.Context, req *mcp.ServerRequest[P], id string) (*runTask, error) {
	if !declaresTasks(req.ClientCapabilities()) {
		caps := &mcp.ClientCapabilities{}
		caps.AddExtension(TasksExtension, nil)
		data, _ := json.Marshal(mcp.MissingRequiredClientCapabilityData{RequiredCapabilities: caps})
		return nil, &jsonrpc.Error{Code: mcp.CodeMissingRequiredClientCapabilities, Message: "Missing required client capability", Data: data}
	}
	if id == "" {
		return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "taskId is required"}
	}
	if req.Extra != nil && req.Extra.Header != nil {
		ctx = identityFromHeader(ctx, req.Extra.Header)
	}
	return s.tasks.lookup(id, callerID(ctx))
}

func (s *Server) getTask(t *runTask) *getTaskResult {
	s.tasks.mu.Lock()
	defer s.tasks.mu.Unlock()
	out := &getTaskResult{ResultType: "complete", taskFields: t.fieldsLocked(), Result: t.result, Error: t.failure}
	if t.status == taskInputRequired {
		out.InputRequests = mcp.InputRequestMap{}
		for key, q := range t.asked {
			if t.answered[key] == nil {
				out.InputRequests[key] = q.params()
			}
		}
	}
	return out
}

// updateTask records answers. Keys that are not outstanding are ignored, as the
// extension asks; an answer that does not fit its form is refused whole. Once
// every question has an answer, the run continues in the background.
func (s *Server) updateTask(t *runTask, responses mcp.InputResponseMap) error {
	s.tasks.mu.Lock()
	defer s.tasks.mu.Unlock()
	if t.status != taskInputRequired {
		return nil
	}
	accepted := map[string]*mcp.ElicitResult{}
	for key, r := range responses {
		q, ok := t.asked[key]
		if !ok || t.answered[key] != nil {
			continue
		}
		a, ok := r.(*mcp.ElicitResult)
		if !ok {
			return &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: fmt.Sprintf("the response to %q must answer an elicitation", key)}
		}
		if a.Action == "accept" {
			if _, ok := validContent(q.schema, a.Content); !ok {
				return &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: fmt.Sprintf("the answer to %q does not fit its form", key)}
			}
		}
		accepted[key] = a
	}
	for key, a := range accepted {
		t.answered[key] = a
	}
	if len(accepted) == 0 || len(t.answered) < len(t.asked) {
		return nil
	}
	call := t.call
	answers := make(map[string]*mcp.ElicitResult, len(t.asked))
	for key, q := range t.asked {
		answers[q.id] = t.answered[key]
	}
	t.status, t.message = taskWorking, ""
	t.call, t.asked, t.answered = nil, nil, nil
	t.updated, t.expires = time.Now().UTC(), time.Time{}
	go func() {
		defer s.recoverTask(t)
		next, done, err := s.continueAnswered(t.ctx, call, answers)
		if err != nil || done {
			s.settle(t, next, err, maxElicitationRounds)
			return
		}
		s.settle(t, next, nil, call.round+1)
	}()
	return nil
}

// cancelTask stops the task. It is cancelled at once; a component that cannot be
// interrupted may still finish its run, whose result is then dropped.
func (s *Server) cancelTask(t *runTask) {
	s.tasks.mu.Lock()
	if t.finished() {
		s.tasks.mu.Unlock()
		return
	}
	waiting := t.status == taskInputRequired
	s.endLocked(t, taskCancelled, "Cancelled by the client.", nil, nil)
	s.tasks.mu.Unlock()
	if waiting {
		return // no run is going: it stays paused
	}
	ok, err := component.Cancel(context.Background(), t.comp, t.runID)
	if ok && err == nil {
		return
	}
	if err != nil && !errors.Is(err, component.ErrNotSupported) {
		log.Printf("mcp: task %s: cancel run %s: %v", t.id, t.runID, err)
	}
	s.tasks.mu.Lock()
	defer s.tasks.mu.Unlock()
	t.message = "Cancelled by the client. The run could not be interrupted: it may still finish in the background, and its result will not be reported."
}
