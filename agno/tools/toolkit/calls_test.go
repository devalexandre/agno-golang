package toolkit

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestRunCallsKeepsTheOrderAndRunsAtOnce(t *testing.T) {
	var started atomic.Int32
	all := make(chan struct{})
	got := RunCalls(3, true, func(i int) int {
		if started.Add(1) == 3 {
			close(all)
		}
		select {
		case <-all:
		case <-time.After(3 * time.Second):
			t.Error("the calls ran one at a time")
		}
		time.Sleep(time.Duration(3-i) * 10 * time.Millisecond) // the last ends first
		return i * 10
	})
	if len(got) != 3 || got[0] != 0 || got[1] != 10 || got[2] != 20 {
		t.Fatalf("got %v", got)
	}
}

func TestRunCallsInSequence(t *testing.T) {
	var order []int
	RunCalls(3, false, func(i int) struct{} {
		order = append(order, i) // no lock: one at a time
		return struct{}{}
	})
	if len(order) != 3 || order[0] != 0 || order[2] != 2 {
		t.Fatalf("order %v", order)
	}
}

type crashParams struct {
	Now bool `json:"now"`
}

func TestSafeExecuteTurnsAPanicIntoAnError(t *testing.T) {
	tk := NewToolkit()
	tk.Name = "crash"
	tk.Register("boom", "panics", &tk, func(context.Context, crashParams) (string, error) { panic("kaboom") }, crashParams{})
	var method string
	for m := range tk.GetMethods() {
		method = m
	}
	_, err := SafeExecute(&tk, method, []byte(`{"now":true}`))
	if err == nil || !strings.Contains(err.Error(), "kaboom") {
		t.Fatalf("err = %v", err)
	}
}

type searchParams struct {
	Query string `json:"query"`
}

// Two identical calls at the same time run the tool once when the cache is on.
func TestIdenticalCachedCallsInFlightRunOnce(t *testing.T) {
	var runs atomic.Int32
	release := make(chan struct{})
	tk := NewToolkit()
	tk.Name = "web"
	tk.Cache = CacheConfig{Enabled: true, TTL: time.Minute}
	tk.Register("search", "searches", &tk, func(_ context.Context, p searchParams) (string, error) {
		runs.Add(1)
		<-release
		return "results for " + p.Query, nil
	}, searchParams{})
	var method string
	for m := range tk.GetMethods() {
		method = m
	}
	go func() {
		time.Sleep(50 * time.Millisecond) // both calls are in flight
		close(release)
	}()
	got := RunCalls(2, true, func(int) string {
		r, err := tk.Execute(method, []byte(`{"query":"go"}`))
		if err != nil {
			t.Error(err)
		}
		return r.(string)
	})
	if runs.Load() != 1 || got[0] != "results for go" || got[1] != got[0] {
		t.Fatalf("runs %d, got %v", runs.Load(), got)
	}
}
