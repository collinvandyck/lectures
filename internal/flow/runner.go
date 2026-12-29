package flow

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	enumspb "go.temporal.io/api/enums/v1"
	"go.temporal.io/api/serviceerror"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/contrib/envconfig"
	"go.temporal.io/sdk/log"
	"go.temporal.io/sdk/temporal"
)

// ErrRunning is returned by Start when the lecture already has a run in progress.
var ErrRunning = errors.New("this lecture already has a stage running")

// Job describes a lecture's latest run.
type Job struct {
	Stage  string `json:"stage"`
	Step   string `json:"step"`   // the pipeline step being worked on
	Done   int    `json:"done"`   // parts of the step finished, when it has parts
	Total  int    `json:"total"`  // zero when the step has no parts
	Status string `json:"status"` // running, done, failed, cancelled
	Error  string `json:"error,omitempty"`
	// Attempt is above 1 while a call that failed is being tried again, and
	// RetryError is why the attempt before it failed.
	Attempt    int        `json:"attempt,omitempty"`
	RetryError string     `json:"retry_error,omitempty"`
	Started    time.Time  `json:"started"`
	Ended      *time.Time `json:"ended,omitempty"`
}

// HostPort returns the address Dial connects to.
func HostPort() (string, error) {
	opts, err := envconfig.LoadDefaultClientOptions()
	if err != nil {
		return "", err
	}
	if opts.HostPort == "" {
		return client.DefaultHostPort, nil
	}
	return opts.HostPort, nil
}

// Dial connects to the Temporal server named by the TEMPORAL_* environment
// variables, such as TEMPORAL_ADDRESS, TEMPORAL_NAMESPACE, and the
// TEMPORAL_TLS_* certificate paths. With none set it connects to
// 127.0.0.1:7233, where "temporal server start-dev" listens.
func Dial() (client.Client, error) {
	opts, err := envconfig.LoadDefaultClientOptions()
	if err != nil {
		return nil, err
	}
	opts.Logger = log.NewStructuredLogger(slog.Default())
	return client.Dial(opts)
}

// Runner starts, stops, and reports on Lecture workflows.
type Runner struct {
	Client client.Client

	mu     sync.Mutex
	closed map[string]closedJob // by slug
}

// closedJob is a finished run's job, which cannot change any more.
type closedJob struct {
	runID string
	job   Job
}

// Start begins a run for the request's lecture. It returns ErrRunning if the
// lecture has one in progress.
func (r *Runner) Start(ctx context.Context, req Request) error {
	_, err := r.Client.ExecuteWorkflow(ctx, client.StartWorkflowOptions{
		ID:                                       WorkflowID(req.Slug),
		TaskQueue:                                TaskQueue,
		WorkflowExecutionErrorWhenAlreadyStarted: true,
	}, Lecture, req)
	var started *serviceerror.WorkflowExecutionAlreadyStarted
	if errors.As(err, &started) {
		return ErrRunning
	}
	return err
}

// Cancel asks the lecture's run to stop. It is not an error if there is none.
func (r *Runner) Cancel(ctx context.Context, slug string) error {
	err := r.Client.CancelWorkflow(ctx, WorkflowID(slug), "")
	var notFound *serviceerror.NotFound
	if errors.As(err, &notFound) {
		return nil
	}
	return err
}

// Stop cancels the lecture's run and waits until it has ended, so that nothing
// is still writing to the lecture's files. A run that has not ended after 30
// seconds is terminated.
func (r *Runner) Stop(ctx context.Context, slug string) error {
	if err := r.Cancel(ctx, slug); err != nil {
		return err
	}
	wait, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	r.Client.GetWorkflow(wait, WorkflowID(slug), "").Get(wait, nil)
	if wait.Err() == nil || ctx.Err() != nil {
		return ctx.Err()
	}
	err := r.Client.TerminateWorkflow(ctx, WorkflowID(slug), "", "the lecture was deleted")
	var notFound *serviceerror.NotFound
	if errors.As(err, &notFound) {
		return nil
	}
	return err
}

// Job returns the lecture's latest run, or nil if it has none that started
// after since.
func (r *Runner) Job(ctx context.Context, slug string, since time.Time) (*Job, error) {
	id := WorkflowID(slug)
	desc, err := r.Client.DescribeWorkflow(ctx, id, "")
	var notFound *serviceerror.NotFound
	if errors.As(err, &notFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	runID := desc.WorkflowExecution.RunID
	job := Job{Started: desc.WorkflowStartTime}
	if job.Started.Before(since) {
		return nil, nil
	}
	running := desc.Status == enumspb.WORKFLOW_EXECUTION_STATUS_RUNNING
	if !running {
		r.mu.Lock()
		c, ok := r.closed[slug]
		r.mu.Unlock()
		if ok && c.runID == runID {
			job = c.job
			return &job, nil
		}
	}

	// The query is answered by a worker. If none answers, the job is reported
	// without its stage and progress.
	var prog Progress
	val, queryErr := r.Client.QueryWorkflow(ctx, id, runID, progressQuery)
	if queryErr == nil {
		queryErr = val.Get(&prog)
	}
	job.Stage, job.Step, job.Done, job.Total = prog.Stage, prog.Step, prog.Done, prog.Total

	if running {
		job.Status = "running"
		for _, pa := range desc.RawResponse.GetPendingActivities() {
			if n := int(pa.GetAttempt()); n > job.Attempt && pa.GetLastFailure() != nil {
				job.Attempt, job.RetryError = n, pa.GetLastFailure().GetMessage()
			}
		}
		return &job, nil
	}
	job.Ended = desc.WorkflowCloseTime
	switch desc.Status {
	case enumspb.WORKFLOW_EXECUTION_STATUS_COMPLETED:
		job.Status = "done"
	case enumspb.WORKFLOW_EXECUTION_STATUS_CANCELED, enumspb.WORKFLOW_EXECUTION_STATUS_TERMINATED:
		job.Status = "cancelled"
	default:
		job.Status = "failed"
		job.Error = Message(r.Client.GetWorkflow(ctx, id, runID).Get(ctx, nil))
	}
	if queryErr == nil {
		r.mu.Lock()
		if r.closed == nil {
			r.closed = map[string]closedJob{}
		}
		r.closed[slug] = closedJob{runID: runID, job: job}
		r.mu.Unlock()
	}
	return &job, nil
}

// Message returns the message of the failure that ended a workflow, without
// the workflow and activity names Temporal wraps around it.
func Message(err error) string {
	if err == nil {
		return ""
	}
	var app *temporal.ApplicationError
	if errors.As(err, &app) {
		return app.Message()
	}
	var timeout *temporal.TimeoutError
	if errors.As(err, &timeout) {
		return timeout.Error()
	}
	return err.Error()
}
