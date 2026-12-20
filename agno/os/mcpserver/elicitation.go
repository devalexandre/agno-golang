package mcpserver

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/devalexandre/agno-golang/agno/models"
	"github.com/devalexandre/agno-golang/agno/os/component"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	// maxElicitationRounds is how many times one run tool call asks before it
	// returns the paused result instead.
	maxElicitationRounds = 5
	// elicitationTimeout bounds one wait for an answer while the call is open.
	elicitationTimeout = 10 * time.Minute
	// pendingAnswerTTL and maxPendingAnswers bound the questions kept for clients
	// that answer in a new call.
	pendingAnswerTTL  = time.Hour
	maxPendingAnswers = 1000
	// maxQuotedArgument is how much of each argument a confirmation quotes.
	maxQuotedArgument = 500
	// protocolInputRequests is the first version where a server asks by returning
	// the question, instead of sending a request during the call.
	protocolInputRequests = "2026-07-28"
)

// question is what to ask the user to resolve one requirement.
type question struct {
	id      string
	message string
	schema  *jsonschema.Schema
}

func (q question) params() *mcp.ElicitParams {
	return &mcp.ElicitParams{Mode: "form", Message: q.message, RequestedSchema: q.schema}
}

// pausedCall is a run waiting for the answers of the client's user.
type pausedCall struct {
	comp      component.Component
	res       *component.RunResult
	userID    string // advisory or authenticated, used to continue the run
	caller    string // authenticated caller, "" when anonymous
	questions []question
	round     int
	expires   time.Time
}

// pendingCalls holds the paused calls by an unguessable token. The client only
// carries the token: which run it is, and for whom, never comes from the client.
type pendingCalls struct {
	mu    sync.Mutex
	calls map[string]*pausedCall
}

func (p *pendingCalls) put(c *pausedCall) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := time.Now()
	if p.calls == nil {
		p.calls = map[string]*pausedCall{}
	}
	oldest := ""
	for token, other := range p.calls {
		if now.After(other.expires) {
			delete(p.calls, token)
		} else if oldest == "" || other.expires.Before(p.calls[oldest].expires) {
			oldest = token
		}
	}
	if len(p.calls) >= maxPendingAnswers {
		delete(p.calls, oldest)
	}
	c.expires = now.Add(pendingAnswerTTL)
	token := rand.Text()
	p.calls[token] = c
	return token
}

// take removes and returns the call, so an answer sent twice continues the run
// only once. A call of another caller or component is left in place.
func (p *pendingCalls) take(token, caller string, comp component.Component) (*pausedCall, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	c, ok := p.calls[token]
	if !ok || time.Now().After(c.expires) || c.caller != caller || c.comp.Kind() != comp.Kind() || c.comp.ID() != comp.ID() {
		return nil, false
	}
	delete(p.calls, token)
	return c, true
}

func callerID(ctx context.Context) string {
	if id := IdentityFromContext(ctx); id != nil {
		return id.UserID
	}
	return ""
}

// isAnswer reports whether a run tool call answers a question instead of
// starting a run.
func isAnswer(req *mcp.CallToolRequest) bool {
	return req != nil && req.Params != nil && (req.Params.RequestState != "" || req.Params.InputResponses != nil)
}

// resumeAnswered continues the paused run that a call answers.
func (s *Server) resumeAnswered(ctx context.Context, req *mcp.CallToolRequest, c component.Component) (*mcp.CallToolResult, error) {
	call, ok := s.pending.take(req.Params.RequestState, callerID(ctx), c)
	if !ok {
		// Never fall back to a new run: it would repeat the original message.
		return nil, errors.New("this answer does not match a run waiting for input: it was already answered, it expired, or the server restarted")
	}
	answers := make(map[string]*mcp.ElicitResult, len(req.Params.InputResponses))
	for id, r := range req.Params.InputResponses {
		if a, ok := r.(*mcp.ElicitResult); ok {
			answers[id] = a
		}
	}
	next, done, err := s.continueAnswered(ctx, call, answers)
	if err != nil || done {
		return s.finish(c, next, err)
	}
	return s.resolvePause(ctx, req, c, next, call.userID, call.round+1)
}

