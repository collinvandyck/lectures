package lecture

import (
	"context"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/collinvandyck/lectures/internal/llm"
)

// fakeModel records what it was sent. It answers from replies in order, and
// with "reply N" once they run out.
type fakeModel struct {
	prompts []llm.Prompt
	replies []string
}

func (f *fakeModel) Generate(_ context.Context, p llm.Prompt) (llm.Reply, error) {
	f.prompts = append(f.prompts, p)
	if n := len(f.prompts); n <= len(f.replies) {
		return llm.Reply{Text: f.replies[n-1]}, nil
	}
	return llm.Reply{Text: fmt.Sprintf("reply %d", len(f.prompts))}, nil
}

func newPipeline(t *testing.T, files map[string]string) (Pipeline, *fakeModel) {
	t.Helper()
	m := &fakeModel{}
	p := Pipeline{Model: m, Dir: Dir(t.TempDir()), Log: io.Discard}
	for name, content := range files {
		if err := p.Dir.Write(name, content); err != nil {
			t.Fatal(err)
		}
	}
	return p, m
}

const testOutline = "# Title\n\n## 1. One (~100 words)\n- a\n\n## 2. Two (~200 words)\n- b\n\n## 3. Three (~300 words)\n- c\n"

// Tests that the chat ends on "done" and the brief is written from the whole conversation.
func TestBriefChat(t *testing.T) {
	p, m := newPipeline(t, nil)
	var out strings.Builder
	if err := p.Brief(context.Background(), "tides", true, strings.NewReader("the moon part\ndone\n"), &out); err != nil {
		t.Fatal(err)
	}
	if len(m.prompts) != 3 {
		t.Fatalf("model called %d times, want 3", len(m.prompts))
	}
	last := m.prompts[2]
	if last.System != briefWriteSystem || len(last.Messages) != 5 || last.Messages[2].Content != "the moon part" {
		t.Fatalf("unexpected final prompt: %+v", last.Messages)
	}
	if got, _ := p.Dir.Read(BriefFile); got != "reply 3\n" {
		t.Fatalf("brief = %q", got)
	}
}

// Tests that drafting keeps sections already in the transcript and writes only the rest.
func TestDraftResumes(t *testing.T) {
	p, m := newPipeline(t, map[string]string{
		BriefFile:      "# B\n\nTarget length: 4 minutes\n",
		ResearchFile:   "notes",
		OutlineFile:    testOutline,
		TranscriptFile: "# Title\n\n## One\n\nEdited by hand.\n",
	})
	if err := p.Draft(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(m.prompts) != 2 {
		t.Fatalf("model called %d times, want 2", len(m.prompts))
	}
	if ask := m.prompts[1].Messages[0].Content; !strings.Contains(ask, `Write section 3 of 3, "Three"`) ||
		!strings.Contains(ask, "about 300 words") || !strings.Contains(ask, "Edited by hand.") || !strings.Contains(ask, "reply 1") {
		t.Fatalf("unexpected ask:\n%s", ask)
	}
	text, _ := p.Dir.Read(TranscriptFile)
	want := "# Title\n\n## One\n\nEdited by hand.\n\n## Two\n\nreply 1\n\n## Three\n\nreply 2\n"
	if text != want {
		t.Fatalf("transcript = %q\nwant %q", text, want)
	}
}

// Tests that a redraft replaces one section and passes the note to the model.
func TestRedraft(t *testing.T) {
	p, m := newPipeline(t, map[string]string{
		BriefFile:      "brief",
		ResearchFile:   "notes",
		TranscriptFile: "# Title\n\n## One\n\nFirst.\n\n## Two\n\nSecond.\n",
	})
	if err := p.Redraft(context.Background(), 2, "more detail"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(m.prompts[0].Messages[0].Content, "more detail") {
		t.Fatal("note missing from prompt")
	}
	text, _ := p.Dir.Read(TranscriptFile)
	if want := "# Title\n\n## One\n\nFirst.\n\n## Two\n\nreply 1\n"; text != want {
		t.Fatalf("transcript = %q\nwant %q", text, want)
	}
	if err := p.Redraft(context.Background(), 3, ""); err == nil {
		t.Fatal("expected an error for a section that does not exist")
	}
}

// Tests that Revise rewrites the sections the model changes, leaves the ones it
// answers UNCHANGED for, and records both in revision.md.
func TestRevise(t *testing.T) {
	p, m := newPipeline(t, map[string]string{
		BriefFile:      "# T\n\nTarget length: 5 minutes\n",
		ResearchFile:   "notes",
		ReviewFile:     "## Facts to check\nSection one has the wrong year.",
		TranscriptFile: "# T\n\n## One\n\nOld one.\n\n## Two\n\nOld two.\n",
	})
	m.replies = []string{"New one, longer.", "UNCHANGED"}
	var steps [][2]int
	p.Progress = func(done, total int) { steps = append(steps, [2]int{done, total}) }
	if err := p.Revise(context.Background()); err != nil {
		t.Fatal(err)
	}
	text, _ := p.Dir.Read(TranscriptFile)
	doc := ParseDoc(text)
	if doc.Sections[0].Body != "New one, longer." || doc.Sections[1].Body != "Old two." {
		t.Errorf("transcript = %q", text)
	}
	log, _ := p.Dir.Read(RevisionFile)
	if !strings.Contains(log, "Section 1, One: revised, 2 words to 3") || !strings.Contains(log, "Section 2, Two: unchanged") {
		t.Errorf("revision log = %q", log)
	}
	if len(steps) != 3 || steps[2] != [2]int{2, 2} {
		t.Errorf("progress = %v", steps)
	}
}
