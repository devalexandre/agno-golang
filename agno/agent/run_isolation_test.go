package agent

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/devalexandre/agno-golang/agno/compression"
	"github.com/devalexandre/agno-golang/agno/fs"
	"github.com/devalexandre/agno-golang/agno/models"
	"github.com/devalexandre/agno-golang/agno/offload"
	inmemory "github.com/devalexandre/agno-golang/agno/storage/in_memory"
	"github.com/devalexandre/agno-golang/agno/storage/sqlite"
	"github.com/devalexandre/agno-golang/agno/tools/toolkit"
)

// echoModel answers with the history it received and can call a tool.
type echoModel struct {
	toolName string
	toolArgs func(prompt string) string
}

func (m *echoModel) Invoke(ctx context.Context, msgs []models.Message, opts ...models.Option) (*models.MessageResponse, error) {
	co := &models.CallOptions{}
	for _, o := range opts {
		o(co)
	}
	var seen []string
	for _, msg := range msgs {
		if msg.Role != models.TypeSystemRole {
			seen = append(seen, msg.Content)
		}
	}
	select {
	case <-time.After(2 * time.Millisecond):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	content := strings.Join(seen, "|")
	if m.toolName != "" {
		for _, t := range co.ToolCall {
			if _, ok := t.GetMethods()[m.toolName]; ok {
				out, err := t.Execute(m.toolName, []byte(m.toolArgs(msgs[len(msgs)-1].Content)))
				content = fmt.Sprintf("%v %v", out, err)
			}
		}
	}
	return &models.MessageResponse{Role: "assistant", Model: "echo", Content: content}, nil
}

func (m *echoModel) AInvoke(context.Context, []models.Message, ...models.Option) (<-chan *models.MessageResponse, <-chan error) {
	return nil, nil
}

func (m *echoModel) InvokeStream(ctx context.Context, msgs []models.Message, opts ...models.Option) error {
	co := &models.CallOptions{}
	for _, o := range opts {
		o(co)
	}
	resp, err := m.Invoke(ctx, msgs, opts...)
	if err != nil {
		return err
	}
	return co.StreamingFunc(ctx, []byte(resp.Content))
}

func (m *echoModel) AInvokeStream(context.Context, []models.Message, ...models.Option) (<-chan *models.MessageResponse, <-chan error) {
	return nil, nil
}
func (m *echoModel) GetID() string { return "echo" }

func isolationAgent(t *testing.T, cfg AgentConfig) *Agent {
	t.Helper()
	if cfg.Model == nil {
		cfg.Model = &echoModel{}
	}
	a, err := NewAgent(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func mustRun(t *testing.T, a *Agent, prompt string, opts ...interface{}) models.RunResponse {
	t.Helper()
	r, err := a.Run(prompt, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestRunsOfDifferentUsersDoNotShareHistory(t *testing.T) {
	a := isolationAgent(t, AgentConfig{AddHistoryToMessages: true})
	mustRun(t, a, "alice-secret", WithSessionID("alice"), WithUserID("alice"))
	if r := mustRun(t, a, "hello", WithSessionID("bob"), WithUserID("bob")); strings.Contains(r.TextContent, "alice-secret") {
		t.Fatalf("bob sees alice's history: %q", r.TextContent)
	}
	// The same session ID does not give access to its owner's conversation.
	if r := mustRun(t, a, "hello", WithSessionID("alice"), WithUserID("mallory")); strings.Contains(r.TextContent, "alice-secret") {
		t.Fatalf("mallory sees alice's history: %q", r.TextContent)
	}
	if r := mustRun(t, a, "again", WithSessionID("alice"), WithUserID("alice")); !strings.Contains(r.TextContent, "alice-secret") {
		t.Fatalf("alice lost her history: %q", r.TextContent)
	}
}

func TestRunOptionsDoNotStickToTheAgent(t *testing.T) {
	a := isolationAgent(t, AgentConfig{SessionID: "default"})
	mustRun(t, a, "x", WithSessionID("other"), WithUserID("u"), WithAddHistoryToContext(true))
	if r := mustRun(t, a, "y"); r.SessionID != "default" || r.TextContent != "y" {
		t.Fatalf("options of a previous run leaked: session %q, content %q", r.SessionID, r.TextContent)
	}
	if a.GetID() != "default" {
		t.Fatalf("agent ID changed to %q", a.GetID())
	}
}

func TestConcurrentRunsAreIsolated(t *testing.T) {
	a := isolationAgent(t, AgentConfig{AddHistoryToMessages: true, DB: inmemory.New()})
	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			id := fmt.Sprintf("<%d>", i)
			for turn := 1; turn <= 3; turn++ {
				var r models.RunResponse
				var err error
				opts := []interface{}{WithSessionID(id), WithUserID(id)}
				if turn%2 == 0 {
					r, err = a.RunStreamWithResponse(id, nil, opts...)
				} else {
					r, err = a.Run(id, opts...)
				}
				if err != nil {
					t.Errorf("run %s: %v", id, err)
					return
				}
				if r.SessionID != id {
					t.Errorf("run %s returned session %s", id, r.SessionID)
				}
				if rest := strings.Trim(strings.ReplaceAll(r.TextContent, id, ""), "|"); rest != "" {
					t.Errorf("run %s saw foreign content %q", id, rest)
				}
				if turn > 1 && strings.Count(r.TextContent, id) < 2 {
					t.Errorf("run %s lost its history", id)
				}
			}
		}(i)
	}
	wg.Wait()
}

func TestConcurrentRunsOfOneSessionKeepEveryExchange(t *testing.T) {
	a := isolationAgent(t, AgentConfig{AddHistoryToMessages: true, SessionID: "s"})
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if _, err := a.Run(fmt.Sprintf("<%d>", i)); err != nil {
				t.Error(err)
			}
		}(i)
	}
	wg.Wait()
	r := mustRun(t, a, "end")
	for i := 0; i < 20; i++ {
		if !strings.Contains(r.TextContent, fmt.Sprintf("<%d>", i)) {
			t.Errorf("exchange %d was lost", i)
		}
	}
}

func TestCancelRunOnlyCancelsThatRun(t *testing.T) {
	started, release := make(chan struct{}, 2), make(chan struct{})
	m := &fakeModel{handler: func(ctx context.Context, _ []models.Message) (*models.MessageResponse, error) {
		started <- struct{}{}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-release:
			return &models.MessageResponse{Role: "assistant", Content: "ok"}, nil
		}
	}}
	a := isolationAgent(t, AgentConfig{Model: m})
	status := map[string]models.RunStatus{}
	var mu sync.Mutex
	var wg sync.WaitGroup
	for _, id := range []string{"r1", "r2"} {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			r, _ := a.Run("hi", WithRunID(id))
			mu.Lock()
			status[id] = r.Status
			mu.Unlock()
		}(id)
	}
	<-started
	<-started
	if !a.CancelRun("r1") {
		t.Fatal("r1 not found")
	}
	time.Sleep(20 * time.Millisecond)
	close(release)
	wg.Wait()
	if status["r1"] != models.RunStatusCancelled || status["r2"] != models.RunStatusCompleted {
		t.Fatalf("unexpected statuses: %v", status)
	}
}

