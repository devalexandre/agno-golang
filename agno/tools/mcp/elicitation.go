package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Elicitation is a question a server asks the user while one of its tools runs.
//
// The text comes from the server: show Server next to it, so the user knows who
// is asking, and always let the user decline.
type Elicitation struct {
	// Server is the name given to the MCPTool, not one chosen by the server.
	Server  string
	Message string
	// Fields is the form to fill in, required fields first. It may be empty when
	// the server only wants a confirmation.
	Fields []ElicitationField
	// URL is the page to open, set only for OnURLElicitation.
	URL string
}

// ElicitationField is one value of the form.
type ElicitationField struct {
	Name        string
	Title       string
	Description string
	// Type is "string", "integer", "number", "boolean" or "array" (several of
	// Options).
	Type     string
	Required bool
	Default  any
	// Options limits the answer to these values, when not empty.
	Options []ElicitationOption
	// Schema is the JSON schema of the field, with limits such as maxLength.
	Schema map[string]any
}

// ElicitationOption is an accepted value and the text to show for it.
type ElicitationOption struct {
	Value string
	Label string
}

// ElicitationAnswer is the user's answer. The zero value cancels.
type ElicitationAnswer struct {
	action string
	values map[string]any
}

// AcceptElicitation sends the values of the form. A value may be the text the
// user typed: it is converted with ElicitationField.Parse.
func AcceptElicitation(values map[string]any) ElicitationAnswer {
	return ElicitationAnswer{action: "accept", values: values}
}

// DeclineElicitation tells the server that the user said no.
func DeclineElicitation() ElicitationAnswer { return ElicitationAnswer{action: "decline"} }

// CancelElicitation tells the server that the user left without answering.
func CancelElicitation() ElicitationAnswer { return ElicitationAnswer{action: "cancel"} }

// ElicitationHandler asks the user and returns the answer. The tool call waits
// for it, so it should stop when ctx is done. It can be called concurrently.
type ElicitationHandler func(ctx context.Context, e Elicitation) (ElicitationAnswer, error)

// OnElicitation lets the server ask the user to fill in a form while a tool
// runs. Call it before Connect. Without it, the server is told that this client
// cannot ask.
func (m *MCPTool) OnElicitation(h ElicitationHandler) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.onForm = h
}

// OnURLElicitation lets the server ask the user to open a page, for example to
// sign in. Call it before Connect. Show the whole URL and open it only after the
// user agrees; AcceptElicitation(nil) means that they agreed, not that they
// finished on the page.
func (m *MCPTool) OnURLElicitation(h ElicitationHandler) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.onURL = h
}

// clientOptions declares only the kinds of question that have a handler. It
// returns nil, the SDK defaults, when there is none. m.mu must be held.
func (m *MCPTool) clientOptions() *mcp.ClientOptions {
	if m.onForm == nil && m.onURL == nil && !m.tasks {
		return nil
	}
	opts := &mcp.ClientOptions{Capabilities: &mcp.ClientCapabilities{
		RootsV2: &mcp.RootCapabilities{ListChanged: true}, // the SDK default
	}}
	if m.tasks {
		opts.Capabilities.AddExtension(TasksExtension, nil)
	}
	if m.onForm == nil && m.onURL == nil {
		return opts
	}
	caps := &mcp.ElicitationCapabilities{}
	if m.onForm != nil {
		caps.Form = &mcp.FormElicitationCapabilities{}
	}
	if m.onURL != nil {
		caps.URL = &mcp.URLElicitationCapabilities{}
	}
	opts.ElicitationHandler = m.elicitor().handle
	opts.Capabilities.Elicitation = caps
	return opts
}

// elicitor keeps its own copy of the handlers, so a question that arrives while
// Connect holds the lock does not wait for it.
type elicitor struct {
	server        string
	onForm, onURL ElicitationHandler
}

// elicitor copies the handlers. m.mu must be held.
func (m *MCPTool) elicitor() *elicitor {
	return &elicitor{server: m.name, onForm: m.onForm, onURL: m.onURL}
}