func (s *Server) finish(c component.Component, res *component.RunResult, err error) (*mcp.CallToolResult, error) {
	if err != nil {
		return nil, err
	}
	return s.runResult(c, res), nil
}

// resolvePause asks the client's user to resolve a paused run and continues it.
// A pause that cannot be asked about, or that the user leaves open, is returned
// as PAUSED, to be resolved with continue_run.
func (s *Server) resolvePause(ctx context.Context, req *mcp.CallToolRequest, c component.Component, res *component.RunResult, userID string, round int) (*mcp.CallToolResult, error) {
	for ; round < maxElicitationRounds; round++ {
		questions := s.questionsFor(req, c, res)
		if questions == nil {
			break
		}
		call := &pausedCall{comp: c, res: res, userID: userID, caller: callerID(ctx), questions: questions, round: round}
		if req.ProtocolVersion() >= protocolInputRequests {
			asked := make(mcp.InputRequestMap, len(questions))
			for _, q := range questions {
				asked[q.id] = q.params()
			}
			return &mcp.CallToolResult{InputRequests: asked, RequestState: s.pending.put(call)}, nil
		}
		answers, err := askNow(ctx, req.Session, questions)
		if err != nil {
			log.Printf("mcp: could not ask the client about run %s: %v", res.RunID, err)
			break
		}
		next, done, err := s.continueAnswered(ctx, call, answers)
		if err != nil || done {
			return s.finish(c, next, err)
		}
		res = next
	}
	return s.runResult(c, res), nil
}

// askNow asks over the open call. It stops at the first question left open,
// since the run cannot continue without it.
func askNow(ctx context.Context, session *mcp.ServerSession, questions []question) (map[string]*mcp.ElicitResult, error) {
	answers := make(map[string]*mcp.ElicitResult, len(questions))
	for _, q := range questions {
		askCtx, cancel := context.WithTimeout(ctx, elicitationTimeout)
		a, err := session.Elicit(askCtx, q.params())
		cancel()
		if err != nil {
			return nil, err
		}
		answers[q.id] = a
		if a.Action == "cancel" {
			break
		}
	}
	return answers, nil
}

// continueAnswered applies the answers and continues the run. done reports that
// the run stays as it is: something was left open, or it cannot be continued.
func (s *Server) continueAnswered(ctx context.Context, call *pausedCall, answers map[string]*mcp.ElicitResult) (res *component.RunResult, done bool, err error) {
	// The answers go on a copy: a pause answered only in part is returned with
	// every requirement open.
	reqs, err := component.DecodeRequirements(call.res.Requirements)
	if err != nil {
		return nil, false, err
	}
	schemas := make(map[string]*jsonschema.Schema, len(call.questions))
	for _, q := range call.questions {
		schemas[q.id] = q.schema
	}
	for _, r := range reqs {
		if schemas[r.ID] == nil || !applyAnswer(r, schemas[r.ID], answers[r.ID]) {
			return call.res, true, nil
		}
	}
	next, err := component.Continue(ctx, call.comp, component.ContinueRequest{
		RunID: call.res.RunID, SessionID: call.res.SessionID, UserID: call.userID,
		Requirements: component.EncodeRequirements(reqs),
	})
	if errors.Is(err, component.ErrNotSupported) {
		return call.res, true, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("continue run %s of session %s: %w", call.res.RunID, call.res.SessionID, err)
	}
	return next, false, nil
}

