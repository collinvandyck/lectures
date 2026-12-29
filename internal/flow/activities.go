package flow

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/temporal"

	"github.com/collinvandyck/lectures/internal/audio"
	"github.com/collinvandyck/lectures/internal/lecture"
	"github.com/collinvandyck/lectures/internal/llm"
	"github.com/collinvandyck/lectures/internal/models"
)

// Activities are the steps of the Lecture workflow. Each one works on the
// files in the lecture's directory under DataDir.
type Activities struct {
	DataDir string
	// Model does every text stage, unless Models is set.
	Model llm.Model
	// Models returns the model for each role for one lecture.
	Models   func(slug string) (models.Set, error)
	Speaker  audio.Speaker
	MaxChars int
	Joiner   string
	FFmpeg   audio.FFmpeg
	Log      io.Writer
	// Complete reports whether the lecture's files show a pipeline step is finished.
	Complete func(slug, step string) bool
}

// Sections says how far a stage that works section by section has got.
type Sections struct {
	Done  int
	Total int
}

// Chunks lists the speech requests a render has left to make.
type Chunks struct {
	Todo  []int // indexes of the chunks that are not rendered
	Total int
}

// outside marks an error from the text model or the speech server. Those are
// the only errors worth retrying. Any other error comes from the lecture's
// files and stays until someone changes them.
type outside struct{ error }

func (o outside) Unwrap() error { return o.error }

type model struct{ llm.Model }

func (m model) Generate(ctx context.Context, p llm.Prompt) (llm.Reply, error) {
	reply, err := m.Model.Generate(ctx, p)
	if err != nil {
		err = outside{err}
	}
	return reply, err
}

type speaker struct{ audio.Speaker }

func (s speaker) Speak(ctx context.Context, text string) ([]byte, error) {
	pcm, err := s.Speaker.Speak(ctx, text)
	if err != nil {
		err = outside{err}
	}
	return pcm, err
}

// result turns a stage's error into one Temporal retries only when the text
// model or the speech server failed and could succeed on another attempt.
func result(ctx context.Context, err error) error {
	if err == nil || ctx.Err() != nil {
		return err
	}
	if errors.As(err, new(outside)) && !errors.Is(err, audio.ErrRejected) {
		return err
	}
	return temporal.NewNonRetryableApplicationError(err.Error(), "invalid", err)
}

// heartbeat tells Temporal the activity is alive until the returned function
// is called. A heartbeat is also how the activity learns it was cancelled.
func heartbeat(ctx context.Context) (stop func()) {
	done := make(chan struct{})
	go func() {
		t := time.NewTicker(10 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-t.C:
				activity.RecordHeartbeat(ctx)
			}
		}
	}()
	return func() { close(done) }
}

func (a *Activities) dir(slug string) lecture.Dir {
	return lecture.Dir(filepath.Join(a.DataDir, slug))
}

func (a *Activities) log() io.Writer {
	if a.Log != nil {
		return a.Log
	}
	return io.Discard
}

// broken is the model used when a lecture's models cannot be built. Its
// error is not retried, because it stays until the settings change.
type broken struct{ err error }

func (b broken) Generate(context.Context, llm.Prompt) (llm.Reply, error) {
	return llm.Reply{}, b.err
}

func (a *Activities) pipeline(slug string) lecture.Pipeline {
	p := lecture.Pipeline{Model: model{a.Model}, Dir: a.dir(slug), Log: a.log()}
	if a.Models != nil {
		set, err := a.Models(slug)
		if err != nil {
			p.Model = broken{err}
			return p
		}
		p.Model, p.Researcher, p.Reviewer = model{set.Write}, model{set.Research}, model{set.Review}
	}
	return p
}

func (a *Activities) renderer(slug string) audio.Renderer {
	return audio.Renderer{Speaker: speaker{a.Speaker}, CacheDir: a.dir(slug).Path("audio/chunks"), Log: a.log()}
}

// chunks returns the speech requests for the lecture's transcript as it is now.
func (a *Activities) chunks(slug string) (lecture.Doc, []audio.Chunk, error) {
	text, err := a.dir(slug).Read(lecture.TranscriptFile)
	if err != nil {
		return lecture.Doc{}, nil, err
	}
	doc := lecture.ParseDoc(text)
	if doc.WordCount() == 0 {
		return doc, nil, fmt.Errorf("the transcript has no spoken text")
	}
	return doc, audio.Chunks(doc, a.MaxChars, a.Joiner), nil
}