// Built-in tools must act on the session of the run that calls them, through
// every wrapper the agent applies.
func TestToolsActOnTheRunsSession(t *testing.T) {
	m := &echoModel{toolName: "state_manager_SetState", toolArgs: func(p string) string {
		return fmt.Sprintf(`{"key":"who","value":%q}`, p)
	}}
	a := isolationAgent(t, AgentConfig{
		Model: m, DB: inmemory.New(), EnableAgenticState: true, EnableReadChatHistoryTool: true,
		CompressionManager: &compression.Manager{},
	})
	if err := a.AddTool(NewAgenticStateTool(a)); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			id := fmt.Sprintf("s%d", i)
			if r, err := a.Run(id, WithSessionID(id)); err != nil || !strings.Contains(r.TextContent, "Successfully") {
				t.Errorf("%s: %v %v", id, r.TextContent, err)
			}
		}(i)
	}
	wg.Wait()
	if v, ok := a.GetSessionStateValue("who"); ok {
		t.Errorf("agent's own session received state %v", v)
	}
	m.toolName, m.toolArgs = "state_manager_GetState", func(string) string { return `{"key":"who"}` }
	for i := 0; i < 20; i++ {
		id := fmt.Sprintf("s%d", i)
		if r := mustRun(t, a, "x", WithSessionID(id)); !strings.HasPrefix(r.TextContent, id+" ") {
			t.Errorf("session %s has state %q", id, r.TextContent)
		}
	}
	m.toolName, m.toolArgs = "chat_history_ReadHistory", func(string) string { return `{}` }
	if r := mustRun(t, a, "x", WithSessionID("s3")); !strings.Contains(r.TextContent, "User: s3\n") || strings.Contains(r.TextContent, "User: s4\n") {
		t.Errorf("history tool read another session: %q", r.TextContent)
	}
}