// questionsFor returns a question for every requirement of a paused run, or nil
// when the run is not paused, the client cannot ask, or any requirement cannot
// be put in a form.
func (s *Server) questionsFor(req *mcp.CallToolRequest, c component.Component, res *component.RunResult) []question {
	if s.cfg.DisableElicitation || res.Status != component.StatusPaused || req == nil || !clientCanElicit(req) {
		return nil
	}
	if _, ok := c.(component.Continuer); !ok {
		return nil
	}
	// With JSON answers an older client has no open stream to receive a question.
	if s.cfg.JSONResponse && req.ProtocolVersion() < protocolInputRequests {
		return nil
	}
	reqs, err := component.DecodeRequirements(res.Requirements)
	if err != nil || len(reqs) == 0 {
		return nil
	}
	out := make([]question, 0, len(reqs))
	seen := map[string]bool{}
	for _, r := range reqs {
		q, ok := questionFor(r)
		if !ok || seen[q.id] {
			return nil
		}
		seen[q.id] = true
		out = append(out, q)
	}
	return out
}

func clientCanElicit(req *mcp.CallToolRequest) bool {
	caps := req.ClientCapabilities()
	// Before 2025-11-25 clients sent an empty object, which means forms.
	return caps != nil && caps.Elicitation != nil && (caps.Elicitation.Form != nil || caps.Elicitation.URL == nil)
}

func questionFor(r *models.RunRequirement) (question, bool) {
	te := r.ToolExecution
	// A pause that an approver must resolve is not put to the caller.
	if r.ID == "" || te == nil || te.ApprovalType != "" || r.NeedsExternalExecution() {
		return question{}, false
	}
	q := question{id: r.ID}
	who := te.ToolName
	if r.MemberAgentName != "" {
		who += " (" + r.MemberAgentName + ")"
	}
	input, feedback := r.NeedsUserInput(), r.NeedsUserFeedback()
	switch {
	case r.NeedsConfirmation():
		if input || feedback {
			return question{}, false // one form cannot ask both
		}
		q.message = "Allow " + who + " to run?" + quoteArguments(te.ToolArgs)
		q.schema = form()
		addField(q.schema, "confirm", &jsonschema.Schema{Type: "boolean", Title: "Allow", Description: "Allow this tool call to run."}, true)
		addField(q.schema, "note", &jsonschema.Schema{Type: "string", Title: "Note", Description: "Optional reason, shown to the agent."}, false)
	case input:
		q.message = who + " needs some input to continue."
		q.schema = form()
		for _, f := range te.UserInputSchema {
			if f.Value != nil {
				continue
			}
			typ := formType(f.FieldType)
			if f.Name == "" || typ == "" {
				return question{}, false
			}
			addField(q.schema, f.Name, &jsonschema.Schema{Type: typ, Title: f.Name, Description: f.Description}, true)
		}
	case feedback:
		q.message = who + " needs your answer to continue."
		q.schema = form()
		for i, fq := range te.UserFeedbackSchema {
			if fq.SelectedOptions == nil {
				addField(q.schema, feedbackField(i), feedbackSchema(fq), true)
			}
		}
	default:
		return question{}, false
	}
	return q, len(q.schema.Properties) > 0
}

func form() *jsonschema.Schema {
	return &jsonschema.Schema{Type: "object", Properties: map[string]*jsonschema.Schema{}}
}

func addField(s *jsonschema.Schema, name string, field *jsonschema.Schema, required bool) {
	if _, dup := s.Properties[name]; !dup {
		s.PropertyOrder = append(s.PropertyOrder, name)
		if required {
			s.Required = append(s.Required, name)
		}
	}
	s.Properties[name] = field
}

// formType maps the type of an input field, which tools write in JSON schema
// terms and models may write in Python terms. It returns "" for a type that a
// form cannot ask for, such as a list.
func formType(t string) string {
	switch t {
	case "", "string", "str":
		return "string"
	case "integer", "int":
		return "integer"
	case "number", "float":
		return "number"
	case "boolean", "bool":
		return "boolean"
	}
	return ""
}

func feedbackField(i int) string { return fmt.Sprintf("question_%d", i+1) }

