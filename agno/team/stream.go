package team

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/devalexandre/agno-golang/agno/agent"
	"github.com/devalexandre/agno-golang/agno/models"
	"github.com/devalexandre/agno-golang/agno/utils"
)

// streamSink receives the answer of a run while it is written.
type streamSink struct {
	fn   func([]byte) error
	sent bool
}

type sinkKey struct{}

// withSink streams the answer to fn while the run goes on.
func withSink(fn func([]byte) error) RunOption {
	return func(o *RunOptions) { o.sink = fn }
}

// withMemberObserver calls fn with the answer of each member as it ends.
func withMemberObserver(fn func(TeamMember, models.RunResponse)) RunOption {
	return func(o *RunOptions) { o.observe = fn }
}

type observerKey struct{}

type startKey struct{}

// observeStart reports a member starting its task.
func observeStart(ctx context.Context, m TeamMember, task string) {
	if fn, ok := ctx.Value(startKey{}).(func(TeamMember, string)); ok {
		fn(m, task)
	}
}

func sinkOf(ctx context.Context) *streamSink {
	s, _ := ctx.Value(sinkKey{}).(*streamSink)
	return s
}

// observeMember reports the answer of a member that ended.
func observeMember(ctx context.Context, m TeamMember, resp models.RunResponse) {
	if fn, ok := ctx.Value(observerKey{}).(func(TeamMember, models.RunResponse)); ok {
		fn(m, resp)
	}
}

// invokeAnswer asks the leader model for the final answer, streaming it to the
// sink of the run when there is one.
func (t *Team) invokeAnswer(ctx context.Context, messages []models.Message) (*models.MessageResponse, error) {
	sink := sinkOf(ctx)
	if sink == nil {
		return t.model.Invoke(ctx, messages)
	}
	var full strings.Builder
	err := t.model.InvokeStream(ctx, messages, models.WithStreamingFunc(func(_ context.Context, chunk []byte) error {
		full.Write(chunk)
		sink.sent = true
		return sink.fn(chunk)
	}))
	if err != nil {
		return nil, err
	}
	if full.Len() > 0 {
		return &models.MessageResponse{Role: string(models.TypeAssistantRole), Content: full.String(), Model: t.model.GetID()}, nil
	}
	// A model that does not stream answers here.
	resp, err := t.model.Invoke(ctx, messages)
	if err != nil {
		return nil, err
	}
	if resp.Content != "" {
		sink.sent = true
		if err := sink.fn([]byte(resp.Content)); err != nil {
			return nil, err
		}
	}
	return resp, nil
}

// streamRunner is a member that can stream its answer.
type streamRunner interface {
	RunStreamContext(ctx context.Context, prompt string, fn func([]byte) error) (models.RunResponse, error)
}

// RunStreamContext streams the agent's answer and stops when ctx is done.
func (aw *AgentWrapper) RunStreamContext(ctx context.Context, prompt string, fn func([]byte) error) (models.RunResponse, error) {
	return aw.agent.RunStreamWithResponse(prompt, fn, agent.WithContext(ctx))
}

// runAnswerMember runs the member whose answer is the team's answer (route
// mode), streaming it to the sink of the run when there is one.
func (t *Team) runAnswerMember(ctx context.Context, m TeamMember, prompt string) (models.RunResponse, error) {
	sink := sinkOf(ctx)
	r, ok := m.(streamRunner)
	if sink == nil || !ok {
		return t.runMember(ctx, m, prompt)
	}
	if err := ctx.Err(); err != nil {
		return models.RunResponse{Status: models.RunStatusCancelled}, context.Cause(ctx)
	}
	// Its answer is the team's answer: it is not shown again as a member's.
	return r.RunStreamContext(ctx, prompt, func(chunk []byte) error {
		sink.sent = true
		return sink.fn(chunk)
	})
}

// streamedRun runs with the sink and observer of the options. Output guardrails
// must approve the answer before anyone sees it, so with them the answer is sent
// once, after the run, as they left it.
func (t *Team) streamedRun(ctx context.Context, o RunOptions, prompt string) (models.RunResponse, error) {
	var sink *streamSink
	if o.sink != nil && len(t.outputGuardrails) == 0 {
		sink = &streamSink{fn: o.sink}
		ctx = context.WithValue(ctx, sinkKey{}, sink)
	}
	var mu sync.Mutex // members of an async team start and end concurrently
	if o.observe != nil {
		ctx = context.WithValue(ctx, observerKey{}, func(m TeamMember, r models.RunResponse) {
			mu.Lock()
			defer mu.Unlock()
			o.observe(m, r)
		})
	}
	if o.started != nil {
		ctx = context.WithValue(ctx, startKey{}, func(m TeamMember, task string) {
			mu.Lock()
			defer mu.Unlock()
			o.started(m, task)
		})
	}
	resp, err := t.run(ctx, prompt)
	if err != nil || o.sink == nil || resp.Status == models.RunStatusPaused || resp.TextContent == "" {
		return resp, err
	}
	if sink == nil || !sink.sent {
		if err := o.sink([]byte(resp.TextContent)); err != nil {
			return resp, err
		}
	}
	return resp, nil
}

// errStreamedPartly ends a run whose answer failed after part of it was sent,
// instead of sending another answer after it.
var errStreamedPartly = errors.New("the answer failed after part of it was sent")

// PrintResponse runs the team and shows it in the terminal: the message, the
// answer of each member when ShowMembersResponses is set, the thinking of the
// leader and its answer. With stream, the answer is shown while it is written.
// Guardrails run as in Run: with output guardrails the answer is shown once
// they approve it.
func (t *Team) PrintResponse(prompt string, stream bool, markdown bool) {
	utils.SetMarkdownMode(markdown)
	shown, err := t.checkInput(t.baseContext(), prompt)
	if err != nil {
		utils.ErrorPanel(err)
		return
	}
	utils.PromptPanel(shown)

	panel := utils.StartSimplePanel(nil, time.Now(), markdown)
	live := utils.NewLiveWriter(panel)
	opts := []RunOption{withMemberObserver(func(m TeamMember, r models.RunResponse) {
		if t.showMembersResponses && r.TextContent != "" {
			_, answer := utils.ExtractThink(r.TextContent)
			panel <- utils.ContentUpdateMsg{PanelName: utils.MessageMember, AgentName: m.GetName(), Content: answer}
		}
	})}
	if stream {
		opts = append(opts, withSink(func(chunk []byte) error {
			live.Write(string(chunk))
			return nil
		}))
	}
	resp, err := t.RunWithOptions(prompt, opts...)
	if err == nil && !stream && resp.Status != models.RunStatusPaused {
		live.Write(resp.TextContent)
	}
	if err == nil && resp.Status != models.RunStatusPaused {
		live.End()
	}
	utils.ClosePanel(panel)

	switch {
	case resp.Status == models.RunStatusCancelled:
		utils.WarningPanel("The run was cancelled.")
	case err != nil:
		utils.ErrorPanel(err)
	case resp.Status == models.RunStatusPaused:
		var sb strings.Builder
		sb.WriteString("The run paused for a human. Resolve these and call ContinueRun:")
		for _, r := range resp.Requirements {
			if r.ToolExecution != nil {
				sb.WriteString("\n- " + r.MemberAgentName + ": " + r.ToolExecution.ToolName)
			}
		}
		utils.WarningPanel(sb.String())
	}
}