// callTool calls a tool of the server. A server can refuse a call until the user
// visits a page; the SDK only returns that error, so the question is asked here.
func (m *MCPTool) callTool(ctx context.Context, name string, args map[string]any) (*mcp.CallToolResult, error) {
	m.mu.RLock()
	session, e, timeout, tasks := m.session, m.elicitor(), m.taskTimeout, m.tasks
	m.mu.RUnlock()
	result, err := session.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		if asked := e.requiredURLs(ctx, err); asked != nil {
			err = asked
		}
		return nil, fmt.Errorf("MCP tool call failed: %w", err)
	}
	if task, ok := taskOf(result); ok && tasks {
		if result, err = m.followTask(ctx, session, e, timeout, task); err != nil {
			return nil, fmt.Errorf("MCP tool call failed: %w", err)
		}
	}
	return result, nil
}

// requiredURLs asks the user to open the pages listed in a "URL elicitation
// required" error and returns what to tell the model. It returns nil for any
// other error. The call is not repeated here: accepting means that the page was
// opened, not that the user finished there.
func (e *elicitor) requiredURLs(ctx context.Context, err error) error {
	var rpcErr *jsonrpc.Error
	if e.onURL == nil || !errors.As(err, &rpcErr) || rpcErr.Code != mcp.CodeURLElicitationRequired {
		return nil
	}
	var data struct {
		Elicitations []struct {
			Mode    string `json:"mode"`
			Message string `json:"message"`
			URL     string `json:"url"`
		} `json:"elicitations"`
	}
	if json.Unmarshal(rpcErr.Data, &data) != nil || len(data.Elicitations) == 0 {
		return nil
	}
	for _, q := range data.Elicitations {
		if q.Mode != "url" {
			return nil
		}
	}
	for _, q := range data.Elicitations {
		res, err := e.handleURL(ctx, Elicitation{Server: e.server, Message: q.Message}, q.URL)
		if err != nil {
			return err
		}
		if res.Action != "accept" {
			return fmt.Errorf("the tool needs the user to visit %s first, and they refused (%s)", q.URL, res.Action)
		}
	}
	return errors.New("the user opened the page this tool needs; call the tool again once they say they finished there")
}

func (e *elicitor) handle(ctx context.Context, req *mcp.ElicitRequest) (*mcp.ElicitResult, error) {
	q := Elicitation{Server: e.server, Message: req.Params.Message}
	if req.Params.Mode == "url" {
		return e.handleURL(ctx, q, req.Params.URL)
	}
	if e.onForm == nil {
		return nil, errors.New("client does not support form elicitation")
	}
	fields, err := elicitationFields(req.Params.RequestedSchema)
	if err != nil {
		return nil, err
	}
	q.Fields = fields
	ans, err := e.onForm(ctx, q)
	if err != nil {
		return nil, err
	}
	if ans.action != "accept" {
		return ans.result(), nil
	}
	// Never nil: the SDK checks required fields only when there is content.
	content := make(map[string]any, len(ans.values))
	for k, v := range ans.values {
		content[k] = v
	}
	for _, f := range fields {
		if text, ok := content[f.Name].(string); ok {
			if content[f.Name], err = f.Parse(text); err != nil {
				return nil, err
			}
		}
	}
	return &mcp.ElicitResult{Action: "accept", Content: content}, nil
}

func (e *elicitor) handleURL(ctx context.Context, q Elicitation, link string) (*mcp.ElicitResult, error) {
	if e.onURL == nil {
		return nil, errors.New("client does not support URL elicitation")
	}
	u, err := url.Parse(link)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, fmt.Errorf("elicitation URL %q is not a web address", link)
	}
	q.URL = link
	ans, err := e.onURL(ctx, q)
	if err != nil {
		return nil, err
	}
	return ans.result(), nil
}

func (a ElicitationAnswer) result() *mcp.ElicitResult {
	if a.action == "" {
		a.action = "cancel"
	}
	return &mcp.ElicitResult{Action: a.action}
}

