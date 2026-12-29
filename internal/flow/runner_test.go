package flow_test

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/worker"

	"github.com/collinvandyck/lectures/internal/flow"
	"github.com/collinvandyck/lectures/internal/lecture"
)

// blockingSpeaker fails its first call, then holds every later call until
// release is closed or the call is cancelled.
type blockingSpeaker struct {
	fakeSpeaker
	release chan struct{}
}

func (b *blockingSpeaker) Speak(ctx context.Context, text string) ([]byte, error) {
	pcm, err := b.fakeSpeaker.Speak(ctx, text)
	if err != nil {
		return nil, err
	}
	select {
	case <-b.release:
		return pcm, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Tests Runner against a real Temporal dev server: one run per lecture, the
// retry shown while a failed speech request waits to be sent again, the
// finished job, and stopping a run. It downloads the Temporal CLI, so it runs
// only when LECTURES_TEMPORAL_TEST is set.
func TestRunnerAgainstDevServer(t *testing.T) {
	if os.Getenv("LECTURES_TEMPORAL_TEST") == "" {
		t.Skip("set LECTURES_TEMPORAL_TEST=1 to run against a Temporal dev server")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	srv, err := testsuite.StartDevServer(ctx, testsuite.DevServerOptions{Stdout: io.Discard, Stderr: io.Discard})
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Stop()
	tc := srv.Client()
	defer tc.Close()

	data := t.TempDir()
	dir := lecture.Dir(filepath.Join(data, slug))
	if err := dir.Write(lecture.TranscriptFile, transcript); err != nil {
		t.Fatal(err)
	}
	sp := &blockingSpeaker{release: make(chan struct{})}
	sp.fail, sp.err = map[int]bool{1: true}, errors.New("connection refused")
	w := worker.New(tc, flow.TaskQueue, worker.Options{})
	flow.Register(w, &flow.Activities{DataDir: data, Model: &fakeModel{}, Speaker: sp, MaxChars: 1500})
	if err := w.Start(); err != nil {
		t.Fatal(err)
	}
	defer w.Stop()

	r := &flow.Runner{Client: tc}
	created := time.Now()
	if job, err := r.Job(ctx, slug, created); err != nil || job != nil {
		t.Fatalf("job before any run = %+v, %v", job, err)
	}
	req := flow.Request{Slug: slug, Stage: "render", Workers: 1}
	if err := r.Start(ctx, req); err != nil {
		t.Fatal(err)
	}
	if err := r.Start(ctx, req); !errors.Is(err, flow.ErrRunning) {
		t.Fatalf("second start: %v, want ErrRunning", err)
	}

	// wait polls the job until ok accepts it.
	wait := func(what string, ok func(*flow.Job) bool) *flow.Job {
		t.Helper()
		for {
			job, err := r.Job(ctx, slug, created)
			if err != nil {
				t.Fatalf("waiting for %s: %v", what, err)
			}
			if job != nil && ok(job) {
				return job
			}
			select {
			case <-ctx.Done():
				t.Fatalf("timed out waiting for %s; job = %+v", what, job)
			case <-time.After(100 * time.Millisecond):
			}
		}
	}
	job := wait("the retry", func(j *flow.Job) bool { return j.Attempt > 1 })
	if job.Status != "running" || job.Step != "render" || job.Total != 5 || job.RetryError != "connection refused" {
		t.Errorf("job while retrying = %+v", job)
	}
	close(sp.release)
	job = wait("the end of the run", func(j *flow.Job) bool { return j.Status != "running" })
	if job.Status != "done" || job.Done != 5 || job.Ended == nil || job.Attempt != 0 {
		t.Errorf("finished job = %+v", job)
	}
	if _, err := os.Stat(dir.Path("audio/lecture.wav")); err != nil {
		t.Error(err)
	}
	if job, _ := r.Job(ctx, slug, time.Now()); job != nil {
		t.Errorf("a run from before the lecture was created is reported: %+v", job)
	}

	// A second run is held by the speaker until it is stopped.
	if err := os.RemoveAll(dir.Path("audio")); err != nil {
		t.Fatal(err)
	}
	sp.release = make(chan struct{})
	if err := r.Start(ctx, req); err != nil {
		t.Fatal(err)
	}
	wait("the second run", func(j *flow.Job) bool { return j.Status == "running" })
	if err := r.Stop(ctx, slug); err != nil {
		t.Fatal(err)
	}
	if job, err := r.Job(ctx, slug, created); err != nil || job.Status != "cancelled" {
		t.Errorf("job after stop = %+v, %v", job, err)
	}
}
