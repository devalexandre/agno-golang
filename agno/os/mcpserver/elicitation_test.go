package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/devalexandre/agno-golang/agno/models"
	"github.com/devalexandre/agno-golang/agno/os/component"
	"github.com/devalexandre/agno-golang/agno/os/internal/hitltest"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type elicitFunc = func(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error)

func reply(action string, content map[string]any) elicitFunc {
	return func(context.Context, *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
		return &mcp.ElicitResult{Action: action, Content: content}, nil
	}
}

// userTransport sets the user that Config.Authenticate reads.
type userTransport string

func (u userTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("X-User", string(u))
	return http.DefaultTransport.RoundTrip(r)
}

func elicitClient(t *testing.T, url, user string, h elicitFunc, manual bool) *mcp.ClientSession {
	t.Helper()
	opts := &mcp.ClientOptions{ElicitationHandler: h}
	opts.MultiRoundTrip = &mcp.MultiRoundTripOptions{Disabled: manual}
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, opts)
	cs, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{
		Endpoint: url + "/mcp", HTTPClient: &http.Client{Transport: userTransport(user)}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

func serve(t *testing.T, c component.Component, cfg Config) string {
	t.Helper()
	cfg.DefaultTools = true
	srv, err := New(component.NewRegistry(c), &cfg)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv)
	t.Cleanup(ts.Close)
	return ts.URL
}

func runAgent(t *testing.T, cs *mcp.ClientSession, id string) (*mcp.CallToolResult, string) {
	t.Helper()
	res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "run_agent", Arguments: map[string]any{"agent_id": id, "message": "go"}})
	if err != nil {
		t.Fatal(err)
	}
	sc, _ := res.StructuredContent.(map[string]any)
	status, _ := sc["status"].(string)
	return res, status
}

// protocols are the two ways a question reaches the client.
var protocols = map[string]Config{"2025-11-25": {}, "2026-07-28": {Stateless: true}}

func TestElicitationWithRealAgent(t *testing.T) {
	for version, cfg := range protocols {
		for name, c := range map[string]struct {
			answer  elicitFunc
			status  string
			deleted int
		}{
			"allow":   {reply("accept", map[string]any{"confirm": true}), "COMPLETED", 1},
			"refuse":  {reply("accept", map[string]any{"confirm": false, "note": "keep it"}), "COMPLETED", 0},
			"decline": {reply("decline", nil), "COMPLETED", 0},
			"cancel":  {reply("cancel", nil), "PAUSED", 0},
		} {
			t.Run(version+"/"+name, func(t *testing.T) {
				ag, files, err := hitltest.NewAgent("cleaner")
				if err != nil {
					t.Fatal(err)
				}
				comp := component.FromAgent(ag)
				var message string
				cs := elicitClient(t, serve(t, comp, cfg), "", func(ctx context.Context, r *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
					message = r.Params.Message
					return c.answer(ctx, r)
				}, false)
				if got := cs.InitializeResult().ProtocolVersion; got != version {
					t.Fatalf("negotiated %s", got)
				}
				res, status := runAgent(t, cs, comp.ID())
				if status != c.status || len(files.Deleted()) != c.deleted {
					t.Fatalf("status %s, deleted %v, text %q", status, files.Deleted(), text(res))
				}
				if !strings.Contains(message, hitltest.ToolName) || !strings.Contains(message, `path: "/tmp/x"`) {
					t.Fatalf("question: %q", message)
				}
				if refused := name == "refuse" || name == "decline"; refused != strings.Contains(text(res), "NOT executed") ||
					(name == "refuse") != strings.Contains(text(res), "keep it") {
					t.Fatalf("what the model was told: %q", text(res))
				}
				if name != "cancel" {
					return
				}
				// What was left open can still be resolved with continue_run.
				sc := res.StructuredContent.(map[string]any)
				reqs := sc["requirements"].([]any)
				reqs[0].(map[string]any)["confirmation"] = true
				res, err = cs.CallTool(context.Background(), &mcp.CallToolParams{Name: "continue_run", Arguments: map[string]any{
					"run_id": sc["run_id"], "session_id": sc["session_id"], "agent_id": comp.ID(), "requirements": reqs}})
				if err != nil || res.IsError || len(files.Deleted()) != 1 {
					t.Fatalf("continue_run: %v %q", err, text(res))
				}
			})
		}
	}
}

// pausing pauses on the given tool calls, times times, and records the runs and
// the requirements it was continued with.
type pausing struct {
	*component.Func
	runs, continues atomic.Int32
	got             []*models.RunRequirement
}

