package lecture

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/collinvandyck/lectures/internal/llm"
)

const (
	BriefFile      = "brief.md"
	ResearchFile   = "research.md"
	OutlineFile    = "outline.md"
	TranscriptFile = "transcript.md"
	ReviewFile     = "review.md"
	RevisionFile   = "revision.md"
)

// Dir is the directory that holds one lecture's files.
type Dir string

func (d Dir) Path(name string) string { return filepath.Join(string(d), name) }

func (d Dir) Read(name string) (string, error) {
	b, err := os.ReadFile(d.Path(name))
	if errors.Is(err, fs.ErrNotExist) {
		return "", fmt.Errorf("%s does not exist yet; run the stage that writes it first", d.Path(name))
	}
	return string(b), err
}

func (d Dir) Write(name, content string) error {
	if err := os.MkdirAll(string(d), 0o755); err != nil {
		return err
	}
	return os.WriteFile(d.Path(name), []byte(strings.TrimSpace(content)+"\n"), 0o644)
}

// Pipeline runs the script stages for one lecture directory.
type Pipeline struct {
	// Model plans, outlines, drafts, and revises.
	Model llm.Model
	// Researcher and Reviewer do the research and review stages. Each is
	// Model when nil.
	Researcher llm.Model
	Reviewer   llm.Model
	Dir        Dir
	Log        io.Writer
	// Progress, when set, is told how many sections of a multi-section stage
	// are finished.
	Progress func(done, total int)
}

func (p Pipeline) progress(done, total int) {
	if p.Progress != nil {
		p.Progress(done, total)
	}
}

func (p Pipeline) generate(ctx context.Context, stage string, prompt llm.Prompt) (llm.Reply, error) {
	return p.generateWith(ctx, p.Model, stage, prompt)
}

// generateWith asks model, or the writing model when it is nil.
func (p Pipeline) generateWith(ctx context.Context, model llm.Model, stage string, prompt llm.Prompt) (llm.Reply, error) {
	if model == nil {
		model = p.Model
	}
	reply, err := model.Generate(ctx, prompt)
	if err != nil {
		return reply, fmt.Errorf("%s: %w", stage, err)
	}
	cost := ""
	if reply.Cost > 0 {
		cost = fmt.Sprintf(", $%.3f", reply.Cost)
	}
	fmt.Fprintf(p.Log, "  %s: %d words (%d tokens in, %d out%s)\n",
		stage, len(strings.Fields(reply.Text)), reply.InputTokens, reply.OutputTokens, cost)
	return reply, nil
}

// TopicMessage is the message that opens a scoping conversation.
func TopicMessage(topic string) llm.Message {
	return llm.Message{Role: "user", Content: "I want a lecture about: " + topic}
}

// ChatReply returns the planner's next turn in a scoping conversation.
func (p Pipeline) ChatReply(ctx context.Context, msgs []llm.Message) (string, error) {
	reply, err := p.Model.Generate(ctx, llm.Prompt{System: briefChatSystem, Messages: msgs})
	if err != nil {
		return "", fmt.Errorf("brief chat: %w", err)
	}
	return strings.TrimSpace(reply.Text), nil
}

// WriteBrief writes brief.md from a scoping conversation, which may be only
// the opening topic message.
func (p Pipeline) WriteBrief(ctx context.Context, msgs []llm.Message) error {
	if msgs[len(msgs)-1].Role == "assistant" {
		msgs = append(msgs[:len(msgs):len(msgs)], llm.Message{Role: "user", Content: "That works. Write the brief."})
	}
	reply, err := p.generate(ctx, "brief", llm.Prompt{System: briefWriteSystem, Messages: msgs})
	if err != nil {
		return err
	}
	return p.Dir.Write(BriefFile, reply.Text)
}

// Brief writes brief.md for the topic. When chat is true it first holds a
// planning conversation over in and out, which ends when the user enters
// "done" or in reaches EOF.
func (p Pipeline) Brief(ctx context.Context, topic string, chat bool, in io.Reader, out io.Writer) error {
	msgs := []llm.Message{TopicMessage(topic)}
	if chat {
		scanner := bufio.NewScanner(in)
		scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for {
			reply, err := p.ChatReply(ctx, msgs)
			if err != nil {
				return err
			}
			msgs = append(msgs, llm.Message{Role: "assistant", Content: reply})
			fmt.Fprintf(out, "\n%s\n\n> ", reply)
			if !scanner.Scan() {
				break
			}
			answer := strings.TrimSpace(scanner.Text())
			if strings.EqualFold(answer, "done") {
				break
			}
			if answer == "" {
				answer = "(no answer; use your judgment)"
			}
			msgs = append(msgs, llm.Message{Role: "user", Content: answer})
		}
		fmt.Fprintln(out)
	}
	return p.WriteBrief(ctx, msgs)
}

