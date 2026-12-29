// Package audio renders a transcript to speech and assembles the result into one file.
package audio

import (
	"strings"
	"time"

	"github.com/collinvandyck/lectures/internal/lecture"
)

const (
	leadIn         = 500 * time.Millisecond
	sectionPause   = 1800 * time.Millisecond
	titlePause     = 900 * time.Millisecond
	paragraphPause = 650 * time.Millisecond
	splitPause     = 250 * time.Millisecond
)

// Chunk is a piece of text rendered in one speech request.
type Chunk struct {
	Text    string
	Section int           // index of the transcript section it belongs to
	Pause   time.Duration // silence inserted before it
}

// Chunks splits a transcript into the pieces sent to the speaker, never
// crossing a section. Each section starts with its title as a chunk of its
// own. With an empty joiner every paragraph is its own chunk.
// Otherwise whole paragraphs are joined with joiner into chunks of at most max
// characters, so the speaker makes the pauses between them. A paragraph longer
// than max is split at sentence ends in both cases.
func Chunks(doc lecture.Doc, max int, joiner string) []Chunk {
	var out []Chunk
	for i, s := range doc.Sections {
		if title := spokenTitle(s.Title); title != "" {
			pause := sectionPause
			if len(out) == 0 {
				pause = leadIn
			}
			out = append(out, Chunk{Text: title, Section: i, Pause: pause})
		}
		titled := len(out) > 0 && out[len(out)-1].Section == i
		sectionStart := len(out)
		for _, para := range s.Paragraphs() {
			for k, text := range splitText(speakable(para), max) {
				last := len(out) - 1
				if joiner != "" && k == 0 && last >= sectionStart && len(out[last].Text)+len(joiner)+len(text) <= max {
					out[last].Text += joiner + text
					continue
				}
				pause := splitPause
				switch {
				case len(out) == sectionStart && titled:
					pause = titlePause
				case len(out) == 0:
					pause = leadIn
				case len(out) == sectionStart:
					pause = sectionPause
				case k == 0:
					pause = paragraphPause
				}
				out = append(out, Chunk{Text: text, Section: i, Pause: pause})
			}
		}
	}
	return out
}

var markdownMarks = strings.NewReplacer("**", "", "*", "", "`", "", "__", "")

func speakable(s string) string {
	return strings.TrimSpace(markdownMarks.Replace(s))
}

// spokenTitle returns a section title as a sentence, so the speaker ends it
// with falling intonation.
func spokenTitle(title string) string {
	title = speakable(title)
	if title == "" || strings.ContainsRune(".!?", rune(title[len(title)-1])) {
		return title
	}
	return title + "."
}

// splitText packs whole sentences into pieces of at most max characters. A
// single sentence longer than max is kept whole.
func splitText(s string, max int) []string {
	if len(s) <= max {
		return []string{s}
	}
	var out []string
	var cur string
	for _, sentence := range sentences(s) {
		if cur != "" && len(cur)+1+len(sentence) > max {
			out = append(out, cur)
			cur = ""
		}
		if cur != "" {
			cur += " "
		}
		cur += sentence
	}
	if cur != "" {
		out = append(out, cur)
	}
	return out
}

func sentences(s string) []string {
	var out []string
	start := 0
	for i := 0; i < len(s); i++ {
		if !strings.ContainsRune(".!?", rune(s[i])) {
			continue
		}
		end := i + 1
		for end < len(s) && strings.ContainsRune(`"')`, rune(s[end])) {
			end++
		}
		if end < len(s) && s[end] == ' ' {
			out = append(out, s[start:end])
			start = end + 1
			i = end
		}
	}
	if start < len(s) {
		out = append(out, s[start:])
	}
	return out
}