// Parse converts the text typed by the user to the type of the field. For a
// field with options it accepts the value or the label; for an array, a list
// separated by commas. Limits such as minLength are checked when the answer is
// sent.
func (f ElicitationField) Parse(text string) (any, error) {
	switch f.Type {
	case "integer":
		n, err := strconv.ParseInt(strings.TrimSpace(text), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("%s: %q is not a whole number", f.Name, text)
		}
		return n, nil
	case "number":
		// Read as JSON, which has no NaN or infinity.
		var n float64
		if err := json.Unmarshal([]byte(strings.TrimSpace(text)), &n); err != nil || strings.TrimSpace(text) == "null" {
			return nil, fmt.Errorf("%s: %q is not a number", f.Name, text)
		}
		return n, nil
	case "boolean":
		switch strings.ToLower(strings.TrimSpace(text)) {
		case "true", "yes", "y", "1":
			return true, nil
		case "false", "no", "n", "0":
			return false, nil
		}
		return nil, fmt.Errorf("%s: %q is not yes or no", f.Name, text)
	case "array":
		values := []any{}
		for _, part := range strings.Split(text, ",") {
			if part = strings.TrimSpace(part); part == "" {
				continue
			}
			v, err := f.option(part)
			if err != nil {
				return nil, err
			}
			values = append(values, v)
		}
		return values, nil
	}
	if len(f.Options) > 0 {
		return f.option(text)
	}
	return text, nil
}

func (f ElicitationField) option(text string) (string, error) {
	for _, o := range f.Options {
		if o.Value == text {
			return o.Value, nil
		}
	}
	for _, o := range f.Options {
		if strings.EqualFold(o.Label, strings.TrimSpace(text)) {
			return o.Value, nil
		}
	}
	return "", fmt.Errorf("%s: %q is not one of the options", f.Name, text)
}

// elicitationFields reads the requested schema: a flat object, already checked
// by the SDK.
func elicitationFields(schema any) ([]ElicitationField, error) {
	if schema == nil {
		return nil, nil
	}
	raw, err := json.Marshal(schema)
	if err != nil {
		return nil, err
	}
	var form struct {
		Properties map[string]map[string]any `json:"properties"`
		Required   []string                  `json:"required"`
	}
	if err := json.Unmarshal(raw, &form); err != nil {
		return nil, fmt.Errorf("invalid elicitation schema: %w", err)
	}
	required := map[string]bool{}
	for _, name := range form.Required {
		required[name] = true
	}
	fields := make([]ElicitationField, 0, len(form.Properties))
	for name, p := range form.Properties {
		f := ElicitationField{Name: name, Required: required[name], Default: p["default"], Schema: p}
		f.Type, _ = p["type"].(string)
		f.Title, _ = p["title"].(string)
		f.Description, _ = p["description"].(string)
		f.Options = elicitationOptions(p)
		fields = append(fields, f)
	}
	// JSON objects have no order, so use a stable one.
	sort.Slice(fields, func(i, j int) bool {
		if fields[i].Required != fields[j].Required {
			return fields[i].Required
		}
		return fields[i].Name < fields[j].Name
	})
	return fields, nil
}

func elicitationOptions(p map[string]any) []ElicitationOption {
	if items, ok := p["items"].(map[string]any); ok {
		p = items
	}
	var out []ElicitationOption
	for _, key := range []string{"oneOf", "anyOf"} {
		list, _ := p[key].([]any)
		for _, item := range list {
			o, _ := item.(map[string]any)
			value, ok := o["const"].(string)
			if !ok {
				continue
			}
			label, _ := o["title"].(string)
			if label == "" {
				label = value
			}
			out = append(out, ElicitationOption{Value: value, Label: label})
		}
	}
	values, _ := p["enum"].([]any)
	names, _ := p["enumNames"].([]any)
	for i, v := range values {
		value, ok := v.(string)
		if !ok {
			continue
		}
		label := value
		if i < len(names) {
			if n, ok := names[i].(string); ok {
				label = n
			}
		}
		out = append(out, ElicitationOption{Value: value, Label: label})
	}
	return out
}
