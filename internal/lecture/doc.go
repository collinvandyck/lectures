// Package lecture turns a topic into a narration script through reviewable stages.
package lecture

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// WordsPerMinute is the measured pace of the default narrator, pauses included.
const WordsPerMinute = 135

// Section is one part of an outline or transcript. Body holds the beats in an
// outline and the spoken paragraphs in a transcript.
type Section struct {
	Title string
	Words int // target word count, outlines only
	Body  string
}

type Doc struct {
	Title    string
	Sections []Section
}

var (
	headingRe = regexp.MustCompile(`^##\s+(.*\S)\s*$`)
	numberRe  = regexp.MustCompile(`^\d+[.)]\s*`)
	budgetRe  = regexp.MustCompile(`(?i)\s*\(\s*[~≈]?\s*([\d,]+)\s*words?\s*\)\s*$`)
	lengthRe  = regexp.MustCompile(`(?i)target length:\s*(\d+)`)
)

// ParseDoc reads a markdown document with one "# title" and "## section"
// headings. A section heading may start with a number and end with a word
// budget such as "(~900 words)"; both are removed from the title.
func ParseDoc(text string) Doc {
	var doc Doc
	var body []string
	flush := func() {
		if n := len(doc.Sections); n > 0 {
			doc.Sections[n-1].Body = strings.TrimSpace(strings.Join(body, "\n"))
		}
		body = nil
	}
	for _, line := range strings.Split(text, "\n") {
		if m := headingRe.FindStringSubmatch(line); m != nil {
			flush()
			title := numberRe.ReplaceAllString(m[1], "")
			var words int
			if b := budgetRe.FindStringSubmatch(title); b != nil {
				words, _ = strconv.Atoi(strings.ReplaceAll(b[1], ",", ""))
				title = budgetRe.ReplaceAllString(title, "")
			}
			doc.Sections = append(doc.Sections, Section{Title: title, Words: words})
			continue
		}
		if len(doc.Sections) == 0 {
			if t, ok := strings.CutPrefix(line, "# "); ok && doc.Title == "" {
				doc.Title = strings.TrimSpace(t)
			}
			continue
		}
		body = append(body, line)
	}
	flush()
	return doc
}

// String renders the document as a transcript, without numbers or budgets.
func (d Doc) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "# %s\n", d.Title)
	for _, s := range d.Sections {
		fmt.Fprintf(&b, "\n## %s\n\n%s\n", s.Title, s.Body)
	}
	return b.String()
}

func (d Doc) WordCount() int {
	var n int
	for _, s := range d.Sections {
		n += len(strings.Fields(s.Body))
	}
	return n
}

// Paragraphs returns the section body split on blank lines.
func (s Section) Paragraphs() []string {
	var out []string
	for _, p := range regexp.MustCompile(`\n\s*\n`).Split(s.Body, -1) {
		if p = strings.Join(strings.Fields(p), " "); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// TargetMinutes returns the running time stated in a brief, or 0 if it has none.
func TargetMinutes(brief string) int {
	if m := lengthRe.FindStringSubmatch(brief); m != nil {
		n, _ := strconv.Atoi(m[1])
		return n
	}
	return 0
}