// Research searches the web for the brief and writes research.md.
func (p Pipeline) Research(ctx context.Context) error {
	brief, err := p.Dir.Read(BriefFile)
	if err != nil {
		return err
	}
	reply, err := p.generateWith(ctx, p.Researcher, "research", llm.Prompt{
		System:    researchSystem,
		Messages:  llm.User(tag("brief", brief)),
		WebSearch: true,
	})
	if err != nil {
		return err
	}
	notes := strings.TrimSpace(reply.Text)
	if len(reply.Sources) > 0 {
		notes += "\n\n## Sources cited\n\n"
		for _, s := range reply.Sources {
			notes += fmt.Sprintf("- [%s](%s)\n", s.Title, s.URL)
		}
	}
	return p.Dir.Write(ResearchFile, notes)
}

// Outline writes outline.md with a word budget per section that adds up to
// the brief's target length.
func (p Pipeline) Outline(ctx context.Context) error {
	brief, research, err := p.sources()
	if err != nil {
		return err
	}
	minutes := TargetMinutes(brief)
	if minutes == 0 {
		return fmt.Errorf("%s has no \"Target length: N minutes\" line", p.Dir.Path(BriefFile))
	}
	ask := fmt.Sprintf("%s\n\n%s\n\nThe lecture runs %d minutes at %d words a minute, so the target is %d words.",
		tag("brief", brief), tag("research", research), minutes, WordsPerMinute, minutes*WordsPerMinute)
	reply, err := p.generate(ctx, "outline", llm.Prompt{System: outlineSystem, Messages: llm.User(ask)})
	if err != nil {
		return err
	}
	return p.Dir.Write(OutlineFile, reply.Text)
}

// DraftProgress returns how many sections transcript.md has and how many the
// outline calls for.
func (p Pipeline) DraftProgress() (done, total int, err error) {
	outlineText, err := p.Dir.Read(OutlineFile)
	if err != nil {
		return 0, 0, err
	}
	total = len(ParseDoc(outlineText).Sections)
	if total == 0 {
		return 0, 0, fmt.Errorf("%s has no \"## \" sections", p.Dir.Path(OutlineFile))
	}
	if existing, err := os.ReadFile(p.Dir.Path(TranscriptFile)); err == nil {
		done = len(ParseDoc(string(existing)).Sections)
	}
	return done, total, nil
}

// DraftSection writes outline section i (0-based) to the end of transcript.md.
// It does nothing if the transcript already has that section, and fails if the
// sections before it are not written yet.
func (p Pipeline) DraftSection(ctx context.Context, i int) error {
	brief, research, err := p.sources()
	if err != nil {
		return err
	}
	outlineText, err := p.Dir.Read(OutlineFile)
	if err != nil {
		return err
	}
	outline := ParseDoc(outlineText)
	if i < 0 || i >= len(outline.Sections) {
		return fmt.Errorf("outline has %d sections; no section %d", len(outline.Sections), i+1)
	}
	transcript := Doc{Title: outline.Title}
	if existing, err := os.ReadFile(p.Dir.Path(TranscriptFile)); err == nil {
		transcript = ParseDoc(string(existing))
	}
	if len(transcript.Sections) > i {
		return nil
	}
	if len(transcript.Sections) < i {
		return fmt.Errorf("transcript has %d sections; section %d cannot be written yet", len(transcript.Sections), i+1)
	}
	s := outline.Sections[i]
	ask := fmt.Sprintf("%s\n\n%s\n\n%s\n\n%s\n\nWrite section %d of %d, %q. Its beats are in the outline. Target: about %d words.",
		tag("brief", brief), tag("research", research), tag("outline", outlineText),
		tag("transcript_so_far", transcript.String()), i+1, len(outline.Sections), s.Title, s.Words)
	if i == len(outline.Sections)-1 {
		ask += " This is the final section, so bring the lecture to its end."
	}
	reply, err := p.generate(ctx, fmt.Sprintf("section %d/%d (target %d)", i+1, len(outline.Sections), s.Words),
		llm.Prompt{System: styleGuide, Messages: llm.User(ask)})
	if err != nil {
		return err
	}
	transcript.Sections = append(transcript.Sections, Section{Title: s.Title, Body: strings.TrimSpace(reply.Text)})
	return p.Dir.Write(TranscriptFile, transcript.String())
}

// Draft writes every outline section that transcript.md does not have yet,
// saving the transcript after each one.
func (p Pipeline) Draft(ctx context.Context) error {
	done, total, err := p.DraftProgress()
	if err != nil {
		return err
	}
	for i := done; i < total; i++ {
		p.progress(i, total)
		if err := p.DraftSection(ctx, i); err != nil {
			return err
		}
	}
	p.progress(total, total)
	text, err := p.Dir.Read(TranscriptFile)
	if err != nil {
		return err
	}
	words := ParseDoc(text).WordCount()
	fmt.Fprintf(p.Log, "  transcript: %d words, about %d minutes\n", words, words/WordsPerMinute)
	return nil
}

