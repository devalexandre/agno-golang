package v2

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func step(opts ...StepOption) *Step {
	s, err := NewStep(opts...)
	if err != nil {
		panic(err)
	}
	return s
}

func ok(content string) ExecutorFunc {
	return func(*StepInput) (*StepOutput, error) { return &StepOutput{Content: content}, nil }
}

func fails(msg string) ExecutorFunc {
	return func(*StepInput) (*StepOutput, error) { return nil, errors.New(msg) }
}

func TestParallelReportsAFailedStep(t *testing.T) {
	p := NewParallel(WithParallelName("checks"), WithParallelSteps(ok("a"), fails("boom")))
	_, err := p.Execute(context.Background(), &StepInput{Message: "x"})
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("err = %v, want the step's error", err)
	}
}

func TestParallelContinueOnErrorKeepsTheOthers(t *testing.T) {
	p := NewParallel(WithParallelSteps(ok("a"), fails("boom")), WithContinueOnError(true))
	out, err := p.Execute(context.Background(), &StepInput{Message: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Metadata["success_count"] != 1 || out.Metadata["failure_count"] != 1 {
		t.Fatalf("metadata %v", out.Metadata)
	}
}

func TestParallelStepThatPanicsFailsAlone(t *testing.T) {
	p := NewParallel(WithParallelSteps(ok("a"), ExecutorFunc(func(*StepInput) (*StepOutput, error) { panic("bad") })))
	_, err := p.Execute(context.Background(), &StepInput{Message: "x"})
	if err == nil || !strings.Contains(err.Error(), "panic: bad") {
		t.Fatalf("err = %v", err)
	}
}

func TestParallelRaceReturnsTheFirstAnswer(t *testing.T) {
	slow := step(WithName("slow"), WithExecutor(func(in *StepInput) (*StepOutput, error) {
		time.Sleep(2 * time.Second)
		return &StepOutput{Content: "slow"}, nil
	}))
	start := time.Now()
	out, err := ParallelRace(fails("down"), slow, step(WithName("fast"), WithExecutor(ok("fast")))).
		Execute(context.Background(), &StepInput{Message: "x"})
	if err != nil {
		t.Fatal(err)
	}
	if out.Content != "fast" || out.Metadata["winner"] != "fast" {
		t.Fatalf("content %v, metadata %v", out.Content, out.Metadata)
	}
	if took := time.Since(start); took > time.Second {
		t.Fatalf("the race waited for the slow step: %s", took)
	}
}

func TestParallelRaceFailsWhenEveryStepFails(t *testing.T) {
	_, err := ParallelRace(fails("a down"), fails("b down")).Execute(context.Background(), &StepInput{Message: "x"})
	if err == nil || !strings.Contains(err.Error(), "a down") || !strings.Contains(err.Error(), "b down") {
		t.Fatalf("err = %v", err)
	}
}

func TestParallelFailFastStopsTheOthers(t *testing.T) {
	var finished atomic.Int32
	slow := step(WithName("slow"), WithExecutor(func(in *StepInput) (*StepOutput, error) {
		time.Sleep(500 * time.Millisecond)
		finished.Add(1)
		return &StepOutput{Content: "slow"}, nil
	}))
	start := time.Now()
	_, err := NewParallel(WithParallelSteps(fails("boom"), slow), WithFailFast(true)).
		Execute(context.Background(), &StepInput{Message: "x"})
	if err == nil {
		t.Fatal("want the error")
	}
	if took := time.Since(start); took > 300*time.Millisecond {
		t.Fatalf("fail-fast waited for the slow step: %s", took)
	}
}

func TestParallelTimeoutReturns(t *testing.T) {
	stuck := ExecutorFunc(func(*StepInput) (*StepOutput, error) { time.Sleep(3 * time.Second); return nil, nil })
	start := time.Now()
	_, err := NewParallel(WithParallelSteps(stuck), WithParallelTimeout(1)).
		Execute(context.Background(), &StepInput{Message: "x"})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v", err)
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("the timeout did not end the wait: %s", took)
	}
}

func TestParallelZeroMaxConcurrencyMeansNoCap(t *testing.T) {
	done := make(chan error, 1)
	go func() {
		_, err := NewParallel(WithParallelSteps(ok("a"), ok("b")), WithMaxConcurrency(0)).
			Execute(context.Background(), &StepInput{Message: "x"})
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("MaxConcurrency 0 blocked the run")
	}
}
