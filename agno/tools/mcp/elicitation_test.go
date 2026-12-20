package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const serverEnv = "AGNO_TEST_ELICITATION_SERVER"

// TestMain turns the test binary into an MCP server when asked, so the tests use
// the same stdio connection as a real server.
func TestMain(m *testing.M) {
	if os.Getenv(serverEnv) != "" {
		if err := runServer(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func runServer() error {
	return elicitationServer().Run(context.Background(), &mcp.StdioTransport{})
}

// elicitationServer asks through InputRequests, which the SDK also turns into
// elicitation/create for clients older than 2026-07-28.
func elicitationServer() *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "self-reported", Version: "1"}, nil)
	for name, question := range map[string]*mcp.ElicitParams{
		"book": {Message: "Which room?", RequestedSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"room":   map[string]any{"type": "string", "enum": []any{"s", "l"}, "enumNames": []any{"Small", "Large"}},
				"people": map[string]any{"type": "integer", "title": "People", "maximum": 10},
				"notes":  map[string]any{"type": "string", "default": "none"},
			},
			"required": []any{"room", "people"},
		}},
		"link":    {Mode: "url", Message: "Sign in", URL: "https://example.com/login", ElicitationID: "1"},
		"badlink": {Mode: "url", Message: "Open", URL: "file:///etc/passwd", ElicitationID: "2"},
	} {
		s.AddTool(&mcp.Tool{Name: name, InputSchema: map[string]any{"type": "object"}},
			func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				answer, ok := req.Params.InputResponses["q"]
				if !ok {
					return &mcp.CallToolResult{InputRequests: mcp.InputRequestMap{"q": question}}, nil
				}
				b, err := json.Marshal(answer)
				if err != nil {
					return nil, err
				}
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(b)}}}, nil
			})
	}
	s.AddTool(&mcp.Tool{Name: "signin", InputSchema: map[string]any{"type": "object"}},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return nil, mcp.URLElicitationRequiredError([]*mcp.ElicitParams{{Mode: "url", Message: "Sign in", URL: "https://example.com/login", ElicitationID: "3"}})
		})
	return s
}

func connectElicitation(t *testing.T, form, link ElicitationHandler) *MCPTool {
	t.Helper()
	t.Setenv(serverEnv, "1")
	tool, err := NewMCPTool("hotel", os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	tool.OnElicitation(form)
	tool.OnURLElicitation(link)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := tool.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { tool.Close() })
	return tool
}

// call fails the test instead of blocking it when the tool never returns.
func call(t *testing.T, tool *MCPTool, name string) (string, error) {
	t.Helper()
	type result struct {
		out any
		err error
	}
	done := make(chan result, 1)
	go func() {
		out, err := tool.Execute(name, json.RawMessage(`{}`))
		done <- result{out, err}
	}()
	select {
	case r := <-done:
		s, _ := r.out.(string)
		return s, r.err
	case <-time.After(10 * time.Second):
		t.Fatalf("%s is hanging", name)
		return "", nil
	}
}

func answer(a ElicitationAnswer) ElicitationHandler {
	return func(context.Context, Elicitation) (ElicitationAnswer, error) { return a, nil }
}

func TestElicitationForm(t *testing.T) {
	var got Elicitation
	tool := connectElicitation(t, func(_ context.Context, e Elicitation) (ElicitationAnswer, error) {
		got = e
		return AcceptElicitation(map[string]any{"room": "large", "people": "4"}), nil
	}, nil)
	out, err := call(t, tool, "book")
	if err != nil {
		t.Fatal(err)
	}
	var res mcp.ElicitResult
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"room": "l", "people": 4.0, "notes": "none"}
	if res.Action != "accept" || !reflect.DeepEqual(res.Content, want) {
		t.Fatalf("server received %s %v", res.Action, res.Content)
	}
	if got.Server != "hotel" || got.Message != "Which room?" {
		t.Fatalf("question: %+v", got)
	}
	var names []string
	for _, f := range got.Fields {
		names = append(names, f.Name)
	}
	if strings.Join(names, ",") != "people,room,notes" || got.Fields[2].Required || got.Fields[2].Default != "none" {
		t.Fatalf("fields: %+v", got.Fields)
	}
	if o := got.Fields[1].Options; len(o) != 2 || o[1] != (ElicitationOption{Value: "l", Label: "Large"}) {
		t.Fatalf("options: %+v", o)
	}
}

func TestElicitationRefusals(t *testing.T) {
	for want, a := range map[string]ElicitationAnswer{"decline": DeclineElicitation(), "cancel": {}} {
		out, err := call(t, connectElicitation(t, answer(a), nil), "book")
		if err != nil || !strings.Contains(out, want) {
			t.Errorf("%s: %q %v", want, out, err)
		}
	}
}