// Redraft rewrites section n (1-based) of transcript.md in place, following note.
func (p Pipeline) Redraft(ctx context.Context, n int, note string) error {
	brief, research, err := p.sources()
	if err != nil {
		return err
	}
	text, err := p.Dir.Read(TranscriptFile)
	if err != nil {
		return err
	}
	transcript := ParseDoc(text)
	if n < 1 || n > len(transcript.Sections) {
		return fmt.Errorf("transcript has %d sections; no section %d", len(transcript.Sections), n)
	}
	s := &transcript.Sections[n-1]
	ask := fmt.Sprintf("%s\n\n%s\n\n%s\n\nRewrite section %d, %q, so that it still fits between the sections around it. Keep it about %d words unless the notes say otherwise.",
		tag("brief", brief), tag("research", research), tag("transcript", text),
		n, s.Title, len(strings.Fields(s.Body)))
	if note != "" {
		ask += "\n\nNotes from the person who commissioned the lecture:\n" + note
	}
	reply, err := p.generate(ctx, fmt.Sprintf("section %d rewrite", n), llm.Prompt{System: styleGuide, Messages: llm.User(ask)})
	if err != nil {
		return err
	}
	s.Body = strings.TrimSpace(reply.Text)
	return p.Dir.Write(TranscriptFile, transcript.String())
}

// Review writes review.md, an editor's report on the transcript.
func (p Pipeline) Review(ctx context.Context) error {
	brief, research, err := p.sources()
	if err != nil {
		return err
	}
	text, err := p.Dir.Read(TranscriptFile)
	if err != nil {
		return err
	}
	ask := fmt.Sprintf("%s\n\n%s\n\n%s", tag("brief", brief), tag("research", research), tag("transcript", text))
	reply, err := p.generateWith(ctx, p.Reviewer, "review", llm.Prompt{System: reviewSystem, Messages: llm.User(ask)})
	if err != nil {
		return err
	}
	// A new review has not been applied yet.
	if err := os.Remove(p.Dir.Path(RevisionFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return p.Dir.Write(ReviewFile, reply.Text)
}

const unchanged = "UNCHANGED"

// TranscriptSections returns how many sections transcript.md has.
func (p Pipeline) TranscriptSections() (int, error) {
	text, err := p.Dir.Read(TranscriptFile)
	if err != nil {
		return 0, err
	}
	return len(ParseDoc(text).Sections), nil
}

// ReviseSection applies the editor's report in review.md to section i
// (0-based) of transcript.md and saves the transcript if the section changed.
// It returns a line for revision.md that says what happened to the section.
func (p Pipeline) ReviseSection(ctx context.Context, i int) (string, error) {
	brief, research, err := p.sources()
	if err != nil {
		return "", err
	}
	review, err := p.Dir.Read(ReviewFile)
	if err != nil {
		return "", err
	}
	text, err := p.Dir.Read(TranscriptFile)
	if err != nil {
		return "", err
	}
	transcript := ParseDoc(text)
	n := len(transcript.Sections)
	if i < 0 || i >= n {
		return "", fmt.Errorf("transcript has %d sections; no section %d", n, i+1)
	}
	s := &transcript.Sections[i]
	before := len(strings.Fields(s.Body))
	ask := fmt.Sprintf("%s\n\n%s\n\n%s\n\n%s\n\nRevise section %d of %d, %q.",
		tag("brief", brief), tag("research", research), tag("transcript", transcript.String()),
		tag("editor_report", review), i+1, n, s.Title)
	reply, err := p.generate(ctx, fmt.Sprintf("section %d/%d revision", i+1, n),
		llm.Prompt{System: styleGuide + reviseSuffix, Messages: llm.User(ask)})
	if err != nil {
		return "", err
	}
	body := strings.TrimSpace(reply.Text)
	if body == "" || strings.EqualFold(strings.Trim(body, ". "), unchanged) {
		return fmt.Sprintf("- Section %d, %s: unchanged", i+1, s.Title), nil
	}
	s.Body = body
	note := fmt.Sprintf("- Section %d, %s: revised, %d words to %d", i+1, s.Title, before, len(strings.Fields(body)))
	return note, p.Dir.Write(TranscriptFile, transcript.String())
}

// WriteRevision writes revision.md from the lines ReviseSection returned.
func (p Pipeline) WriteRevision(notes []string) error {
	return p.Dir.Write(RevisionFile, "# Revision\n\nWhat changed when the review was applied.\n\n"+strings.Join(notes, "\n"))
}

// Revise applies the editor's report in review.md to transcript.md, one
// section at a time, saving the transcript after each. It writes revision.md,
// which lists the sections it changed.
func (p Pipeline) Revise(ctx context.Context) error {
	n, err := p.TranscriptSections()
	if err != nil {
		return err
	}
	notes := make([]string, n)
	for i := range n {
		p.progress(i, n)
		if notes[i], err = p.ReviseSection(ctx, i); err != nil {
			return err
		}
	}
	p.progress(n, n)
	return p.WriteRevision(notes)
}

func (p Pipeline) sources() (brief, research string, err error) {
	if brief, err = p.Dir.Read(BriefFile); err != nil {
		return "", "", err
	}
	research, err = p.Dir.Read(ResearchFile)
	return brief, research, err
}

func tag(name, content string) string {
	return fmt.Sprintf("<%s>\n%s\n</%s>", name, strings.TrimSpace(content), name)
}
