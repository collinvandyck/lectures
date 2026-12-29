package audio

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const (
	sampleRate     = 24000
	bytesPerSecond = sampleRate * 2
)

type Chapter struct {
	Title string
	Start time.Duration
}

// Assemble writes the chunks' PCM files to a WAV file at path, with each
// chunk's pause before it. It returns one chapter per section and the total
// duration.
func Assemble(path string, chunks []Chunk, pcmPaths, titles []string) ([]Chapter, time.Duration, error) {
	f, err := os.Create(path)
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	if _, err := f.Write(make([]byte, 44)); err != nil {
		return nil, 0, err
	}
	var chapters []Chapter
	var written int64
	for i, c := range chunks {
		silence := int64(c.Pause.Seconds()*sampleRate) * 2
		if len(chapters) == 0 || c.Section != chunks[i-1].Section {
			// A chapter starts halfway through the pause that precedes it.
			start := written + silence/2
			chapters = append(chapters, Chapter{Title: titles[c.Section], Start: bytesToDuration(start)})
		}
		if _, err := f.Write(make([]byte, silence)); err != nil {
			return nil, 0, err
		}
		pcm, err := os.Open(pcmPaths[i])
		if err != nil {
			return nil, 0, err
		}
		n, err := io.Copy(f, pcm)
		pcm.Close()
		if err != nil {
			return nil, 0, err
		}
		written += silence + n
	}
	if written > 0xffffffff-36 {
		return nil, 0, fmt.Errorf("audio is too long for a WAV file")
	}
	if _, err := f.WriteAt(wavHeader(uint32(written)), 0); err != nil {
		return nil, 0, err
	}
	return chapters, bytesToDuration(written), f.Close()
}

// LongestSilence finds the longest quiet stretch in PCM audio, ignoring the
// first and last half second, and returns where it starts and how long it is.
func LongestSilence(pcm []byte) (at, length time.Duration) {
	const window = sampleRate / 50 // 20ms
	const quiet = 250              // mean absolute sample value, about -42 dBFS
	samples := len(pcm) / 2
	skip := sampleRate / 2
	var bestStart, bestLen, runStart, runLen int
	for start := skip; start+window <= samples-skip; start += window {
		var sum int
		for i := start; i < start+window; i++ {
			v := int(int16(binary.LittleEndian.Uint16(pcm[2*i:])))
			if v < 0 {
				v = -v
			}
			sum += v
		}
		if sum/window >= quiet {
			runLen = 0
			continue
		}
		if runLen == 0 {
			runStart = start
		}
		runLen += window
		if runLen > bestLen {
			bestStart, bestLen = runStart, runLen
		}
	}
	return bytesToDuration(int64(bestStart) * 2), bytesToDuration(int64(bestLen) * 2)
}

func bytesToDuration(n int64) time.Duration {
	return time.Duration(n) * time.Second / bytesPerSecond
}

func wavHeader(dataLen uint32) []byte {
	h := make([]byte, 44)
	copy(h[0:], "RIFF")
	binary.LittleEndian.PutUint32(h[4:], 36+dataLen)
	copy(h[8:], "WAVEfmt ")
	binary.LittleEndian.PutUint32(h[16:], 16)
	binary.LittleEndian.PutUint16(h[20:], 1) // PCM
	binary.LittleEndian.PutUint16(h[22:], 1) // mono
	binary.LittleEndian.PutUint32(h[24:], sampleRate)
	binary.LittleEndian.PutUint32(h[28:], bytesPerSecond)
	binary.LittleEndian.PutUint16(h[32:], 2)
	binary.LittleEndian.PutUint16(h[34:], 16)
	copy(h[36:], "data")
	binary.LittleEndian.PutUint32(h[40:], dataLen)
	return h
}

// FFmpeg runs the ffmpeg on PATH, or one in a Docker image when ffmpeg is not
// installed.
type FFmpeg struct {
	// Image is the Docker image to run when ffmpeg is not on PATH. Its entry
	// point must be ffmpeg. Docker is never used when it is empty.
	Image string
	// Docker is the docker command. It is docker when empty.
	Docker string
}

func (f FFmpeg) docker() string {
	if f.Docker != "" {
		return f.Docker
	}
	return "docker"
}

func installed(command string) bool {
	_, err := exec.LookPath(command)
	return err == nil
}

// Available reports whether ffmpeg can be run, from PATH or from Docker.
func (f FFmpeg) Available() bool {
	return installed("ffmpeg") || (f.Image != "" && installed(f.docker()))
}

// command builds the ffmpeg invocation for files that are all in dir. In
// Docker, dir is mounted as the working directory and ffmpeg runs as the
// current user, so the files it writes belong to that user.
func (f FFmpeg) command(ctx context.Context, dir string, args ...string) (*exec.Cmd, error) {
	if installed("ffmpeg") {
		cmd := exec.CommandContext(ctx, "ffmpeg", args...)
		cmd.Dir = dir
		return cmd, nil
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	run := []string{"run", "--rm", "--user", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()),
		"--volume", abs + ":/work", "--workdir", "/work", f.Image}
	return exec.CommandContext(ctx, f.docker(), append(run, args...)...), nil
}

// EncodeMP3 runs ffmpeg to turn the WAV file into a loudness-normalized MP3
// with chapter markers. metaPath is where the chapter metadata file is
// written. The three files must be in the same directory.
func (f FFmpeg) EncodeMP3(ctx context.Context, wavPath, metaPath, mp3Path, title string, chapters []Chapter, total time.Duration) error {
	if err := os.WriteFile(metaPath, []byte(ffmetadata(title, chapters, total)), 0o644); err != nil {
		return err
	}
	cmd, err := f.command(ctx, filepath.Dir(mp3Path), "-y", "-loglevel", "error",
		"-i", filepath.Base(wavPath), "-i", filepath.Base(metaPath), "-map_metadata", "1", "-map_chapters", "1",
		"-af", "loudnorm=I=-16:TP=-1.5:LRA=11", "-ar", "44100",
		"-codec:a", "libmp3lame", "-b:a", "96k", filepath.Base(mp3Path))
	if err != nil {
		return err
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("ffmpeg: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

var metaEscaper = strings.NewReplacer(`\`, `\\`, "=", `\=`, ";", `\;`, "#", `\#`, "\n", `\`+"\n")

func ffmetadata(title string, chapters []Chapter, total time.Duration) string {
	var b strings.Builder
	fmt.Fprintf(&b, ";FFMETADATA1\ntitle=%s\n", metaEscaper.Replace(title))
	for i, c := range chapters {
		end := total
		if i+1 < len(chapters) {
			end = chapters[i+1].Start
		}
		fmt.Fprintf(&b, "[CHAPTER]\nTIMEBASE=1/1000\nSTART=%d\nEND=%d\ntitle=%s\n",
			c.Start.Milliseconds(), end.Milliseconds(), metaEscaper.Replace(c.Title))
	}
	return b.String()
}