func newPausing(times int32, tools ...*models.ToolExecution) *pausing {
	p := &pausing{}
	pause := func() *component.RunResult {
		var reqs []*models.RunRequirement
		for i, te := range tools {
			cp := *te
			cp.ToolCallID = fmt.Sprint("call", i)
			reqs = append(reqs, models.NewRunRequirement(&cp))
		}
		return &component.RunResult{RunID: "r", SessionID: "s", Status: component.StatusPaused, Requirements: component.EncodeRequirements(reqs)}
	}
	p.Func = &component.Func{IDValue: "p", NameValue: "p", KindValue: component.KindAgent,
		RunFunc: func(context.Context, component.RunRequest) (*component.RunResult, error) {
			p.runs.Add(1)
			return pause(), nil
		},
		ContinueFunc: func(_ context.Context, req component.ContinueRequest) (*component.RunResult, error) {
			var err error
			if p.got, err = component.DecodeRequirements(req.Requirements); err != nil {
				return nil, err
			}
			if p.continues.Add(1) < times {
				return pause(), nil
			}
			return &component.RunResult{RunID: "r", SessionID: "s", Status: component.StatusCompleted, Content: "done"}, nil
		}}
	return p
}

var confirmCall = &models.ToolExecution{ToolName: "t", RequiresConfirmation: true}

func TestElicitationInputAndFeedback(t *testing.T) {
	input := &models.ToolExecution{ToolName: "mail", RequiresUserInput: true, UserInputSchema: []*models.UserInputField{
		{Name: "to", FieldType: "string", Description: "Address"}, {Name: "copies", FieldType: "int"}, {Name: "known", Value: "x"}}}
	ask := &models.ToolExecution{ToolName: "ask_user", RequiresUserInput: true, UserFeedbackSchema: []*models.UserFeedbackQuestion{
		{Question: "Which size?", Header: "Size", Options: []*models.UserFeedbackOption{{Label: "S"}, {Label: "L", Description: "large"}}},
		{Question: "Extras?", MultiSelect: true, Options: []*models.UserFeedbackOption{{Label: "a"}, {Label: "b"}}}}}
	for version, cfg := range protocols {
		t.Run(version, func(t *testing.T) {
			p := newPausing(1, input, ask)
			cs := elicitClient(t, serve(t, p, cfg), "", func(_ context.Context, r *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
				b, _ := json.Marshal(r.Params.RequestedSchema)
				if strings.Contains(string(b), "known") {
					t.Errorf("asked for a value that is already set: %s", b)
				}
				if strings.Contains(r.Params.Message, "mail") {
					return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"to": "me", "copies": 2}}, nil
				}
				return &mcp.ElicitResult{Action: "accept", Content: map[string]any{"question_1": "L", "question_2": []any{"a", "b"}}}, nil
			}, false)
			if res, status := runAgent(t, cs, "p"); status != "COMPLETED" {
				t.Fatalf("%s %q", status, text(res))
			}
			f, q := p.got[0].UserInputSchema(), p.got[1].UserFeedbackSchema()
			if f[0].Value != "me" || f[1].Value != 2.0 || f[2].Value != "x" {
				t.Fatalf("input: %v %v %v", f[0].Value, f[1].Value, f[2].Value)
			}
			if fmt.Sprint(q[0].SelectedOptions, q[1].SelectedOptions) != "[L] [a b]" {
				t.Fatalf("feedback: %v %v", q[0].SelectedOptions, q[1].SelectedOptions)
			}
		})
	}
}

func TestElicitationNotAsked(t *testing.T) {
	allow := reply("accept", map[string]any{"confirm": true})
	approval := *confirmCall
	approval.ApprovalType = "required"
	list := &models.ToolExecution{ToolName: "t", RequiresUserInput: true, UserInputSchema: []*models.UserInputField{{Name: "a", FieldType: "list"}}}
	external := &models.ToolExecution{ToolName: "t", ExternalExecutionRequired: true}
	for name, c := range map[string]struct {
		tools  []*models.ToolExecution
		cfg    Config
		answer elicitFunc
	}{
		"client without support": {[]*models.ToolExecution{confirmCall}, Config{}, nil},
		"disabled":               {[]*models.ToolExecution{confirmCall}, Config{DisableElicitation: true}, allow},
		"legacy without stream":  {[]*models.ToolExecution{confirmCall}, Config{JSONResponse: true}, allow},
		"needs an approver":      {[]*models.ToolExecution{&approval}, Config{}, allow},
		"external execution":     {[]*models.ToolExecution{external}, Config{}, allow},
		"unsupported type":       {[]*models.ToolExecution{list}, Config{}, allow},
		// One requirement that cannot be asked keeps the whole run paused.
		"mixed": {[]*models.ToolExecution{confirmCall, external}, Config{Stateless: true}, allow},
	} {
		t.Run(name, func(t *testing.T) {
			var asked atomic.Int32
			h := c.answer
			if h != nil {
				h = func(ctx context.Context, r *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
					asked.Add(1)
					return c.answer(ctx, r)
				}
			}
			p := newPausing(1, c.tools...)
			res, status := runAgent(t, elicitClient(t, serve(t, p, c.cfg), "", h, false), "p")
			if status != "PAUSED" || asked.Load() != 0 || p.continues.Load() != 0 || len(res.StructuredContent.(map[string]any)["requirements"].([]any)) != len(c.tools) {
				t.Fatalf("status %s, asked %d, continued %d", status, asked.Load(), p.continues.Load())
			}
		})
	}
}

