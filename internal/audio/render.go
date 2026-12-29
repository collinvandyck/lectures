package audio

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
)

// Speaker turns text into 24kHz 16-bit mono little-endian PCM. Fingerprint
// identifies every setting that changes how the same text sounds.
type Speaker interface {
	Speak(ctx context.Context, text string) ([]byte, error)
	Fingerprint() string
}

// ErrRejected is wrapped by a Speaker's error when the speech server refused
// the request, so sending the same request again would fail the same way.
var ErrRejected = errors.New("speech request rejected")

type Renderer struct {
	Speaker  Speaker
	CacheDir string
	Workers  int
	Log      io.Writer
	// Progress, when set, is told how many of the chunks are spoken.
	Progress func(done, total int)
}

// Render speaks every chunk and returns the PCM file for each, in order. A
// chunk whose text and speaker settings were rendered before is not sent again.
func (r Renderer) Render(ctx context.Context, chunks []Chunk) ([]string, error) {
	if err := os.MkdirAll(r.CacheDir, 0o755); err != nil {
		return nil, err
	}
	paths := make([]string, len(chunks))
	var todo []int
	for i, c := range chunks {
		paths[i] = r.Path(c.Text)
		if _, err := os.Stat(paths[i]); err != nil {
			todo = append(todo, i)
		}
	}
	fmt.Fprintf(r.Log, "  %d chunks, %d cached, %d to render\n", len(chunks), len(chunks)-len(todo), len(todo))

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	jobs := make(chan int)
	var wg sync.WaitGroup
	var mu sync.Mutex
	done := 0
	cached := len(chunks) - len(todo)
	report := func() {
		if r.Progress != nil {
			r.Progress(cached+done, len(chunks))
		}
	}
	report()
	for range max(r.Workers, 1) {
		wg.Go(func() {
			for i := range jobs {
				if err := r.renderOne(ctx, chunks[i].Text, paths[i]); err != nil {
					cancel(fmt.Errorf("chunk %d: %w", i+1, err))
					return
				}
				mu.Lock()
				done++
				fmt.Fprintf(r.Log, "\r  rendered %d/%d", done, len(todo))
				report()
				mu.Unlock()
			}
		})
	}
feed:
	for _, i := range todo {
		select {
		case jobs <- i:
		case <-ctx.Done():
			break feed
		}
	}
	close(jobs)
	wg.Wait()
	if len(todo) > 0 {
		fmt.Fprintln(r.Log)
	}
	if err := context.Cause(ctx); err != nil {
		return nil, err
	}
	return paths, nil
}

// Speak renders text to its cache file, and does nothing if the file is
// already there.
func (r Renderer) Speak(ctx context.Context, text string) error {
	if err := os.MkdirAll(r.CacheDir, 0o755); err != nil {
		return err
	}
	path := r.Path(text)
	if _, err := os.Stat(path); err == nil {
		return nil
	}
	return r.renderOne(ctx, text, path)
}

// Missing returns the indexes of the chunks that are not rendered yet.
func (r Renderer) Missing(chunks []Chunk) []int {
	todo := []int{}
	for i, c := range chunks {
		if _, err := os.Stat(r.Path(c.Text)); err != nil {
			todo = append(todo, i)
		}
	}
	return todo
}

// Cached returns the PCM files for the leading run of chunks that are already
// rendered, without sending anything to the speaker.
func (r Renderer) Cached(chunks []Chunk) []string {
	var paths []string
	for _, c := range chunks {
		path := r.Path(c.Text)
		if _, err := os.Stat(path); err != nil {
			break
		}
		paths = append(paths, path)
	}
	return paths
}

// Path returns the cache file for text spoken with the current speaker settings.
func (r Renderer) Path(text string) string {
	sum := sha256.Sum256([]byte(r.Speaker.Fingerprint() + "\x00" + text))
	return filepath.Join(r.CacheDir, hex.EncodeToString(sum[:12])+".pcm")
}

func (r Renderer) renderOne(ctx context.Context, text, path string) error {
	pcm, err := r.Speaker.Speak(ctx, text)
	if err != nil {
		return err
	}
	if len(pcm) < bytesPerSecond/10 {
		return fmt.Errorf("speech response too short (%d bytes)", len(pcm))
	}
	pcm = pcm[:len(pcm)&^1]
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, pcm, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
