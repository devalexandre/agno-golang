package eval

import (
	"context"
	"fmt"
)

// DefaultSuiteMaxErrorRate is the share of cases a suite profile lets fail,
// after one retry, before the run fails with ExitError. Local models time
// out and return broken JSON now and then; one bad case should not throw
// away a nightly run.
const DefaultSuiteMaxErrorRate = 0.1

// retryOnce runs f, and once more if it fails and ctx is still live.
func retryOnce(ctx context.Context, f func() error) error {
	err := f()
	if err == nil || ctx.Err() != nil {
		return err
	}
	return f()
}

// errorBudget counts the cases that failed and says when there are too many.
type errorBudget struct {
	eval   string
	rate   float64
	total  int
	failed int
	first  error
}

// fail records a failed case. It returns an error once the failures exceed
// rate × total, so a hopeless run stops early. A rate of 0 stops at the
// first failure.
func (b *errorBudget) fail(err error) error {
	b.failed++
	if b.first == nil {
		b.first = err
	}
	if float64(b.failed) > b.rate*float64(b.total)+epsilon {
		return fmt.Errorf("eval: %s: %d of %d cases failed after a retry (max error rate %.0f%%); first: %w",
			b.eval, b.failed, b.total, b.rate*100, b.first)
	}
	return nil
}