// StepComplete reports whether the lecture's files show the step is finished.
func (a *Activities) StepComplete(ctx context.Context, slug, step string) (bool, error) {
	return a.Complete(slug, step), nil
}

// Brief writes brief.md from a scoping conversation.
func (a *Activities) Brief(ctx context.Context, slug string, chat []llm.Message) error {
	defer heartbeat(ctx)()
	return result(ctx, a.pipeline(slug).WriteBrief(ctx, chat))
}

// Write runs the research, outline, or review stage.
func (a *Activities) Write(ctx context.Context, slug, stage string) error {
	defer heartbeat(ctx)()
	p := a.pipeline(slug)
	switch stage {
	case "research":
		return result(ctx, p.Research(ctx))
	case "outline":
		return result(ctx, p.Outline(ctx))
	case "review":
		return result(ctx, p.Review(ctx))
	}
	return result(ctx, fmt.Errorf("unknown stage %q", stage))
}

// Redraft rewrites section n (1-based) of the transcript, following note.
func (a *Activities) Redraft(ctx context.Context, slug string, n int, note string) error {
	defer heartbeat(ctx)()
	return result(ctx, a.pipeline(slug).Redraft(ctx, n, note))
}

// DraftPlan returns how many sections the transcript has and how many the
// outline calls for. With fresh it discards the transcript first.
func (a *Activities) DraftPlan(ctx context.Context, slug string, fresh bool) (Sections, error) {
	if fresh {
		if err := os.Remove(a.dir(slug).Path(lecture.TranscriptFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return Sections{}, result(ctx, err)
		}
	}
	done, total, err := a.pipeline(slug).DraftProgress()
	return Sections{Done: done, Total: total}, result(ctx, err)
}

// DraftSection writes outline section i (0-based) to the end of the transcript.
func (a *Activities) DraftSection(ctx context.Context, slug string, i int) error {
	defer heartbeat(ctx)()
	return result(ctx, a.pipeline(slug).DraftSection(ctx, i))
}

// RevisePlan returns how many sections the transcript has to revise.
func (a *Activities) RevisePlan(ctx context.Context, slug string) (Sections, error) {
	n, err := a.pipeline(slug).TranscriptSections()
	return Sections{Total: n}, result(ctx, err)
}

// ReviseSection applies the editor's report to section i (0-based) and returns
// the line for revision.md that says what changed.
func (a *Activities) ReviseSection(ctx context.Context, slug string, i int) (string, error) {
	defer heartbeat(ctx)()
	note, err := a.pipeline(slug).ReviseSection(ctx, i)
	return note, result(ctx, err)
}

// WriteRevision writes revision.md from the lines ReviseSection returned.
func (a *Activities) WriteRevision(ctx context.Context, slug string, notes []string) error {
	return result(ctx, a.pipeline(slug).WriteRevision(notes))
}

// RenderPlan returns which of the transcript's chunks are not rendered yet.
func (a *Activities) RenderPlan(ctx context.Context, slug string) (Chunks, error) {
	_, chunks, err := a.chunks(slug)
	if err != nil {
		return Chunks{}, result(ctx, err)
	}
	return Chunks{Todo: a.renderer(slug).Missing(chunks), Total: len(chunks)}, nil
}

// SpeakChunk renders chunk i of total. It does nothing if the transcript no
// longer splits into total chunks, which means it was edited after the plan
// was made. Assemble renders whatever is missing then.
func (a *Activities) SpeakChunk(ctx context.Context, slug string, i, total int) error {
	defer heartbeat(ctx)()
	_, chunks, err := a.chunks(slug)
	if err != nil {
		return result(ctx, err)
	}
	if len(chunks) != total {
		return nil
	}
	return result(ctx, a.renderer(slug).Speak(ctx, chunks[i].Text))
}

// Assemble writes the lecture's audio files from the rendered chunks, after
// rendering any that are missing. With cachedOnly it renders nothing and
// assembles the leading chunks that are already rendered.
func (a *Activities) Assemble(ctx context.Context, slug string, cachedOnly bool) error {
	defer heartbeat(ctx)()
	doc, _, err := a.chunks(slug)
	if err != nil {
		return result(ctx, err)
	}
	_, err = audio.Production{
		Dir: a.dir(slug).Path("audio"), Speaker: speaker{a.Speaker}, Workers: 1,
		MaxChars: a.MaxChars, Joiner: a.Joiner, Log: a.log(), FFmpeg: a.FFmpeg,
	}.Run(ctx, doc, cachedOnly)
	return result(ctx, err)
}
