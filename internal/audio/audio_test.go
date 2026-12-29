package audio

import (
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/collinvandyck/lectures/internal/lecture"
)

type fakeSpeaker struct {
	calls atomic.Int32
	voice string
}

func (f *fakeSpeaker) Speak(_ context.Context, text string) ([]byte, error) {
	f.calls.Add(1)
	return make([]byte, bytesPerSecond), nil
}

func (f *fakeSpeaker) Fingerprint() string { return f.voice }

var testDoc = lecture.Doc{Title: "T", Sections: []lecture.Section{
	{Title: "One", Body: "First *emphasis* para.\n\nSecond para."},
	{Title: "Two", Body: "Third para."},
}}

// Tests that chunks start each section with its title, follow paragraphs, drop markdown marks, and get the right pauses.
func TestChunks(t *testing.T) {
	got := Chunks(testDoc, 1000, "")
	want := []Chunk{
		{Text: "One.", Section: 0, Pause: leadIn},
		{Text: "First emphasis para.", Section: 0, Pause: titlePause},
		{Text: "Second para.", Section: 0, Pause: paragraphPause},
		{Text: "Two.", Section: 1, Pause: sectionPause},
		{Text: "Third para.", Section: 1, Pause: titlePause},
	}
	if len(got) != len(want) {
		t.Fatalf("got %d chunks, want %d", len(got), len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("chunk %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

// Tests that a long paragraph is split at sentence ends without losing text.
func TestSplitText(t *testing.T) {
	text := `He said "stop." Then nothing. It cost 3.5 million dollars! Why? Nobody knows.`
	parts := splitText(text, 30)
	if strings.Join(parts, " ") != text {
		t.Fatalf("split lost text: %q", parts)
	}
	for _, p := range parts {
		if len(p) > 30 {
			t.Errorf("part too long: %q", p)
		}
	}
	if len(parts) < 3 {
		t.Errorf("expected at least 3 parts, got %q", parts)
	}
}

// Tests that rendering twice sends each chunk once, and that a new voice re-renders.
func TestRenderCaches(t *testing.T) {
	chunks := Chunks(testDoc, 1000, "")
	sp := &fakeSpeaker{voice: "a"}
	r := Renderer{Speaker: sp, CacheDir: t.TempDir(), Workers: 2, Log: io.Discard}
	for range 2 {
		if _, err := r.Render(context.Background(), chunks); err != nil {
			t.Fatal(err)
		}
	}
	if n := sp.calls.Load(); n != 5 {
		t.Fatalf("speaker called %d times, want 5", n)
	}
	sp.voice = "b"
	if _, err := r.Render(context.Background(), chunks); err != nil {
		t.Fatal(err)
	}
	if n := sp.calls.Load(); n != 10 {
		t.Fatalf("speaker called %d times after voice change, want 10", n)
	}
}

// Tests the assembled WAV's length, header, and chapter start times.
func TestAssemble(t *testing.T) {
	chunks := Chunks(testDoc, 1000, "")
	r := Renderer{Speaker: &fakeSpeaker{}, CacheDir: t.TempDir(), Workers: 1, Log: io.Discard}
	paths, err := r.Render(context.Background(), chunks)
	if err != nil {
		t.Fatal(err)
	}
	wav := filepath.Join(t.TempDir(), "out.wav")
	chapters, total, err := Assemble(wav, chunks, paths, []string{"One", "Two"})
	if err != nil {
		t.Fatal(err)
	}
	wantTotal := 5*time.Second + leadIn + paragraphPause + sectionPause + 2*titlePause
	if total != wantTotal {
		t.Errorf("total = %v, want %v", total, wantTotal)
	}
	info, err := os.Stat(wav)
	if err != nil {
		t.Fatal(err)
	}
	if want := int64(44 + wantTotal.Seconds()*bytesPerSecond); info.Size() != want {
		t.Errorf("file size = %d, want %d", info.Size(), want)
	}
	wantStart := leadIn + titlePause + paragraphPause + 3*time.Second + sectionPause/2
	if len(chapters) != 2 || chapters[0].Start != leadIn/2 || chapters[1].Start != wantStart {
		t.Errorf("chapters = %+v, want second to start at %v", chapters, wantStart)
	}
	meta := ffmetadata("A=B", chapters, total)
	if !strings.Contains(meta, `title=A\=B`) || strings.Count(meta, "[CHAPTER]") != 2 {
		t.Errorf("unexpected metadata:\n%s", meta)
	}
}

// Tests that ffmpeg encodes an assembled WAV to an MP3 that keeps its chapters.
func TestEncodeMP3(t *testing.T) {
	if !(FFmpeg{}).Available() {
		t.Skip("ffmpeg not installed")
	}
	chunks := Chunks(testDoc, 1000, "")
	r := Renderer{Speaker: &fakeSpeaker{}, CacheDir: t.TempDir(), Workers: 1, Log: io.Discard}
	paths, err := r.Render(context.Background(), chunks)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	wav, mp3 := filepath.Join(dir, "out.wav"), filepath.Join(dir, "out.mp3")
	chapters, total, err := Assemble(wav, chunks, paths, []string{"One; with = marks", "Two"})
	if err != nil {
		t.Fatal(err)
	}
	if err := (FFmpeg{}).EncodeMP3(context.Background(), wav, filepath.Join(dir, "meta"), mp3, "A Title", chapters, total); err != nil {
		t.Fatal(err)
	}
	out, err := exec.Command("ffprobe", "-v", "error", "-show_chapters", "-show_entries", "format=duration:format_tags=title", mp3).CombinedOutput()
	if err != nil {
		t.Fatalf("ffprobe: %v: %s", err, out)
	}
	for _, want := range []string{"title=One; with = marks", "title=Two", "title=A Title"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("ffprobe output is missing %q:\n%s", want, out)
		}
	}
}

// Tests that paragraphs are joined up to the size limit without crossing a section or absorbing its title.
func TestChunksJoined(t *testing.T) {
	doc := lecture.Doc{Sections: []lecture.Section{
		{Title: "One", Body: "Aaaa aaaa.\n\nBbbb bbbb.\n\nCccc cccc."},
		{Title: "Two", Body: "Dddd dddd."},
	}}
	got := Chunks(doc, 25, " | ")
	want := []Chunk{
		{Text: "One.", Section: 0, Pause: leadIn},
		{Text: "Aaaa aaaa. | Bbbb bbbb.", Section: 0, Pause: titlePause},
		{Text: "Cccc cccc.", Section: 0, Pause: paragraphPause},
		{Text: "Two.", Section: 1, Pause: sectionPause},
		{Text: "Dddd dddd.", Section: 1, Pause: titlePause},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("chunk %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

// Tests that the longest quiet stretch between two loud ones is found and measured.
func TestLongestSilence(t *testing.T) {
	loud := func(d time.Duration) []byte {
		b := make([]byte, int(d.Seconds()*bytesPerSecond))
		for i := 0; i < len(b); i += 2 {
			b[i+1] = 0x20
		}
		return b
	}
	quiet := func(d time.Duration) []byte { return make([]byte, int(d.Seconds()*bytesPerSecond)) }
	var pcm []byte
	for _, part := range [][]byte{loud(time.Second), quiet(200 * time.Millisecond), loud(time.Second), quiet(800 * time.Millisecond), loud(time.Second)} {
		pcm = append(pcm, part...)
	}
	at, length := LongestSilence(pcm)
	if at != 2200*time.Millisecond || length != 800*time.Millisecond {
		t.Fatalf("got silence at %v for %v, want 2.2s for 800ms", at, length)
	}
}
