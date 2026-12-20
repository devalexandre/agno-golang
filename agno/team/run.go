package team

import (
	"context"
	"sync"

	"github.com/devalexandre/agno-golang/agno/models"
)

// RunOption configures a team run; see RunWithOptions.
type RunOption func(*RunOptions)

// RunOptions are the options of a team run.
type RunOptions struct {
	// RunID names the run, so Team.CancelRun can stop it. Generated when empty.
	RunID string
	// Context stops the run when it is done.
	Context context.Context

	sink    func([]byte) error
	observe func(TeamMember, models.RunResponse)
	started func(TeamMember, string)
}

// WithRunID sets the run ID, so the caller can stop the run with Team.CancelRun.
func WithRunID(runID string) RunOption {
	return func(o *RunOptions) { o.RunID = runID }
}

// WithContext stops the run when ctx is done. The run keeps the values of the
// team's own context; only the cancellation of ctx is used.
func WithContext(ctx context.Context) RunOption {
	return func(o *RunOptions) { o.Context = ctx }
}

// teamRuns are the runs of a team that can be cancelled.
type teamRuns struct {
	mu     sync.Mutex
	active map[string]*activeTeamRun
}

type activeTeamRun struct{ cancel context.CancelCauseFunc }

type runIDKey struct{}

// trackRun registers the run and returns its context, which is cancelled by
// CancelRun or with parent, and a function that ends the run.
func (t *Team) trackRun(runID string, parent context.Context) (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(t.baseContext())
	stop := func() bool { return false }
	if parent != nil {
		// AfterFunc runs in its own goroutine: a parent already done must stop
		// the run before it starts.
		if parent.Err() != nil {
			cancel(context.Cause(parent))
		}
		stop = context.AfterFunc(parent, func() { cancel(context.Cause(parent)) })
	}
	run := &activeTeamRun{cancel: cancel}
	t.runs.mu.Lock()
	if t.runs.active == nil {
		t.runs.active = map[string]*activeTeamRun{}
	}
	t.runs.active[runID] = run
	t.runs.mu.Unlock()
	return context.WithValue(ctx, runIDKey{}, runID), func() {
		stop()
		cancel(nil)
		t.runs.mu.Lock()
		// Another run may have registered the same ID meanwhile.
		if t.runs.active[runID] == run {
			delete(t.runs.active, runID)
		}
		t.runs.mu.Unlock()
	}
}

// CancelRun stops a running team run, with the members it is running. It
// returns false when no run with this ID is running. A paused run is not
// running: it is not affected.
func (t *Team) CancelRun(runID string) bool {
	t.runs.mu.Lock()
	run, ok := t.runs.active[runID]
	delete(t.runs.active, runID)
	t.runs.mu.Unlock()
	if ok {
		run.cancel(context.Canceled)
	}
	return ok
}

func runIDOf(ctx context.Context) string {
	id, _ := ctx.Value(runIDKey{}).(string)
	return id
}

// contextRunner is a member that can stop with the team run.
type contextRunner interface {
	RunContext(ctx context.Context, prompt string) (models.RunResponse, error)
}

// runMember runs a member within the team run. A member that cannot take the
// context is not started once the run was cancelled.
func (t *Team) runMember(ctx context.Context, m TeamMember, prompt string) (models.RunResponse, error) {
	if err := ctx.Err(); err != nil {
		return models.RunResponse{Status: models.RunStatusCancelled}, context.Cause(ctx)
	}
	if r, ok := m.(contextRunner); ok {
		return r.RunContext(ctx, prompt)
	}
	return m.Run(prompt)
}
