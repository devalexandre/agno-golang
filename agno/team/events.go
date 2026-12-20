package team

import (
	"context"
	"iter"

	"github.com/devalexandre/agno-golang/agno/models"
)

// EventKind says what happened in a team run.
type EventKind string

const (
	// EventMemberStarted: a member started its task (Member, Task).
	EventMemberStarted EventKind = "member_started"
	// EventMemberDone: a member ended its task (Member, Text, Response).
	EventMemberDone EventKind = "member_done"
	// EventText: the next part of the team's answer, as it is written (Text).
	EventText EventKind = "text"
	// EventDone: the run ended (Response). It is the last event.
	EventDone EventKind = "done"
)

// Event is something that happened while a team runs.
type Event struct {
	Kind EventKind
	// Member is the name of the member, for the member events.
	Member string
	// Task is what the member was asked to do, for EventMemberStarted.
	Task string
	// Text is a part of the answer for EventText, the member's answer for
	// EventMemberDone.
	Text string
	// Response is the member's run for EventMemberDone, the team's for
	// EventDone.
	Response *models.RunResponse
}

// Stream runs the team and yields what happens while it runs: each member
// starting and ending its task, the answer as it is written, and the end of
// the run with its response. A run that fails yields its error last.
//
//	for ev, err := range desk.Stream(ctx, "Plan a trip to Lisbon") {
//		if err != nil {
//			return err
//		}
//		if ev.Kind == team.EventText {
//			fmt.Print(ev.Text)
//		}
//	}
//
// Leaving the loop early (break or return) cancels the run and its members. The
// run stops too when ctx is done. A run that pauses for a person ends with
// EventDone and a response in the PAUSED status: continue it with ContinueRun.
func (t *Team) Stream(ctx context.Context, prompt string, opts ...RunOption) iter.Seq2[Event, error] {
	return func(yield func(Event, error) bool) {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()

		events := make(chan Event)
		// send hands an event to the loop, unless the loop is gone.
		send := func(ev Event) error {
			select {
			case events <- ev:
				return nil
			case <-ctx.Done():
				return context.Cause(ctx)
			}
		}
		type outcome struct {
			resp models.RunResponse
			err  error
		}
		ended := make(chan outcome, 1)
		go func() {
			resp, err := t.RunWithOptions(prompt, append(opts,
				WithContext(ctx),
				withSink(func(chunk []byte) error {
					return send(Event{Kind: EventText, Text: string(chunk)})
				}),
				withMemberStart(func(m TeamMember, task string) {
					_ = send(Event{Kind: EventMemberStarted, Member: m.GetName(), Task: task})
				}),
				withMemberObserver(func(m TeamMember, r models.RunResponse) {
					_ = send(Event{Kind: EventMemberDone, Member: m.GetName(), Text: r.TextContent, Response: &r})
				}),
			)...)
			ended <- outcome{resp, err}
		}()

		for {
			select {
			case ev := <-events:
				if !yield(ev, nil) {
					cancel()
					<-ended // the run stops with its context
					return
				}
			case out := <-ended:
				if out.err != nil {
					yield(Event{Kind: EventDone, Response: &out.resp}, out.err)
					return
				}
				yield(Event{Kind: EventDone, Response: &out.resp}, nil)
				return
			}
		}
	}
}

// withMemberStart calls fn when a member starts its task.
func withMemberStart(fn func(TeamMember, string)) RunOption {
	return func(o *RunOptions) { o.started = fn }
}
