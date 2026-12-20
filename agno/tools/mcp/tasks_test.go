package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/devalexandre/agno-golang/agno/models"
	"github.com/devalexandre/agno-golang/agno/os/component"
	"github.com/devalexandre/agno-golang/agno/os/mcpserver"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// taskHeaders records the Mcp-Name header of every task request.
type taskHeaders struct {
	mu    sync.Mutex
	names map[string][]string // method -> Mcp-Name values
}

func (h *taskHeaders) get(method string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.names[method]...)
}

// serveTasks serves the component with the AgentOS MCP server, with tasks.
func serveTasks(t *testing.T, c component.Component) (string, *taskHeaders) {
	t.Helper()
	srv, err := mcpserver.New(component.NewRegistry(c), &mcpserver.Config{DefaultTools: true, Stateless: true, EnableTasks: true})
	if err != nil {
		t.Fatal(err)
	}
	seen := &taskHeaders{names: map[string][]string{}}
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if method := r.Header.Get("Mcp-Method"); strings.HasPrefix(method, "tasks/") {
			seen.mu.Lock()
			seen.names[method] = append(seen.names[method], r.Header.Get("Mcp-Name"))
			seen.mu.Unlock()
		}
		srv.ServeHTTP(w, r)
	}))
	t.Cleanup(ts.Close)
	return ts.URL + "/mcp", seen
}

func connectTasks(t *testing.T, url string, timeout time.Duration, form ElicitationHandler) *MCPTool {
	t.Helper()
	tool, err := NewMCPToolWithTransport("os", &mcp.StreamableClientTransport{Endpoint: url})
	if err != nil {
		t.Fatal(err)
	}
	if timeout > 0 {
		tool.EnableTasks(timeout)
	}
	if form != nil {
		tool.OnElicitation(form)
	}
	if err := tool.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tool.Close() })
	return tool
}

func runInput(id string) json.RawMessage {
	b, _ := json.Marshal(map[string]any{"agent_id": id, "message": "go"})
	return b
}

// confirming pauses once for a confirmation, then finishes with "done" if it
// was allowed.
func confirming(runs *atomic.Int32) *component.Func {
	return &component.Func{IDValue: "p", NameValue: "p", KindValue: component.KindAgent,
		RunFunc: func(_ context.Context, req component.RunRequest) (*component.RunResult, error) {
			runs.Add(1)
			time.Sleep(20 * time.Millisecond) // long enough to be followed as a task
			r := models.NewRunRequirement(&models.ToolExecution{ToolName: "pay", ToolCallID: "c1", RequiresConfirmation: true, ToolArgs: map[string]any{"amount": 10}})
			return &component.RunResult{RunID: req.RunID, SessionID: req.SessionID, Status: component.StatusPaused,
				Requirements: component.EncodeRequirements([]*models.RunRequirement{r})}, nil
		},
		ContinueFunc: func(_ context.Context, req component.ContinueRequest) (*component.RunResult, error) {
			reqs, err := component.DecodeRequirements(req.Requirements)
			if err != nil {
				return nil, err
			}
			content := "refused"
			if c := reqs[0].Confirmation; c != nil && *c {
				content = "done"
			}
			return &component.RunResult{RunID: req.RunID, SessionID: req.SessionID, Status: component.StatusCompleted, Content: content}, nil
		}}
}

func TestTaskFollowedToTheEnd(t *testing.T) {
	var runs atomic.Int32
	url, seen := serveTasks(t, confirming(&runs))
	var asked atomic.Int32
	tool := connectTasks(t, url, 10*time.Second, func(_ context.Context, e Elicitation) (ElicitationAnswer, error) {
		asked.Add(1)
		if e.Server != "os" || !strings.Contains(e.Message, "pay") {
			t.Errorf("question: %+v", e)
		}
		return AcceptElicitation(map[string]any{"confirm": "yes"}), nil
	})
	out, err := tool.Execute("run_agent", runInput("p"))
	if err != nil || out != "done" {
		t.Fatalf("%v %v", out, err)
	}
	if asked.Load() != 1 || runs.Load() != 1 {
		t.Fatalf("asked %d times, ran %d times", asked.Load(), runs.Load())
	}
	gets, updates := seen.get("tasks/get"), seen.get("tasks/update")
	if len(gets) == 0 || len(updates) != 1 {
		t.Fatalf("tasks/get %v, tasks/update %v", gets, updates)
	}
	for _, name := range append(gets, updates...) {
		if name == "" || name != gets[0] {
			t.Fatalf("Mcp-Name must carry the task id: %v %v", gets, updates)
		}
	}
}

func TestTaskWaitEndsWithACancel(t *testing.T) {
	cancelled := make(chan string, 1)
	slow := &component.Func{IDValue: "slow", NameValue: "slow", KindValue: component.KindAgent,
		RunFunc: func(ctx context.Context, req component.RunRequest) (*component.RunResult, error) {
			<-ctx.Done()
			return nil, ctx.Err()
		},
		CancelFunc: func(_ context.Context, runID string) (bool, error) {
			cancelled <- runID
			return true, nil
		}}
	url, seen := serveTasks(t, slow)
	tool := connectTasks(t, url, 300*time.Millisecond, nil)
	start := time.Now()
	if _, err := tool.Execute("run_agent", runInput("slow")); err == nil || !strings.Contains(err.Error(), "stopped waiting") {
		t.Fatalf("%v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("waited past the timeout")
	}
	select {
	case <-cancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("the task was not cancelled on the server")
	}
	if len(seen.get("tasks/cancel")) != 1 {
		t.Fatalf("tasks/cancel %v", seen.get("tasks/cancel"))
	}
}

func TestTaskPauseWithoutAnswers(t *testing.T) {
	var runs atomic.Int32
	url, seen := serveTasks(t, confirming(&runs))
	// Without OnElicitation the server does not ask: the pause is the result.
	tool := connectTasks(t, url, 10*time.Second, nil)
	out, err := tool.Execute("run_agent", runInput("p"))
	if err != nil || !strings.Contains(out.(string), "Run paused") || len(seen.get("tasks/update")) != 0 {
		t.Fatalf("%v %v", out, err)
	}
}

func TestTasksAreOptIn(t *testing.T) {
	var runs atomic.Int32
	url, seen := serveTasks(t, confirming(&runs))
	tool := connectTasks(t, url, 0, func(context.Context, Elicitation) (ElicitationAnswer, error) {
		return AcceptElicitation(map[string]any{"confirm": true}), nil
	})
	// The same question, asked within the call.
	if out, err := tool.Execute("run_agent", runInput("p")); err != nil || out != "done" {
		t.Fatalf("%v %v", out, err)
	}
	if len(seen.get("tasks/get")) != 0 {
		t.Fatal("a task was used without EnableTasks")
	}
}