func feedbackSchema(q *models.UserFeedbackQuestion) *jsonschema.Schema {
	s := &jsonschema.Schema{Type: "string", Title: q.Header, Description: q.Question}
	if s.Title == "" {
		s.Title = q.Question
	}
	if len(q.Options) == 0 {
		return s
	}
	labels := make([]any, len(q.Options))
	for i, o := range q.Options {
		labels[i] = o.Label
		if o.Description != "" {
			s.Description += fmt.Sprintf("\n- %s: %s", o.Label, o.Description)
		}
	}
	if q.MultiSelect {
		s.Type, s.Items = "array", &jsonschema.Schema{Type: "string", Enum: labels}
	} else {
		s.Enum = labels
	}
	return s
}

// quoteArguments lists every argument of a call. Long values are cut and say so:
// the user must know that they are not seeing everything they approve.
func quoteArguments(args map[string]any) string {
	names := make([]string, 0, len(args))
	for name := range args {
		names = append(names, name)
	}
	sort.Strings(names)
	var sb strings.Builder
	for _, name := range names {
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		text := fmt.Sprint(args[name])
		if enc.Encode(args[name]) == nil {
			text = strings.TrimSpace(buf.String())
		}
		if n := utf8.RuneCountInString(text); n > maxQuotedArgument {
			text = string([]rune(text)[:maxQuotedArgument]) + fmt.Sprintf("... (%d more characters not shown)", n-maxQuotedArgument)
		}
		fmt.Fprintf(&sb, "\n%s: %s", name, text)
	}
	return sb.String()
}

// applyAnswer resolves a requirement from the user's answer. It returns false
// when the requirement is still open: no answer, a cancel, or values that do not
// fit the form.
func applyAnswer(r *models.RunRequirement, schema *jsonschema.Schema, a *mcp.ElicitResult) bool {
	if a == nil {
		return false
	}
	switch a.Action {
	case "decline":
		reject(r, "")
		return true
	case "accept":
	default:
		return false
	}
	content, ok := validContent(schema, a.Content)
	if !ok {
		return false
	}
	switch {
	case r.NeedsConfirmation():
		if content["confirm"] == true {
			return r.Confirm() == nil
		}
		note, _ := content["note"].(string)
		reject(r, note)
		return true
	case r.NeedsUserInput():
		return r.ProvideUserInput(content) == nil && !r.NeedsUserInput()
	case r.NeedsUserFeedback():
		for i, q := range r.ToolExecution.UserFeedbackSchema {
			if q.SelectedOptions != nil {
				continue
			}
			selected := []string{}
			switch v := content[feedbackField(i)].(type) {
			case string:
				selected = append(selected, v)
			case []any:
				for _, item := range v {
					if label, ok := item.(string); ok {
						selected = append(selected, label)
					}
				}
			}
			q.SelectedOptions = selected
		}
		r.ToolExecution.Answered = true
		return true
	}
	return false
}

// reject marks the call as refused, whatever it was waiting for: it does not run
// and the model is told why. The reason alone can read like a result ("the
// customer changed their mind"), so the message says first that nothing ran.
func reject(r *models.RunRequirement, reason string) {
	note := "The user refused this call. It was NOT executed."
	if reason != "" {
		note += " Reason given: " + reason
	}
	no := false
	r.Confirmation, r.ConfirmationNote = &no, note
	r.ToolExecution.Confirmed, r.ToolExecution.ConfirmationNote = &no, note
}

// validContent checks the values against the form. A client that answers in a
// new call is not checked by the SDK.
func validContent(schema *jsonschema.Schema, content map[string]any) (map[string]any, bool) {
	raw, err := json.Marshal(content)
	if err != nil {
		return nil, false
	}
	values := map[string]any{}
	if json.Unmarshal(raw, &values) != nil {
		return nil, false
	}
	resolved, err := schema.CloneSchemas().Resolve(nil)
	if err != nil || resolved.Validate(values) != nil {
		return nil, false
	}
	return values, true
}
