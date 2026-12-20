package team

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/devalexandre/agno-golang/agno/agent"
	"github.com/devalexandre/agno-golang/agno/models"
)

func TestStreamYieldsTheRunAsItHappens(t *testing.T) {
	tm := NewTeam(TeamConfig{
		Context: context.Background(), Name: "desk", Mode: CollaborateMode, Async: true,
		Model: &streamingModel{memberModel: memberModel{answer: "final"}, chunks: answerChunks},
		Members: members(t, map[string]models.AgnoModelInterface{
			"one": &memberModel{answer: "one"}, "two": &memberModel{answer: "two"},
		}, "one", "two"),
	})
	var kinds []EventKind
	var text strings.Builder
	started, done := map[string]bool{}, map[string]string{}
	var last Event
	for ev, err := range tm.Stream(context.Background(), "go") {
		if err != nil {
			t.Fatal(err)
		}
		kinds = append(kinds, ev.Kind)
		switch ev.Kind {
		case EventMemberStarted:
			started[ev.Member] = true
		case EventMemberDone:
			done[ev.Member] = ev.Text
		case EventText:
			text.WriteString(ev.Text)
		}
		last = ev
	}
	if !started["one"] || !started["two"] || done["one"] != "one: go" || done["two"] != "two: go" {
		t.Fatalf("member events: started %v done %v", started, done)
	}
	if text.String() != strings.Join(answerChunks, "") {
		t.Fatalf("text %q", text.String())
	}
	if last.Kind != EventDone || last.Response == nil || last.Response.TextContent != text.String() {
		t.Fatalf("the last event should be done with the response: %+v", last)
	}
	// Members start before they end, and the answer comes after them.
	firstText := -1
	for i, k := range kinds {
		if k == EventText && firstText < 0 {
			firstText = i
		}
		if k == EventMemberDone && firstText >= 0 {
			t.Fatalf("a member ended after the answer started: %v", kinds)
		}
	}
}

func TestLeavingTheStreamCancelsTheRun(t *testing.T) {
	slow := &blockingModel{started: make(chan struct{})}
	tm := NewTeam(TeamConfig{
		Context: context.Background(), Name: "desk", Mode: CollaborateMode,
		Model:   &memberModel{answer: "final"},
		Members: []*agent.Agent{namedAgent(t, agent.AgentConfig{Context: context.Background(), Name: "slow", Model: slow})},
	})
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		for ev := range tm.Stream(context.Background(), "go") {
			if ev.Kind == EventMemberStarted {
				break
			}
		}
	}()
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("leaving the loop did not stop the run")
	}
	if slow.calls.Load() > 1 {
		t.Fatalf("the member ran %d times", slow.calls.Load())
	}
}

func TestStreamYieldsTheErrorLast(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	tm := NewTeam(TeamConfig{
		Context: context.Background(), Name: "desk", Mode: CollaborateMode,
		Model:   &memberModel{answer: "final"},
		Members: members(t, map[string]models.AgnoModelInterface{"one": &memberModel{answer: "one"}}, "one"),
	})
	var errs int
	for _, err := range tm.Stream(ctx, "go") {
		if err != nil {
			errs++
		}
	}
	if errs != 1 {
		t.Fatalf("a cancelled run should yield one error, got %d", errs)
	}
}
