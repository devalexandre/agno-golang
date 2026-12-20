package team

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/devalexandre/agno-golang/agno/agent"
	"github.com/devalexandre/agno-golang/agno/models"
)

// blockingModel answers only when its context is done, like a slow model.
type blockingModel struct {
	memberModel
	started chan struct{}
	calls   atomic.Int32
}

func (m *blockingModel) Invoke(ctx context.Context, _ []models.Message, _ ...models.Option) (*models.MessageResponse, error) {
	if m.calls.Add(1) == 1 {
		close(m.started)
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

func slowTeam(t *testing.T, mode TeamMode) (*Team, *blockingModel, *blockingModel) {
	t.Helper()
	first := &blockingModel{started: make(chan struct{})}
	second := &blockingModel{started: make(chan struct{})}
	tm := NewTeam(TeamConfig{
		Context: context.Background(), Name: "slow", Mode: mode,
		Model: &memberModel{answer: "plan"},
		Members: []*agent.Agent{
			namedAgent(t, agent.AgentConfig{Context: context.Background(), Name: "first", Model: first}),
			namedAgent(t, agent.AgentConfig{Context: context.Background(), Name: "second", Model: second}),
		},
	})
	return tm, first, second
}

type runOutcome struct {
	resp models.RunResponse
	err  error
}

func startRun(tm *Team, opts ...RunOption) chan runOutcome {
	out := make(chan runOutcome, 1)
	go func() {
		resp, err := tm.RunWithOptions("go", opts...)
		out <- runOutcome{resp, err}
	}()
	return out
}

func waitOutcome(t *testing.T, out chan runOutcome) runOutcome {
	t.Helper()
	select {
	case o := <-out:
		return o
	case <-time.After(5 * time.Second):
		t.Fatal("the run did not stop")
		return runOutcome{}
	}
}

func TestCancelRunStopsTheMembers(t *testing.T) {
	for _, mode := range []TeamMode{CoordinateMode, CollaborateMode} {
		t.Run(string(mode), func(t *testing.T) {
			tm, first, second := slowTeam(t, mode)
			out := startRun(tm, WithRunID("r1"))
			<-first.started
			if tm.CancelRun("other") {
				t.Fatal("cancelled an unknown run")
			}
			if !tm.CancelRun("r1") {
				t.Fatal("the running run was not found")
			}
			o := waitOutcome(t, out)
			if o.err == nil || o.resp.Status != models.RunStatusCancelled || o.resp.RunID != "r1" {
				t.Fatalf("%v %+v", o.err, o.resp)
			}
			if second.calls.Load() != 0 {
				t.Fatal("the next member ran after the cancel")
			}
			if tm.CancelRun("r1") {
				t.Fatal("a finished run can still be cancelled")
			}
		})
	}
}

func TestRunStopsWithItsContext(t *testing.T) {
	tm, first, _ := slowTeam(t, CoordinateMode)
	ctx, cancel := context.WithCancel(context.Background())
	out := startRun(tm, WithContext(ctx))
	<-first.started
	cancel()
	if o := waitOutcome(t, out); o.err == nil || o.resp.Status != models.RunStatusCancelled || o.resp.RunID == "" {
		t.Fatalf("%v %+v", o.err, o.resp)
	}
}

func TestRunAlreadyCancelledDoesNotStart(t *testing.T) {
	tm, first, _ := slowTeam(t, CoordinateMode)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if o := waitOutcome(t, startRun(tm, WithContext(ctx))); o.err == nil || o.resp.Status != models.RunStatusCancelled || first.calls.Load() != 0 {
		t.Fatalf("%v %+v", o.err, o.resp)
	}
}

func TestRunWithoutOptionsStillWorks(t *testing.T) {
	tm := NewTeam(TeamConfig{Context: context.Background(), Name: "t", Model: &memberModel{answer: "done"},
		Members: []*agent.Agent{namedAgent(t, agent.AgentConfig{Context: context.Background(), Name: "m"})}})
	resp, err := tm.Run("hi")
	if err != nil || resp.Status != models.RunStatusCompleted || resp.RunID == "" {
		t.Fatalf("%v %+v", err, resp)
	}
}
