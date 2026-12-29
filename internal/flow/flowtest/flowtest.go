// Package flowtest runs Lecture workflows in the Temporal SDK's test
// environment, so tests need no Temporal server.
package flowtest

import (
	"context"
	"sync"
	"time"

	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/testsuite"

	"github.com/collinvandyck/lectures/internal/flow"
)

// Runner starts each run in a test environment of its own, with the real
// activities. The time between an activity's retries is skipped.
type Runner struct {
	Activities *flow.Activities

	mu   sync.Mutex
	runs map[string]*run // by slug
}

type run struct {
	env      *testsuite.TestWorkflowEnvironment
	req      flow.Request
	started  time.Time
	finished chan struct{}
}

func (r *Runner) latest(slug string) *run {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.runs[slug]
}

// Start begins a run for the request's lecture. It returns flow.ErrRunning if
// the lecture has one in progress.
func (r *Runner) Start(_ context.Context, req flow.Request) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if cur := r.runs[req.Slug]; cur != nil {
		select {
		case <-cur.finished:
		default:
			return flow.ErrRunning
		}
	}
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.SetTestTimeout(time.Minute)
	flow.Register(env, r.Activities)
	cur := &run{env: env, req: req, started: time.Now(), finished: make(chan struct{})}
	if r.runs == nil {
		r.runs = map[string]*run{}
	}
	r.runs[req.Slug] = cur
	go func() {
		defer close(cur.finished)
		env.ExecuteWorkflow(flow.Lecture, req)
	}()
	return nil
}

// Cancel asks the lecture's run to stop.
func (r *Runner) Cancel(_ context.Context, slug string) error {
	if cur := r.latest(slug); cur != nil {
		cur.env.CancelWorkflow()
	}
	return nil
}

// Stop cancels the lecture's run and waits until it has ended.
func (r *Runner) Stop(ctx context.Context, slug string) error {
	cur := r.latest(slug)
	if cur == nil {
		return nil
	}
	cur.env.CancelWorkflow()
	select {
	case <-cur.finished:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Job returns the lecture's latest run, or nil if it has none that started
// after since. A run in progress reports its stage but not its step.
func (r *Runner) Job(_ context.Context, slug string, since time.Time) (*flow.Job, error) {
	cur := r.latest(slug)
	if cur == nil || cur.started.Before(since) {
		return nil, nil
	}
	job := &flow.Job{Stage: cur.req.Stage, Status: "running", Started: cur.started}
	select {
	case <-cur.finished:
	default:
		return job, nil
	}
	if val, err := cur.env.QueryWorkflow("progress"); err == nil {
		var prog flow.Progress
		if val.Get(&prog) == nil {
			job.Step, job.Done, job.Total = prog.Step, prog.Done, prog.Total
		}
	}
	err := cur.env.GetWorkflowError()
	switch {
	case err == nil:
		job.Status = "done"
	case temporal.IsCanceledError(err):
		job.Status = "cancelled"
	default:
		job.Status, job.Error = "failed", flow.Message(err)
	}
	return job, nil
}
