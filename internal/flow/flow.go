// Package flow runs a lecture's stages as a Temporal workflow, so a run
// survives a restart of the server and retries the calls that fail.
package flow

import (
	"time"

	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"

	"github.com/collinvandyck/lectures/internal/llm"
)

const (
	TaskQueue     = "lectures"
	progressQuery = "progress"

	// Auto is the stage that runs every unfinished step in order.
	Auto = "auto"
)

// StepOrder lists the pipeline steps in the order an auto run performs them.
// Each is also the name of the stage that performs it.
var StepOrder = []string{"brief", "research", "outline", "draft", "review", "revise", "render"}

// StageStep maps a stage to the pipeline step it works on.
var StageStep = map[string]string{
	"brief": "brief", "research": "research", "outline": "outline", "draft": "draft",
	"redraft": "draft", "review": "review", "revise": "revise", "render": "render",
}

// Request is the input to the Lecture workflow.
type Request struct {
	Slug  string
	Stage string // Auto, or a key of StageStep
	// Chat is the scoping conversation the brief is written from.
	Chat    []llm.Message
	Section int    // redraft: the section to rewrite, 1-based
	Note    string // redraft
	Fresh   bool   // draft: discard the transcript first
	Cached  bool   // render: assemble only what is rendered
	// Workers is the number of speech requests sent at once.
	Workers int
}

// Progress is what the workflow answers the progress query with.
type Progress struct {
	Stage string
	Step  string // the pipeline step being worked on
	Done  int    // parts of the step finished, when it has parts
	Total int    // zero when the step has no parts
}

// WorkflowID returns the ID of the workflow that runs a lecture's stages. One
// ID per lecture means a lecture has at most one run at a time.
func WorkflowID(slug string) string { return "lecture-" + slug }

// Register adds the Lecture workflow and its activities to a worker.
func Register(w worker.Registry, a *Activities) {
	w.RegisterWorkflow(Lecture)
	w.RegisterActivity(a)
}

// writing returns a context for activities that call the text model. The
// retries span several hours, long enough to wait out a usage limit.
func writing(ctx workflow.Context) workflow.Context {
	return workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		StartToCloseTimeout: 45 * time.Minute,
		HeartbeatTimeout:    time.Minute,
		WaitForCancellation: true,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:    30 * time.Second,
			BackoffCoefficient: 2,
			MaximumInterval:    15 * time.Minute,
			MaximumAttempts:    30,
		},
	})
}

// speaking returns a context for activities that call the speech server. The
// retries span about half an hour, long enough for the server to restart.
func speaking(ctx workflow.Context) workflow.Context {
	return workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		StartToCloseTimeout: time.Hour,
		HeartbeatTimeout:    time.Minute,
		WaitForCancellation: true,
		RetryPolicy: &temporal.RetryPolicy{
			InitialInterval:    5 * time.Second,
			BackoffCoefficient: 2,
			MaximumInterval:    time.Minute,
			MaximumAttempts:    30,
		},
	})
}

// files returns a context for activities that only read and write the
// lecture's files.
func files(ctx workflow.Context) workflow.Context {
	return workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		StartToCloseTimeout: time.Minute,
		RetryPolicy:         &temporal.RetryPolicy{MaximumAttempts: 3},
	})
}

// Lecture runs one stage for a lecture, or with the Auto stage every step the
// lecture's files show is unfinished.
func Lecture(ctx workflow.Context, req Request) error {
	prog := &Progress{Stage: req.Stage, Step: StageStep[req.Stage]}
	if err := workflow.SetQueryHandler(ctx, progressQuery, func() (Progress, error) { return *prog, nil }); err != nil {
		return err
	}
	if req.Stage != Auto {
		return runStage(ctx, req, prog)
	}
	var a *Activities
	for _, id := range StepOrder {
		var done bool
		if err := workflow.ExecuteActivity(files(ctx), a.StepComplete, req.Slug, id).Get(ctx, &done); err != nil {
			return err
		}
		if done {
			continue
		}
		prog.Step, prog.Done, prog.Total = id, 0, 0
		step := Request{Slug: req.Slug, Stage: id, Chat: req.Chat, Workers: req.Workers}
		if err := runStage(ctx, step, prog); err != nil {
			return err
		}
	}
	return nil
}

