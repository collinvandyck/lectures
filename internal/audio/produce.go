package audio

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/collinvandyck/lectures/internal/lecture"
)

const InfoFile = "audio.json"

// Info describes the audio last produced for a lecture.
type Info struct {
	File     string        `json:"file"`
	Seconds  float64       `json:"seconds"`
	Rendered int           `json:"rendered"` // chunks included
	Total    int           `json:"total"`    // chunks in the transcript
	Chapters []ChapterInfo `json:"chapters"`
}

type ChapterInfo struct {
	Title   string  `json:"title"`
	Seconds float64 `json:"seconds"`
}

// Production renders a transcript into the files in Dir.
type Production struct {
	Dir      string
	Speaker  Speaker
	Workers  int
	MaxChars int
	Joiner   string
	Log      io.Writer
	Progress func(done, total int)
	FFmpeg   FFmpeg
}

// Run speaks the transcript, assembles lecture.wav, encodes lecture.mp3 when
// ffmpeg is available, and writes audio.json. With cachedOnly it sends nothing
// to the speaker and assembles the leading chunks that are already rendered.
func (p Production) Run(ctx context.Context, doc lecture.Doc, cachedOnly bool) (Info, error) {
	r := Renderer{Speaker: p.Speaker, CacheDir: filepath.Join(p.Dir, "chunks"), Workers: p.Workers, Log: p.Log, Progress: p.Progress}
	chunks := Chunks(doc, p.MaxChars, p.Joiner)
	info := Info{Total: len(chunks)}
	var paths []string
	var err error
	if cachedOnly {
		paths = r.Cached(chunks)
		fmt.Fprintf(p.Log, "  %d of %d chunks are rendered\n", len(paths), len(chunks))
		if len(paths) == 0 {
			return info, fmt.Errorf("nothing is rendered yet")
		}
		chunks = chunks[:len(paths)]
	} else if paths, err = r.Render(ctx, chunks); err != nil {
		return info, err
	}
	info.Rendered = len(chunks)

	titles := make([]string, len(doc.Sections))
	for i, s := range doc.Sections {
		titles[i] = s.Title
	}
	wav := filepath.Join(p.Dir, "lecture.wav")
	chapters, total, err := Assemble(wav, chunks, paths, titles)
	if err != nil {
		return info, err
	}
	info.File, info.Seconds = "lecture.wav", total.Seconds()
	for _, c := range chapters {
		fmt.Fprintf(p.Log, "  %8s  %s\n", c.Start.Round(time.Second), c.Title)
		info.Chapters = append(info.Chapters, ChapterInfo{Title: c.Title, Seconds: c.Start.Seconds()})
	}
	fmt.Fprintf(p.Log, "  %s total\n", total.Round(time.Second))

	mp3 := filepath.Join(p.Dir, "lecture.mp3")
	if p.FFmpeg.Available() {
		if err := p.FFmpeg.EncodeMP3(ctx, wav, filepath.Join(p.Dir, "chapters.ffmeta"), mp3, doc.Title, chapters, total); err != nil {
			return info, err
		}
		info.File = "lecture.mp3"
	} else {
		os.Remove(mp3)
		fmt.Fprintln(p.Log, "  ffmpeg not found, so there is no MP3 with chapters; the WAV is complete")
	}
	data, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return info, err
	}
	return info, os.WriteFile(filepath.Join(p.Dir, InfoFile), data, 0o644)
}
