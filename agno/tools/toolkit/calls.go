package toolkit

import (
	"encoding/json"
	"fmt"
	"sync"
)

// RunCalls runs the n tool calls of one model turn, run(i) for each, and
// returns their results in the order of the calls. With parallel the calls run
// at the same time, each in its own goroutine, so a call waiting on the network
// does not hold the others back; the tools must then be safe for concurrent
// use. Use SafeExecute in run so that a tool that panics fails only its call.
func RunCalls[T any](n int, parallel bool, run func(i int) T) []T {
	out := make([]T, n)
	if !parallel || n < 2 {
		for i := range n {
			out[i] = run(i)
		}
		return out
	}
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() { out[i] = run(i) })
	}
	wg.Wait()
	return out
}

// SafeExecute runs a tool method. A tool that panics returns the panic as an
// error, which goes back to the model as the answer of the call, instead of
// stopping the program.
func SafeExecute(t Tool, method string, input json.RawMessage) (result interface{}, err error) {
	defer func() {
		if r := recover(); r != nil {
			result, err = nil, fmt.Errorf("tool %s panicked: %v", method, r)
		}
	}()
	return t.Execute(method, input)
}
