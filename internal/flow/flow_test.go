package flow_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"go.temporal.io/sdk/testsuite"

	"github.com/collinvandyck/lectures/internal/audio"
	"github.com/collinvandyck/lectures/internal/flow"
	"github.com/collinvandyck/lectures/internal/lecture"
	"github.com/collinvandyck/lectures/internal/llm"
)

// fakeModel answers with "reply N", and fails the calls whose number is in fail.
type fakeModel struct {
	mu    sync.Mutex
	calls int
	fail  map[int]bool
}

func (f *fakeModel) Generate(context.Context, llm.Prompt) (llm.Reply, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.fail[f.calls] {
		return llm.Reply{}, errors.New("usage limit reached")
	}
	return llm.Reply{Text: fmt.Sprintf("reply %d", f.calls)}, nil
}

// fakeSpeaker returns a tenth of a second of silence. It fails the calls whose
// number is in fail with err.
type fakeSpeaker struct {
	mu     sync.Mutex
	calls  int
	fail   map[int]bool
	err    error
	active int
	peak   int // most calls in progress at once
}

func (f *fakeSpeaker) Speak(context.Context, string) ([]byte, error) {
	f.mu.Lock()
	f.calls++
	n := f.calls
	f.active++
	f.peak = max(f.peak, f.active)
	f.mu.Unlock()
	time.Sleep(5 * time.Millisecond)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.active--
	if f.fail[n] {
		return nil, f.err
	}
	return make([]byte, 4800), nil
}

func (f *fakeSpeaker) Fingerprint() string { return "fake" }

const (
	slug       = "tides"
	outline    = "# Tides\n\n## 1. One (~100 words)\n- a\n\n## 2. Two (~200 words)\n- b\n\n## 3. Three (~300 words)\n- c\n"
	transcript = "# Tides\n\n## 1. One\n\nFirst paragraph.\n\nSecond paragraph.\n\n## 2. Two\n\nThird paragraph.\n"
)

// run executes the Lecture workflow against a lecture directory holding files,
// and returns the directory and the workflow's error.
func run(t *testing.T, files map[string]string, m *fakeModel, sp *fakeSpeaker, req flow.Request) (lecture.Dir, error) {
	t.Helper()
	data := t.TempDir()
	dir := lecture.Dir(filepath.Join(data, slug))
	for name, content := range files {
		if err := dir.Write(name, content); err != nil {
			t.Fatal(err)
		}
	}
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.SetTestTimeout(time.Minute)
	flow.Register(env, &flow.Activities{
		DataDir: data, Model: m, Speaker: sp, MaxChars: 1500,
		Complete: func(string, string) bool { return false },
	})
	req.Slug = slug
	env.ExecuteWorkflow(flow.Lecture, req)
	if !env.IsWorkflowCompleted() {
		t.Fatal("the workflow did not finish")
	}
	return dir, env.GetWorkflowError()
}

// Tests that a render carries on after the speech server fails some requests, and sends each chunk once otherwise.
func TestRenderRetriesSpeech(t *testing.T) {
	sp := &fakeSpeaker{fail: map[int]bool{2: true, 3: true, 4: true}, err: errors.New("connection refused")}
	dir, err := run(t, map[string]string{lecture.TranscriptFile: transcript}, &fakeModel{}, sp,
		flow.Request{Stage: "render", Workers: 1})
	if err != nil {
		t.Fatal(err)
	}
	// Two section titles and three paragraphs are five chunks, and three requests failed.
	if sp.calls != 8 {
		t.Errorf("speaker called %d times, want 8", sp.calls)
	}
	if _, err := os.Stat(dir.Path("audio/lecture.wav")); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(dir.Path("audio/" + audio.InfoFile)); err != nil {
		t.Error(err)
	}
}

// Tests that a request the speech server rejects fails the render without being sent again.
func TestRenderStopsOnRejectedRequest(t *testing.T) {
	sp := &fakeSpeaker{fail: map[int]bool{2: true}, err: fmt.Errorf("400 voice not found: %w", audio.ErrRejected)}
	_, err := run(t, map[string]string{lecture.TranscriptFile: transcript}, &fakeModel{}, sp,
		flow.Request{Stage: "render", Workers: 1})
	if msg := flow.Message(err); !strings.Contains(msg, "voice not found") {
		t.Fatalf("error = %q", msg)
	}
	if sp.calls != 2 {
		t.Errorf("speaker called %d times, want 2", sp.calls)
	}
}

// Tests that a render sends as many speech requests at once as it has workers, and no more.
func TestRenderWorkers(t *testing.T) {
	sp := &fakeSpeaker{}
	if _, err := run(t, map[string]string{lecture.TranscriptFile: transcript}, &fakeModel{}, sp,
		flow.Request{Stage: "render", Workers: 2}); err != nil {
		t.Fatal(err)
	}
	if sp.calls != 5 || sp.peak != 2 {
		t.Errorf("speaker called %d times with %d at once, want 5 and 2", sp.calls, sp.peak)
	}
}

// Tests that a draft writes only the sections the transcript lacks, and tries a failed model call again.
func TestDraftResumesAndRetries(t *testing.T) {
	m := &fakeModel{fail: map[int]bool{1: true}}
	dir, err := run(t, map[string]string{
		lecture.BriefFile:      "# Tides\n\nTarget length: 5 minutes\n",
		lecture.ResearchFile:   "notes",
		lecture.OutlineFile:    outline,
		lecture.TranscriptFile: "# Tides\n\n## 1. One\n\nAlready written.\n",
	}, m, &fakeSpeaker{}, flow.Request{Stage: "draft"})
	if err != nil {
		t.Fatal(err)
	}
	text, _ := dir.Read(lecture.TranscriptFile)
	doc := lecture.ParseDoc(text)
	if len(doc.Sections) != 3 || doc.Sections[0].Body != "Already written." || doc.Sections[2].Body != "reply 3" {
		t.Fatalf("transcript = %q", text)
	}
	if m.calls != 3 {
		t.Errorf("model called %d times, want 3", m.calls)
	}
}

// Tests that a stage whose input file is missing fails at once, without calling the model.
func TestMissingInputIsNotRetried(t *testing.T) {
	m := &fakeModel{}
	_, err := run(t, nil, m, &fakeSpeaker{}, flow.Request{Stage: "research"})
	if msg := flow.Message(err); !strings.Contains(msg, "brief.md does not exist yet") {
		t.Fatalf("error = %q", msg)
	}
	if m.calls != 0 {
		t.Errorf("model called %d times, want 0", m.calls)
	}
}
