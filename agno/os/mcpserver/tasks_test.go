package mcpserver

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/devalexandre/agno-golang/agno/os/component"
	"github.com/devalexandre/agno-golang/agno/os/internal/hitltest"
	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// rawCalls records the raw results of the tools/call requests: the SDK client
// reads them as CallToolResult, which has no place for a task.
type rawCalls struct {
	mcp.Transport
	mu      sync.Mutex
	ids     map[any]bool
	results []json.RawMessage
}

func (r *rawCalls) Connect(ctx context.Context) (mcp.Connection, error) {
	conn, err := r.Transport.Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &rawConn{Connection: conn, r: r}, nil
}

func (r *rawCalls) last(t *testing.T) map[string]any {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.results) == 0 {
		t.Fatal("no tools/call result")
	}
	var m map[string]any
	if err := json.Unmarshal(r.results[len(r.results)-1], &m); err != nil {
		t.Fatal(err)
	}
	return m
}

type rawConn struct {
	mcp.Connection
	r *rawCalls
}

func (c *rawConn) Unwrap() mcp.Connection { return c.Connection }

func (c *rawConn) Write(ctx context.Context, msg jsonrpc.Message) error {
	if req, ok := msg.(*jsonrpc.Request); ok && req.Method == "tools/call" {
		c.r.mu.Lock()
		c.r.ids[req.ID.Raw()] = true
		c.r.mu.Unlock()
	}
	return c.Connection.Write(ctx, msg)
}

func (c *rawConn) Read(ctx context.Context) (jsonrpc.Message, error) {
	msg, err := c.Connection.Read(ctx)
	if resp, ok := msg.(*jsonrpc.Response); ok && err == nil {
		c.r.mu.Lock()
		if c.r.ids[resp.ID.Raw()] {
			c.r.results = append(c.r.results, resp.Result)
		}
		c.r.mu.Unlock()
	}
	return msg, err
}

// taskClient connects a client on 2026-07-28 that declares the tasks extension
// when tasks is set, and answers questions with h when it is not nil.
func taskClient(t *testing.T, url, user string, tasks bool, h elicitFunc) (*mcp.ClientSession, *rawCalls) {
	t.Helper()
	caps := &mcp.ClientCapabilities{}
	if tasks {
		caps.AddExtension(TasksExtension, nil)
	}
	opts := &mcp.ClientOptions{Capabilities: caps}
	if h != nil {
		opts.ElicitationHandler = h
		caps.Elicitation = &mcp.ElicitationCapabilities{Form: &mcp.FormElicitationCapabilities{}}
	}
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, opts)
	for _, err := range []error{
		mcp.AddSendingCustomMethod[*taskIDParams, *getTaskResult](client, methodTasksGet),
		mcp.AddSendingCustomMethod[*updateTaskParams, *ackResult](client, methodTasksUpdate),
		mcp.AddSendingCustomMethod[*taskIDParams, *ackResult](client, methodTasksCancel),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	raw := &rawCalls{ids: map[any]bool{}, Transport: &mcp.StreamableClientTransport{
		Endpoint: url + "/mcp", HTTPClient: &http.Client{Transport: userTransport(user)}}}
	cs, err := client.Connect(context.Background(), raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	if got := cs.InitializeResult().ProtocolVersion; got != "2026-07-28" {
		t.Fatalf("negotiated %s", got)
	}
	return cs, raw
}

// startTask calls run_agent and returns the task it created.
func startTask(t *testing.T, cs *mcp.ClientSession, raw *rawCalls, id string) map[string]any {
	t.Helper()
	if _, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "run_agent", Arguments: map[string]any{"agent_id": id, "message": "go"}}); err != nil {
		t.Fatal(err)
	}
	created := raw.last(t)
	if created["resultType"] != "task" {
		t.Fatalf("not a task: %v", created)
	}
	return created
}

func getTaskOf(t *testing.T, cs *mcp.ClientSession, id string) (*getTaskResult, error) {
	t.Helper()
	return mcp.CallCustomMethod[*taskIDParams, *getTaskResult](context.Background(), cs, methodTasksGet, &taskIDParams{TaskID: id})
}

