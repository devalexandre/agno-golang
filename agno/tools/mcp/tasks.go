package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// MCP Tasks extension (io.modelcontextprotocol/tasks): the server may answer a
// tool call with a task, which the client follows until it ends.

const (
	// TasksExtension is the extension id.
	TasksExtension = "io.modelcontextprotocol/tasks"

	// DefaultTaskTimeout is how long a tool call waits for its task by default.
	DefaultTaskTimeout = 30 * time.Minute

	methodTasksGet    = "tasks/get"
	methodTasksUpdate = "tasks/update"
	methodTasksCancel = "tasks/cancel"

	// taskMetaKey carries a task from the connection to callTool, inside the
	// result's _meta. It never leaves this process.
	taskMetaKey = "agno.local/task"

	// Bounds for the server's pollIntervalMs.
	minTaskPoll     = 100 * time.Millisecond
	maxTaskPoll     = 30 * time.Second
	defaultTaskPoll = time.Second

	// taskGetAttempts is how many times a failed tasks/get is sent before the
	// task is given up; tasks/get only reads, so sending it again is safe.
	taskGetAttempts = 3
	// taskCancelTimeout bounds the tasks/cancel sent when the wait ends early.
	taskCancelTimeout = 5 * time.Second
)

// EnableTasks lets the server run long tools as tasks. Call it before Connect.
// A tool call then waits for its task, up to timeout (0 means
// DefaultTaskTimeout), answering the questions of the task with OnElicitation,
// and cancels it on the server when the wait ends early. Servers that do not
// support tasks are not affected.
func (m *MCPTool) EnableTasks(timeout time.Duration) {
	if timeout <= 0 {
		timeout = DefaultTaskTimeout
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.tasks, m.taskTimeout = true, timeout
}

// ---------------------------------------------------------------- wire

type taskState struct {
	TaskID         string `json:"taskId"`
	Status         string `json:"status"`
	StatusMessage  string `json:"statusMessage,omitempty"`
	PollIntervalMs *int64 `json:"pollIntervalMs,omitempty"`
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

type getTaskResult struct {
	mcp.ResultBase
	taskState
	InputRequests mcp.InputRequestMap `json:"inputRequests,omitempty"`
	Result        json.RawMessage     `json:"result,omitempty"`
	Error         *jsonrpc.Error      `json:"error,omitempty"`
}

type ackResult struct{ mcp.ResultBase }

func addTaskMethods(c *mcp.Client) error {
	if err := mcp.AddSendingCustomMethod[*taskIDParams, *getTaskResult](c, methodTasksGet); err != nil {
		return err
	}
	if err := mcp.AddSendingCustomMethod[*updateTaskParams, *ackResult](c, methodTasksUpdate); err != nil {
		return err
	}
	return mcp.AddSendingCustomMethod[*taskIDParams, *ackResult](c, methodTasksCancel)
}

// ---------------------------------------------------------------- transport

// tasksTransport lets a task reach callTool. The SDK reads every tools/call
// result as a CallToolResult, which would drop the task, so a task answering
// one of our tool calls is put in the _meta of an empty result.
type tasksTransport struct{ inner mcp.Transport }

func (t *tasksTransport) Connect(ctx context.Context) (mcp.Connection, error) {
	conn, err := t.inner.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &tasksConn{Connection: conn, calls: map[any]bool{}}, nil
}

type tasksConn struct {
	mcp.Connection
	mu    sync.Mutex
	calls map[any]bool // ids of tools/call requests waiting for their result
}

// Unwrap lets the SDK reach the transport's own connection.
func (c *tasksConn) Unwrap() mcp.Connection { return c.Connection }

func (c *tasksConn) Write(ctx context.Context, msg jsonrpc.Message) error {
	if req, ok := msg.(*jsonrpc.Request); ok && req.Method == "tools/call" && req.ID.IsValid() {
		c.mu.Lock()
		c.calls[req.ID.Raw()] = true
		c.mu.Unlock()
	}
	return c.Connection.Write(ctx, msg)
}

func (c *tasksConn) Read(ctx context.Context) (jsonrpc.Message, error) {
	msg, err := c.Connection.Read(ctx)
	resp, ok := msg.(*jsonrpc.Response)
	if err != nil || !ok || !resp.ID.IsValid() {
		return msg, err
	}
	c.mu.Lock()
	isCall := c.calls[resp.ID.Raw()]
	delete(c.calls, resp.ID.Raw())
	c.mu.Unlock()
	if isCall && resp.Error == nil {
		var probe struct {
			ResultType string `json:"resultType"`
		}
		if json.Unmarshal(resp.Result, &probe) == nil && probe.ResultType == "task" {
			wrapped, err := json.Marshal(map[string]any{
				"resultType": "complete",
				"content":    []any{},
				"_meta":      map[string]json.RawMessage{taskMetaKey: resp.Result},
			})
			if err != nil {
				return nil, err
			}
			copied := *resp
			copied.Result = wrapped
			return &copied, nil
		}
	}
	return msg, err
}

// withTaskRouting sets the Mcp-Name header of the task requests to the task id,
// as the extension requires over HTTP, so that a load balancer can route them to
// the process holding the task. The SDK sets it only for standard methods.
func withTaskRouting(t mcp.Transport) mcp.Transport {
	st, ok := t.(*mcp.StreamableClientTransport)
	if !ok {
		return t
	}
	copied := *st
	client := http.DefaultClient
	if st.HTTPClient != nil {
		client = st.HTTPClient
	}
	routed := *client
	base := routed.Transport
	if base == nil {
		base = http.DefaultTransport
	}
	routed.Transport = taskRouting{base}
	copied.HTTPClient = &routed
	return &copied
}

type taskRouting struct{ base http.RoundTripper }

func (r taskRouting) RoundTrip(req *http.Request) (*http.Response, error) {
	if !strings.HasPrefix(req.Header.Get("Mcp-Method"), "tasks/") || req.Header.Get("Mcp-Name") != "" || req.GetBody == nil {
		return r.base.RoundTrip(req)
	}
	body, err := req.GetBody()
	if err != nil {
		return r.base.RoundTrip(req)
	}
	raw, err := io.ReadAll(io.LimitReader(body, 1<<20))
	body.Close()
	var msg struct {
		Params struct {
			TaskID string `json:"taskId"`
		} `json:"params"`
	}
	if err != nil || json.Unmarshal(raw, &msg) != nil || !headerSafe(msg.Params.TaskID) {
		return r.base.RoundTrip(req)
	}
	routed := req.Clone(req.Context())
	routed.Body = io.NopCloser(bytes.NewReader(raw))
	routed.Header.Set("Mcp-Name", msg.Params.TaskID)
	return r.base.RoundTrip(routed)
}

func headerSafe(s string) bool {
	if s == "" {
		return false
	}
	for _, c := range s {
		if c < 0x21 || c > 0x7e {
			return false
		}
	}
	return true
}

// ---------------------------------------------------------------- following

// taskOf returns the task that the server returned in place of the result.
func taskOf(result *mcp.CallToolResult) (*taskState, bool) {
	raw, ok := result.Meta[taskMetaKey]
	if !ok {
		return nil, false
	}
	b, err := json.Marshal(raw)
	if err != nil {
		return nil, false
	}
	var t taskState
	if json.Unmarshal(b, &t) != nil || t.TaskID == "" {
		return nil, false
	}
	return &t, true
}

// followTask waits for the task to end and returns its result. It cancels the
// task on the server when it stops waiting first.
func (m *MCPTool) followTask(ctx context.Context, session *mcp.ClientSession, e *elicitor, timeout time.Duration, created *taskState) (res *mcp.CallToolResult, err error) {
	ctx, stop := context.WithTimeout(ctx, timeout)
	defer stop()
	id := created.TaskID
	defer func() {
		if err != nil {
			cancelTask(session, id)
		}
	}()
	answered := map[string]bool{}
	state := &getTaskResult{taskState: *created}
	for {
		switch state.Status {
		case "completed":
			if len(state.Result) == 0 {
				break // the creation result carries no result: fetch it
			}
			var result mcp.CallToolResult
			if err := json.Unmarshal(state.Result, &result); err != nil {
				return nil, fmt.Errorf("task %s: invalid result: %w", id, err)
			}
			return &result, nil
		case "failed":
			if state.Error != nil {
				return nil, fmt.Errorf("task %s failed: %s (code %d)", id, state.Error.Message, state.Error.Code)
			}
			return nil, fmt.Errorf("task %s failed: %s", id, state.StatusMessage)
		case "cancelled":
			id = "" // nothing left to cancel
			return nil, fmt.Errorf("task %s was cancelled by the server: %s", created.TaskID, state.StatusMessage)
		case "input_required":
			if len(state.InputRequests) > 0 {
				if err := m.answerTask(ctx, session, e, id, state.InputRequests, answered); err != nil {
					return nil, err
				}
			}
			if err := wait(ctx, state.PollIntervalMs); err != nil {
				return nil, fmt.Errorf("task %s: %w", id, err)
			}
		default: // working, or a status added later
			if err := wait(ctx, state.PollIntervalMs); err != nil {
				return nil, fmt.Errorf("task %s: %w", id, err)
			}
		}
		if state, err = getTask(ctx, session, id); err != nil {
			return nil, err
		}
	}
}

// answerTask asks the user the questions not asked yet and sends the answers.
// A key is asked once: the server never reuses one within a task.
func (m *MCPTool) answerTask(ctx context.Context, session *mcp.ClientSession, e *elicitor, id string, asked mcp.InputRequestMap, answered map[string]bool) error {
	responses := mcp.InputResponseMap{}
	for key, req := range asked {
		if answered[key] {
			continue
		}
		params, ok := req.(*mcp.ElicitParams)
		if !ok {
			return fmt.Errorf("task %s asked for %T, which this client does not support", id, req)
		}
		res, err := e.handle(ctx, &mcp.ElicitRequest{Params: params})
		if err != nil {
			return fmt.Errorf("task %s: %w", id, err)
		}
		responses[key] = res
	}
	if len(responses) == 0 {
		return nil
	}
	// Not sent again on failure: the server may have taken the answers.
	if _, err := mcp.CallCustomMethod[*updateTaskParams, *ackResult](ctx, session, methodTasksUpdate, &updateTaskParams{TaskID: id, InputResponses: responses}); err != nil {
		return fmt.Errorf("task %s: send answers: %w", id, err)
	}
	for key := range responses {
		answered[key] = true
	}
	return nil
}

func getTask(ctx context.Context, session *mcp.ClientSession, id string) (*getTaskResult, error) {
	var err error
	for attempt := 1; attempt <= taskGetAttempts; attempt++ {
		var res *getTaskResult
		if res, err = mcp.CallCustomMethod[*taskIDParams, *getTaskResult](ctx, session, methodTasksGet, &taskIDParams{TaskID: id}); err == nil {
			if res.TaskID != id {
				return nil, fmt.Errorf("task %s: the server answered about task %q", id, res.TaskID)
			}
			return res, nil
		}
		var rpcErr *jsonrpc.Error
		if errors.As(err, &rpcErr) || ctx.Err() != nil || attempt == taskGetAttempts {
			break // the server answered, or there is no time left
		}
		if wait(ctx, nil) != nil {
			break
		}
	}
	return nil, fmt.Errorf("task %s: %w", id, err)
}

// cancelTask tells the server to stop the task, without waiting long: the tool
// call is already ending.
func cancelTask(session *mcp.ClientSession, id string) {
	if id == "" {
		return
	}
	ctx, stop := context.WithTimeout(context.Background(), taskCancelTimeout)
	defer stop()
	_, _ = mcp.CallCustomMethod[*taskIDParams, *ackResult](ctx, session, methodTasksCancel, &taskIDParams{TaskID: id})
}

// wait sleeps for the interval the server asked for, within bounds.
func wait(ctx context.Context, intervalMs *int64) error {
	d := defaultTaskPoll
	if intervalMs != nil {
		d = min(max(time.Duration(*intervalMs)*time.Millisecond, minTaskPoll), maxTaskPoll)
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return fmt.Errorf("stopped waiting for the task: %w", ctx.Err())
	case <-timer.C:
		return nil
	}
}