func TestRebindKeepsWrappersAndCallerTools(t *testing.T) {
	tk := toolkit.NewToolkit()
	tk.Name = "danger"
	tk.RegisterWithOptions("Drop", "drop", &tk, func(struct{}) (string, error) { return "dropped", nil }, struct{}{}, toolkit.WithConfirmation())
	mine := []toolkit.Tool{&tk}
	store, err := fs.New(fs.NewMemoryBackend())
	if err != nil {
		t.Fatal(err)
	}
	a := isolationAgent(t, AgentConfig{
		Tools: mine, FileSystems: []*fs.FileSystem{store},
		CompressionManager: &compression.Manager{}, OffloadToolResults: offload.NewMemoryResultStore(),
		ToolBeforeHooks: []func(context.Context, string, map[string]interface{}) error{
			func(context.Context, string, map[string]interface{}) error { return nil },
		},
	})
	if mine[0] != toolkit.Tool(&tk) {
		t.Fatal("NewAgent replaced a tool in the caller's slice")
	}
	run, release := a.fork(&RunOptions{})
	defer release()
	if len(run.tools) != len(a.tools) {
		t.Fatalf("run has %d tools, agent %d", len(run.tools), len(a.tools))
	}
	for i := range run.tools {
		bound, ok := run.tools[i].(*runTool)
		if !ok || bound.agent != run {
			t.Fatalf("tool %d of the run is not a runTool of this run: %T", i, run.tools[i])
		}
		if fmt.Sprintf("%T", bound.Tool) != fmt.Sprintf("%T", a.tools[i]) {
			t.Errorf("tool %d changed type: %T -> %T", i, a.tools[i], bound.Tool)
		}
		if bound.Tool == a.tools[i] {
			t.Errorf("tool %d (%s) still belongs to the agent", i, a.tools[i].GetName())
		}
		if len(run.tools[i].GetMethods()) != len(a.tools[i].GetMethods()) {
			t.Errorf("tool %d lost methods", i)
		}
	}
	if len(run.FileSystemTools()) != 1 || run.FileSystemTools()[0] == a.FileSystemTools()[0] {
		t.Error("filesystem toolkit not rebound")
	}
}

func TestContinueRunResumesInItsSession(t *testing.T) {
	tk := toolkit.NewToolkit()
	tk.Name = "danger"
	tk.RegisterWithOptions("Drop", "drop", &tk, func(struct{}) (string, error) { return "dropped", nil }, struct{}{}, toolkit.WithConfirmation())
	m := &echoModel{toolName: "danger_Drop", toolArgs: func(string) string { return `{}` }}
	a := isolationAgent(t, AgentConfig{Model: m, Tools: []toolkit.Tool{&tk}, DB: inmemory.New()})
	paused, _ := a.Run("go", WithSessionID("s1"), WithUserID("u1"), WithAddHistoryToContext(true))
	if !paused.IsPaused() {
		t.Fatalf("want paused, got %+v", paused)
	}
	mustRunPaused, _ := a.Run("go", WithSessionID("s2"), WithUserID("u2"))
	if !mustRunPaused.IsPaused() {
		t.Fatal("second run should pause too")
	}
	for _, r := range paused.ActiveRequirements() {
		r.Confirm()
	}
	m.toolName = ""
	// By run ID only: the session comes from the paused run.
	done, err := a.ContinueRun(context.Background(), paused.RunID, paused.Requirements...)
	if err != nil || done.SessionID != "s1" || !strings.Contains(done.TextContent, "dropped") {
		t.Fatalf("continue: %v session=%q content=%q", err, done.SessionID, done.TextContent)
	}
	if r := mustRun(t, a, "next", WithSessionID("s1"), WithUserID("u1"), WithAddHistoryToContext(true)); strings.Count(r.TextContent, "go") == 0 {
		t.Fatalf("continued exchange missing from history: %q", r.TextContent)
	}
}

func TestSessionIsLoadedFromTheDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "a.db")
	open := func() *Agent {
		db, err := sqlite.NewSqliteStorage(sqlite.SqliteStorageConfig{DBFile: &path, TableName: "agno_sessions"})
		if err != nil {
			t.Fatal(err)
		}
		if err := db.CreateTables(context.Background()); err != nil {
			t.Fatal(err)
		}
		return isolationAgent(t, AgentConfig{DB: db, AddHistoryToMessages: true, SessionID: "default"})
	}
	mustRun(t, open(), "alice-secret", WithSessionID("s"), WithUserID("alice"))
	restarted := open()
	if r := mustRun(t, restarted, "x", WithSessionID("s"), WithUserID("mallory")); strings.Contains(r.TextContent, "alice-secret") {
		t.Fatalf("mallory sees alice's stored history: %q", r.TextContent)
	}
	restarted = open()
	if r := mustRun(t, restarted, "x", WithSessionID("s"), WithUserID("alice")); !strings.Contains(r.TextContent, "alice-secret") {
		t.Fatalf("stored history not replayed: %q", r.TextContent)
	}
}

func TestIdleSessionsAreEvicted(t *testing.T) {
	a := isolationAgent(t, AgentConfig{AddHistoryToMessages: true, MaxCachedSessions: 2, SessionID: "default"})
	mustRun(t, a, "keep")
	for i := 0; i < 10; i++ {
		mustRun(t, a, "x", WithSessionID(fmt.Sprintf("s%d", i)))
	}
	if n := len(a.shared.sessions.entries); n != 3 { // two idle plus the agent's own
		t.Fatalf("want 3 cached sessions, got %d", n)
	}
	if r := mustRun(t, a, "y"); !strings.Contains(r.TextContent, "keep") {
		t.Fatal("the agent's own session was evicted")
	}
}