// waitTask polls until the task leaves the given status.
func waitTask(t *testing.T, cs *mcp.ClientSession, id, from string) *getTaskResult {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		got, err := getTaskOf(t, cs, id)
		if err != nil {
			t.Fatal(err)
		}
		if got.Status != from || time.Now().After(deadline) {
			return got
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func rpcCode(err error) int64 {
	var e *jsonrpc.Error
	if errors.As(err, &e) {
		return e.Code
	}
	return 0
}

// blocking runs until release is closed, or until its run is cancelled.
func blocking() (*component.Func, chan struct{}, chan string) {
	release, cancelled := make(chan struct{}), make(chan string, 1)
	f := &component.Func{IDValue: "slow", NameValue: "slow", KindValue: component.KindAgent,
		RunFunc: func(ctx context.Context, req component.RunRequest) (*component.RunResult, error) {
			select {
			case <-release:
				return &component.RunResult{RunID: req.RunID, Status: component.StatusCompleted, Content: "finished"}, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		},
		CancelFunc: func(_ context.Context, runID string) (bool, error) {
			cancelled <- runID
			return true, nil
		}}
	return f, release, cancelled
}

func TestTaskRunsInBackground(t *testing.T) {
	f, release, _ := blocking()
	cs, raw := taskClient(t, serve(t, f, Config{Stateless: true, EnableTasks: true}), "", true, nil)
	created := startTask(t, cs, raw, "slow")
	if created["status"] != "working" || created["pollIntervalMs"] != 2000.0 || created["createdAt"] == "" {
		t.Fatalf("created: %v", created)
	}
	if ttl, ok := created["ttlMs"]; !ok || ttl != nil {
		t.Fatalf("a working task must say ttlMs: null, got %v", created)
	}
	id := created["taskId"].(string)
	if got, err := getTaskOf(t, cs, id); err != nil || got.Status != "working" || got.Result != nil {
		t.Fatalf("while running: %v %+v", err, got)
	}
	close(release)
	got := waitTask(t, cs, id, "working")
	if got.Status != "completed" || got.Result == nil || text(got.Result) != "finished" || got.TTLMs == nil {
		t.Fatalf("finished: %+v", got)
	}
	if sc := got.Result.StructuredContent.(map[string]any); sc["status"] != "COMPLETED" {
		t.Fatalf("result: %v", sc)
	}
}

func TestTaskOnlyWhenBothSidesAgree(t *testing.T) {
	for name, c := range map[string]struct {
		enable, declare, stateless bool
	}{
		"client without the extension": {true, false, true},
		"server without tasks":         {false, true, true},
	} {
		t.Run(name, func(t *testing.T) {
			cs, raw := taskClient(t, serve(t, echoAgent("a"), Config{Stateless: c.stateless, EnableTasks: c.enable}), "", c.declare, nil)
			res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "run_agent", Arguments: map[string]any{"agent_id": "a", "message": "hi"}})
			if err != nil || raw.last(t)["resultType"] == "task" || res.StructuredContent.(map[string]any)["status"] != "COMPLETED" {
				t.Fatalf("%v %v", err, raw.last(t))
			}
			_, err = getTaskOf(t, cs, "x")
			if c.enable && rpcCode(err) != mcp.CodeMissingRequiredClientCapabilities {
				t.Fatalf("tasks/get without the extension: %v", err)
			}
			if !c.enable && rpcCode(err) != jsonrpc.CodeMethodNotFound {
				t.Fatalf("tasks/get on a server without tasks: %v", err)
			}
		})
	}
}

func TestTaskBelongsToItsCaller(t *testing.T) {
	f, release, _ := blocking()
	defer close(release)
	url := serve(t, f, Config{Stateless: true, EnableTasks: true, Authenticate: func(r *http.Request) (*Identity, error) {
		return &Identity{UserID: r.Header.Get("X-User")}, nil
	}})
	ana, raw := taskClient(t, url, "ana", true, nil)
	bob, _ := taskClient(t, url, "bob", true, nil)
	id := startTask(t, ana, raw, "slow")["taskId"].(string)
	for name, err := range map[string]error{
		"get": func() error { _, err := getTaskOf(t, bob, id); return err }(),
		"cancel": func() error {
			_, err := mcp.CallCustomMethod[*taskIDParams, *ackResult](context.Background(), bob, methodTasksCancel, &taskIDParams{TaskID: id})
			return err
		}(),
		"forged": func() error { _, err := getTaskOf(t, ana, id+"x"); return err }(),
	} {
		if rpcCode(err) != jsonrpc.CodeInvalidParams || !strings.Contains(err.Error(), "not found") {
			t.Errorf("%s: %v", name, err)
		}
	}
	if got, err := getTaskOf(t, ana, id); err != nil || got.Status != "working" {
		t.Fatalf("the owner lost the task: %v %+v", err, got)
	}
}

func TestTaskCancel(t *testing.T) {
	f, _, cancelled := blocking()
	cs, raw := taskClient(t, serve(t, f, Config{Stateless: true, EnableTasks: true}), "", true, nil)
	id := startTask(t, cs, raw, "slow")["taskId"].(string)
	if _, err := mcp.CallCustomMethod[*taskIDParams, *ackResult](context.Background(), cs, methodTasksCancel, &taskIDParams{TaskID: id}); err != nil {
		t.Fatal(err)
	}
	select {
	case runID := <-cancelled:
		if runID == "" {
			t.Fatal("cancelled without a run id")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the run was not cancelled")
	}
	if got := waitTask(t, cs, id, "working"); got.Status != "cancelled" || got.Result != nil {
		t.Fatalf("%+v", got)
	}
	// Cancelling again changes nothing.
	if _, err := mcp.CallCustomMethod[*taskIDParams, *ackResult](context.Background(), cs, methodTasksCancel, &taskIDParams{TaskID: id}); err != nil {
		t.Fatal(err)
	}
}

func TestTaskRunError(t *testing.T) {
	f := &component.Func{IDValue: "bad", NameValue: "bad", KindValue: component.KindAgent,
		RunFunc: func(context.Context, component.RunRequest) (*component.RunResult, error) {
			return nil, errors.New("model unavailable")
		}}
	cs, raw := taskClient(t, serve(t, f, Config{Stateless: true, EnableTasks: true}), "", true, nil)
	id := startTask(t, cs, raw, "bad")["taskId"].(string)
	// As without tasks, a run error is a tool error, not a protocol error.
	if got := waitTask(t, cs, id, "working"); got.Status != "completed" || !got.Result.IsError || !strings.Contains(text(got.Result), "model unavailable") {
		t.Fatalf("%+v", got)
	}
}

func TestTaskAsksTheUser(t *testing.T) {
	for name, c := range map[string]struct {
		answer  *mcp.ElicitResult
		deleted int
		told    string
		status  string
	}{
		"allow":   {&mcp.ElicitResult{Action: "accept", Content: map[string]any{"confirm": true}}, 1, "", "COMPLETED"},
		"decline": {&mcp.ElicitResult{Action: "decline"}, 0, "NOT executed", "COMPLETED"},
		// Left open: the run stays paused, for continue_run.
		"cancel": {&mcp.ElicitResult{Action: "cancel"}, 0, "", "PAUSED"},
	} {
		t.Run(name, func(t *testing.T) {
			ag, files, err := hitltest.NewAgent("cleaner")
			if err != nil {
				t.Fatal(err)
			}
			comp := component.FromAgent(ag)
			cs, raw := taskClient(t, serve(t, comp, Config{Stateless: true, EnableTasks: true}), "", true, reply("cancel", nil))
			id := startTask(t, cs, raw, comp.ID())["taskId"].(string)
			got := waitTask(t, cs, id, "working")
			if got.Status != "input_required" || len(got.InputRequests) != 1 || got.TTLMs == nil {
				t.Fatalf("%+v", got)
			}
			var key string
			for k, r := range got.InputRequests {
				key = k
				if p := r.(*mcp.ElicitParams); !strings.Contains(p.Message, hitltest.ToolName) {
					t.Fatalf("question: %q", p.Message)
				}
			}
			update := func(responses mcp.InputResponseMap) error {
				_, err := mcp.CallCustomMethod[*updateTaskParams, *ackResult](context.Background(), cs, methodTasksUpdate, &updateTaskParams{TaskID: id, InputResponses: responses})
				return err
			}
			// Unknown keys are ignored; an answer that does not fit is refused.
			if err := update(mcp.InputResponseMap{"other": c.answer}); err != nil {
				t.Fatal(err)
			}
			if err := update(mcp.InputResponseMap{key: &mcp.ElicitResult{Action: "accept", Content: map[string]any{"confirm": "yes"}}}); rpcCode(err) != jsonrpc.CodeInvalidParams {
				t.Fatalf("a wrong answer: %v", err)
			}
			if got, _ := getTaskOf(t, cs, id); got.Status != "input_required" {
				t.Fatalf("moved on without an answer: %+v", got)
			}
			if err := update(mcp.InputResponseMap{key: c.answer}); err != nil {
				t.Fatal(err)
			}
			got = waitTask(t, cs, id, "input_required")
			if got.Status == "working" {
				got = waitTask(t, cs, id, "working")
			}
			if got.Status != "completed" || len(files.Deleted()) != c.deleted || !strings.Contains(text(got.Result), c.told) ||
				got.Result.StructuredContent.(map[string]any)["status"] != c.status {
				t.Fatalf("%s: deleted %v, %q", got.Status, files.Deleted(), text(got.Result))
			}
			// The answered question is not asked again, nor answered twice.
			if err := update(mcp.InputResponseMap{key: c.answer}); err != nil || len(files.Deleted()) != c.deleted {
				t.Fatalf("a second answer: %v", err)
			}
		})
	}
}

func TestTaskWithoutElicitationReturnsThePause(t *testing.T) {
	p := newPausing(1, confirmCall)
	cs, raw := taskClient(t, serve(t, p, Config{Stateless: true, EnableTasks: true}), "", true, nil)
	id := startTask(t, cs, raw, "p")["taskId"].(string)
	got := waitTask(t, cs, id, "working")
	if got.Status != "completed" || got.Result.StructuredContent.(map[string]any)["status"] != "PAUSED" {
		t.Fatalf("%+v", got)
	}
}

func TestTasksAreBounded(t *testing.T) {
	var st taskStore
	running := func() *runTask { return &runTask{id: rand.Text(), stop: func() {}} }
	for range maxTasks {
		if !st.add(running()) {
			t.Fatal("refused before the bound")
		}
	}
	if st.add(running()) {
		t.Fatal("a running task was dropped to make room")
	}
	done := running()
	st.mu.Lock()
	for _, other := range st.tasks {
		other.expires = time.Now().Add(time.Minute)
		done = other
		break
	}
	st.mu.Unlock()
	if !st.add(running()) {
		t.Fatal("no room made from a finished task")
	}
	if _, err := st.lookup(done.id, ""); err == nil {
		t.Fatal("the finished task was kept")
	}
}