func runStage(ctx workflow.Context, req Request, prog *Progress) error {
	var a *Activities
	switch req.Stage {
	case "brief":
		return workflow.ExecuteActivity(writing(ctx), a.Brief, req.Slug, req.Chat).Get(ctx, nil)
	case "research", "outline", "review":
		return workflow.ExecuteActivity(writing(ctx), a.Write, req.Slug, req.Stage).Get(ctx, nil)
	case "redraft":
		return workflow.ExecuteActivity(writing(ctx), a.Redraft, req.Slug, req.Section, req.Note).Get(ctx, nil)
	case "draft":
		return draft(ctx, req, prog)
	case "revise":
		return revise(ctx, req, prog)
	case "render":
		return render(ctx, req, prog)
	}
	return temporal.NewNonRetryableApplicationError("unknown stage "+req.Stage, "invalid", nil)
}

func draft(ctx workflow.Context, req Request, prog *Progress) error {
	var a *Activities
	var plan Sections
	if err := workflow.ExecuteActivity(files(ctx), a.DraftPlan, req.Slug, req.Fresh).Get(ctx, &plan); err != nil {
		return err
	}
	prog.Total = plan.Total
	for i := plan.Done; i < plan.Total; i++ {
		prog.Done = i
		if err := workflow.ExecuteActivity(writing(ctx), a.DraftSection, req.Slug, i).Get(ctx, nil); err != nil {
			return err
		}
	}
	prog.Done = plan.Total
	return nil
}

func revise(ctx workflow.Context, req Request, prog *Progress) error {
	var a *Activities
	var plan Sections
	if err := workflow.ExecuteActivity(files(ctx), a.RevisePlan, req.Slug).Get(ctx, &plan); err != nil {
		return err
	}
	prog.Total = plan.Total
	notes := make([]string, plan.Total)
	for i := range plan.Total {
		prog.Done = i
		if err := workflow.ExecuteActivity(writing(ctx), a.ReviseSection, req.Slug, i).Get(ctx, &notes[i]); err != nil {
			return err
		}
	}
	prog.Done = plan.Total
	return workflow.ExecuteActivity(files(ctx), a.WriteRevision, req.Slug, notes).Get(ctx, nil)
}

// render speaks each chunk that is not rendered yet as its own activity, at
// most req.Workers at a time, and then assembles the audio files.
func render(ctx workflow.Context, req Request, prog *Progress) error {
	var a *Activities
	if !req.Cached {
		var plan Chunks
		if err := workflow.ExecuteActivity(files(ctx), a.RenderPlan, req.Slug).Get(ctx, &plan); err != nil {
			return err
		}
		prog.Total, prog.Done = plan.Total, plan.Total-len(plan.Todo)
		var failed error
		next, pending := 0, 0
		sel := workflow.NewSelector(ctx)
		for pending > 0 || (failed == nil && next < len(plan.Todo)) {
			for failed == nil && next < len(plan.Todo) && pending < max(req.Workers, 1) {
				f := workflow.ExecuteActivity(speaking(ctx), a.SpeakChunk, req.Slug, plan.Todo[next], plan.Total)
				next++
				pending++
				sel.AddFuture(f, func(f workflow.Future) {
					pending--
					if err := f.Get(ctx, nil); err != nil {
						if failed == nil {
							failed = err
						}
						return
					}
					prog.Done++
				})
			}
			sel.Select(ctx)
		}
		if failed != nil {
			return failed
		}
	}
	return workflow.ExecuteActivity(speaking(ctx), a.Assemble, req.Slug, req.Cached).Get(ctx, nil)
}