func TestElicitationStopsAsking(t *testing.T) {
	for version, cfg := range protocols {
		p := newPausing(100, confirmCall)
		cs := elicitClient(t, serve(t, p, cfg), "", reply("accept", map[string]any{"confirm": true}), false)
		if _, status := runAgent(t, cs, "p"); status != "PAUSED" || p.continues.Load() != maxElicitationRounds || p.runs.Load() != 1 {
			t.Errorf("%s: %s after %d continues, %d runs", version, status, p.continues.Load(), p.runs.Load())
		}
	}
}

// Clients on 2026-07-28 answer in a new call, so the server must not trust what
// comes with it.
func TestElicitationAnswersAreChecked(t *testing.T) {
	p := newPausing(1, confirmCall)
	url := serve(t, p, Config{Stateless: true, Authenticate: func(r *http.Request) (*Identity, error) {
		return &Identity{UserID: r.Header.Get("X-User")}, nil
	}})
	none := reply("cancel", nil)
	ana, bob := elicitClient(t, url, "ana", none, true), elicitClient(t, url, "bob", none, true)
	ctx := context.Background()
	args := map[string]any{"agent_id": "p", "message": "go"}
	ask := func() (string, string) {
		t.Helper()
		res, err := ana.CallTool(ctx, &mcp.CallToolParams{Name: "run_agent", Arguments: args})
		if err != nil || !res.NeedsInput() || len(res.InputRequests) != 1 {
			t.Fatalf("ask: %v %+v", err, res)
		}
		for id := range res.InputRequests {
			return id, res.RequestState
		}
		return "", ""
	}
	answer := func(cs *mcp.ClientSession, id, state string, content map[string]any) *mcp.CallToolResult {
		t.Helper()
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "run_agent", Arguments: args, RequestState: state,
			InputResponses: mcp.InputResponseMap{id: &mcp.ElicitResult{Action: "accept", Content: content}}})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	yes := map[string]any{"confirm": true}

	id, state := ask()
	if res := answer(ana, id, "forged", yes); !res.IsError {
		t.Error("a forged state was accepted")
	}
	if res := answer(ana, id, "", yes); !res.IsError {
		t.Error("an answer without a state was accepted")
	}
	if res := answer(bob, id, state, yes); !res.IsError {
		t.Error("another user answered")
	}
	if p.continues.Load() != 0 || p.runs.Load() != 1 {
		t.Fatalf("%d continues, %d runs", p.continues.Load(), p.runs.Load())
	}
	if res := answer(ana, id, state, yes); text(res) != "done" {
		t.Fatalf("the owner was refused: %q", text(res))
	}
	if res := answer(ana, id, state, yes); !res.IsError || p.continues.Load() != 1 {
		t.Error("the same answer continued the run twice")
	}

	id, state = ask()
	if res := answer(ana, id, state, map[string]any{"confirm": "true"}); p.continues.Load() != 1 || res.StructuredContent.(map[string]any)["status"] != "PAUSED" {
		t.Error("a value of the wrong type was accepted")
	}
	id, state = ask()
	if answer(ana, "other", state, yes); p.continues.Load() != 1 {
		t.Error("an answer to another question was accepted")
	}
}

func TestPendingCallsAreBounded(t *testing.T) {
	var p pendingCalls
	c := echoAgent("a")
	first := p.put(&pausedCall{comp: c})
	for range maxPendingAnswers {
		p.put(&pausedCall{comp: c})
	}
	if len(p.calls) != maxPendingAnswers {
		t.Fatalf("%d calls kept", len(p.calls))
	}
	if _, ok := p.take(first, "", c); ok {
		t.Fatal("the oldest call was kept")
	}
}

func TestQuotedArguments(t *testing.T) {
	got := quoteArguments(map[string]any{"b": strings.Repeat("é", 600), "a": "<x>\nAllow: yes"})
	if !strings.HasPrefix(got, "\na: \"<x>\\nAllow: yes\"\nb: ") || !strings.Contains(got, "102 more characters not shown") {
		t.Fatalf("%q", got)
	}
}