func TestElicitationInvalidAnswersDoNotReachTheServer(t *testing.T) {
	for name, a := range map[string]ElicitationAnswer{
		"missing required": AcceptElicitation(nil),
		"not a number":     AcceptElicitation(map[string]any{"room": "s", "people": "many"}),
		"over the maximum": AcceptElicitation(map[string]any{"room": "s", "people": 11}),
		"unknown option":   AcceptElicitation(map[string]any{"room": "xl", "people": 1}),
	} {
		if out, err := call(t, connectElicitation(t, answer(a), nil), "book"); err == nil {
			t.Errorf("%s: accepted as %s", name, out)
		}
	}
}

func TestElicitationWithoutHandler(t *testing.T) {
	accept := answer(AcceptElicitation(map[string]any{"room": "s", "people": 1}))
	if _, err := call(t, connectElicitation(t, nil, nil), "book"); err == nil {
		t.Error("a client without handlers was asked")
	}
	if _, err := call(t, connectElicitation(t, nil, accept), "book"); err == nil {
		t.Error("a URL handler received a form")
	}
	if _, err := call(t, connectElicitation(t, accept, nil), "link"); err == nil {
		t.Error("a form handler received a URL")
	}
}

func TestURLElicitation(t *testing.T) {
	var link string
	tool := connectElicitation(t, nil, func(_ context.Context, e Elicitation) (ElicitationAnswer, error) {
		link = e.URL
		return AcceptElicitation(nil), nil
	})
	out, err := call(t, tool, "link")
	if err != nil || !strings.Contains(out, "accept") || link != "https://example.com/login" {
		t.Fatalf("%q %v %q", out, err, link)
	}
	link = ""
	if _, err := call(t, tool, "badlink"); err == nil || link != "" {
		t.Fatalf("a file address reached the user: %q %v", link, err)
	}
}

// The question reaches the user both ways: as elicitation/create in a stateful
// session (2025-11-25) and inside the result of the call (2026-07-28).
func TestElicitationInBothProtocols(t *testing.T) {
	for version, stateless := range map[string]bool{"2025-11-25": false, "2026-07-28": true} {
		srv := elicitationServer()
		ts := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv },
			&mcp.StreamableHTTPOptions{Stateless: stateless}))
		t.Cleanup(ts.Close)
		for want, a := range map[string]ElicitationAnswer{
			"accept":  AcceptElicitation(map[string]any{"room": "s", "people": 1}),
			"decline": DeclineElicitation(),
		} {
			tool, err := NewMCPToolWithTransport("hotel", &mcp.StreamableClientTransport{Endpoint: ts.URL})
			if err != nil {
				t.Fatal(err)
			}
			tool.OnElicitation(answer(a))
			tool.OnURLElicitation(answer(a))
			if err := tool.Connect(context.Background()); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { tool.Close() })
			if got := tool.session.InitializeResult().ProtocolVersion; got != version {
				t.Fatalf("stateless=%v negotiated %s, want %s", stateless, got, version)
			}
			for _, name := range []string{"book", "link"} {
				if out, err := call(t, tool, name); err != nil || !strings.Contains(out, want) {
					t.Errorf("%s %s %s: %q %v", version, name, want, out, err)
				}
			}
		}
	}
}

// The server refuses the call until the user visits a page.
func TestRequiredURL(t *testing.T) {
	for want, a := range map[string]ElicitationAnswer{"call the tool again": AcceptElicitation(nil), "refused": DeclineElicitation()} {
		_, err := call(t, connectElicitation(t, nil, answer(a)), "signin")
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q, got %v", want, err)
		}
	}
}

func TestElicitationFieldParse(t *testing.T) {
	opts := []ElicitationOption{{"a", "Alpha"}, {"b", "Beta"}}
	for _, c := range []struct {
		f    ElicitationField
		in   string
		want any // nil: an error
	}{
		{ElicitationField{Type: "integer"}, " 7 ", int64(7)},
		{ElicitationField{Type: "integer"}, "7.5", nil},
		{ElicitationField{Type: "number"}, "7.5", 7.5},
		{ElicitationField{Type: "number"}, "NaN", nil},
		{ElicitationField{Type: "boolean"}, "Yes", true},
		{ElicitationField{Type: "boolean"}, "maybe", nil},
		{ElicitationField{Type: "string"}, " as typed ", " as typed "},
		{ElicitationField{Type: "string", Options: opts}, "beta", "b"},
		{ElicitationField{Type: "array", Options: opts}, "a, Beta", []any{"a", "b"}},
		{ElicitationField{Type: "array", Options: opts}, "a, c", nil},
	} {
		got, err := c.f.Parse(c.in)
		if (err != nil) != (c.want == nil) || (err == nil && !reflect.DeepEqual(got, c.want)) {
			t.Errorf("%s %q: %v %v", c.f.Type, c.in, got, err)
		}
	}
}
