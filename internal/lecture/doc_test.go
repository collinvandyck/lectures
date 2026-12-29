package lecture

import (
	"reflect"
	"testing"
)

// Tests that outline headings lose their number and budget and keep their beats.
func TestParseDocOutline(t *testing.T) {
	doc := ParseDoc("# The Title\n\nintro text ignored\n\n## 1. Cold open (~350 words)\n- beat one\n- beat two\n\n## 2) The long road (≈ 1,200 words)\n- beat\n\n## No budget here\n")
	want := Doc{Title: "The Title", Sections: []Section{
		{Title: "Cold open", Words: 350, Body: "- beat one\n- beat two"},
		{Title: "The long road", Words: 1200, Body: "- beat"},
		{Title: "No budget here"},
	}}
	if !reflect.DeepEqual(doc, want) {
		t.Fatalf("got %+v\nwant %+v", doc, want)
	}
}

// Tests that a transcript survives being rendered and parsed again.
func TestDocRoundTrip(t *testing.T) {
	doc := Doc{Title: "T", Sections: []Section{
		{Title: "One", Body: "First para.\n\nSecond para."},
		{Title: "Two (a parenthesis)", Body: "Third."},
	}}
	if got := ParseDoc(doc.String()); !reflect.DeepEqual(got, doc) {
		t.Fatalf("got %+v\nwant %+v", got, doc)
	}
	if n := doc.WordCount(); n != 5 {
		t.Fatalf("word count = %d, want 5", n)
	}
}

// Tests that paragraphs are split on blank lines and wrapped lines are joined.
func TestParagraphs(t *testing.T) {
	s := Section{Body: "one\ntwo\n\n \nthree\n"}
	if got, want := s.Paragraphs(), []string{"one two", "three"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

// Tests that the target length is read from a brief regardless of case.
func TestTargetMinutes(t *testing.T) {
	if got := TargetMinutes("# X\n\ntarget Length: 45 minutes\n"); got != 45 {
		t.Fatalf("got %d, want 45", got)
	}
	if got := TargetMinutes("# X\n"); got != 0 {
		t.Fatalf("got %d, want 0", got)
	}
}
