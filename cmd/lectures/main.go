// Command lectures writes and narrates long-form audio lectures, one reviewable stage at a time.
package main

import (
	"context"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"go.temporal.io/sdk/worker"

	"github.com/collinvandyck/lectures/internal/audio"
	"github.com/collinvandyck/lectures/internal/flow"
	"github.com/collinvandyck/lectures/internal/gemini"
	"github.com/collinvandyck/lectures/internal/kokoro"
	"github.com/collinvandyck/lectures/internal/lecture"
	"github.com/collinvandyck/lectures/internal/local"
	"github.com/collinvandyck/lectures/internal/models"
	"github.com/collinvandyck/lectures/internal/server"
	"github.com/collinvandyck/lectures/web"
)

const usage = `usage: lectures <command> [flags] <slug> [args]

Each lecture lives in $LECTURES_DATA/<slug> (default ./data/<slug>). Every
stage reads the files written by the stages before it, so edit any of them
before moving on.

  brief [-no-chat] <slug> <topic...>   plan the scope, write brief.md
  research <slug>                      search the web, write research.md
  outline <slug>                       write outline.md with word budgets
  draft [-redo N -note "..."] <slug>   write transcript.md, or rewrite section N
  review <slug>                        write review.md, an editor's report
  voices [-voices a,b,c] <slug>        render the opening in several voices
  render [-voice name] [-cached] <slug>  render transcript.md to audio
  pauses <slug>                        compare ways of pausing between paragraphs in one request

Writing runs through the claude CLI and its login by default, and -model
chooses another backend. Narration uses a local Kokoro server by default,
started in Docker when none is running, or Gemini with -tts gemini and
GEMINI_API_KEY.

  serve [-addr host:port]              run the web interface

Flags go before the slug. Run "lectures <command> -h" to list them.
`

const defaultStyle = "Narrating a documentary about the cosmos. Slow, low, and intimate, with quiet wonder and long pauses."

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, os.Args[1], os.Args[2:]); err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, cmd string, args []string) error {
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	model := fs.String("model", envOr("LECTURES_MODEL", "claude:claude-fable-5-2"), "text model, as backend:model; the backends are claude, codex, openrouter, openai, and ollama, and a bare name is a claude model")
	modelResearch := fs.String("model-research", os.Getenv("LECTURES_MODEL_RESEARCH"), "text model for the research stage (default is -model)")
	modelReview := fs.String("model-review", os.Getenv("LECTURES_MODEL_REVIEW"), "text model for the review stage (default is -model)")
	modelOptions := fs.String("models", os.Getenv("LECTURES_MODELS"), "comma-separated models a lecture may choose in the web interface, besides the defaults (serve command)")
	effort := fs.String("effort", "medium", "reasoning effort")
	tts := fs.String("tts", envOr("LECTURES_TTS", "kokoro"), "narration backend: kokoro or gemini")
	kokoroURL := fs.String("kokoro-url", envOr("KOKORO_URL", "http://127.0.0.1:8880"), "address of the Kokoro server")
	useDocker := fs.Bool("docker", envOr("LECTURES_DOCKER", "1") != "0", "start Kokoro and a Temporal development server in Docker when none answers on this machine, and run ffmpeg from Docker when it is not installed")
	speed := fs.Float64("speed", 0.9, "speaking speed (kokoro)")
	ttsModel := fs.String("tts-model", "gemini-3.8-flash-tts", "speech model (gemini)")
	voice := fs.String("voice", os.Getenv("LECTURES_VOICE"), "narrator voice (default bm_george for kokoro, Charon for gemini)")
	style := fs.String("style", defaultStyle, "delivery style for the narrator (gemini)")
	voices := fs.String("voices", "", "voices to sample (voices command)")
	noChat := fs.Bool("no-chat", false, "write the brief from the topic alone (brief command)")
	redo := fs.Int("redo", 0, "rewrite this section number (draft command)")
	note := fs.String("note", "", "guidance for the rewrite (with -redo)")
	pauses := fs.String("pauses", "separate", "how paragraphs are sent to the narrator: separate (one request each, silence added between), or break, short, long (several per request, joined by a blank line, <short pause>, or <long pause>)")
	requestChars := fs.Int("request-chars", 1500, "most characters of text in one speech request")
	addr := fs.String("addr", "127.0.0.1:8484", "address the web interface listens on (serve command)")
	publicURL := fs.String("public-url", os.Getenv("LECTURES_PUBLIC_URL"), "address podcast apps reach the web interface at, for the feed (serve command; default is the address of each request)")
	cached := fs.Bool("cached", false, "assemble only the paragraphs already rendered, from the start up to the first missing one (render command)")
	workers := fs.Int("workers", 0, "concurrent speech requests (default 1 for kokoro, 4 for gemini)")
	fs.Usage = func() { fmt.Fprint(os.Stderr, usage, "\nflags:\n"); fs.PrintDefaults() }
	if cmd == "-h" || cmd == "--help" || cmd == "help" {
		fs.Usage()
		return nil
	}
	fs.Parse(args)
	joiner, ok := joiners[*pauses]
	if !ok {
		return fmt.Errorf("unknown -pauses value %q", *pauses)
	}
	var backend narrator
	switch *tts {
	case "kokoro":
		backend = narrator{
			defaultVoice: "bm_george",
			sampleVoices: "bm_george,bm_lewis,am_michael,am_fenrir,am_onyx,af_heart",
			workers:      1,
			speaker:      func(v string) audio.Speaker { return kokoro.Speech{URL: *kokoroURL, Voice: v, Speed: *speed} },
		}
		if *useDocker {
			backend.prepare = local.Kokoro{URL: *kokoroURL, Log: os.Stderr}.Ensure
		}
	case "gemini":
		key := os.Getenv("GEMINI_API_KEY")
		backend = narrator{
			defaultVoice: "Charon",
			sampleVoices: "Charon,Algieba,Gacrux,Sadaltager,Iapetus,Schedar,Sulafat,Algenib",
			workers:      4,
			speaker: func(v string) audio.Speaker {
				return gemini.Speech{Key: key, Model: *ttsModel, Voice: v, Style: *style}
			},
		}
		if key == "" {
			backend.missing = "GEMINI_API_KEY is not set"
		}
	default:
		return fmt.Errorf("unknown -tts value %q", *tts)
	}
	if *voice == "" {
		*voice = backend.defaultVoice
	}
	if *voices == "" {
		*voices = backend.sampleVoices
	}
	if *workers == 0 {
		*workers = backend.workers
	}
	speech := backend.speaker(*voice)
	var ffmpeg audio.FFmpeg
	if *useDocker {
		ffmpeg.Image = local.FFmpegImage
	}
	text := models.Config{
		Backends: models.Standard(os.Getenv, *effort),
		Default:  models.Choice{Write: *model, Research: *modelResearch, Review: *modelReview},
	}
	for _, spec := range strings.Split(*modelOptions, ",") {
		if spec = strings.TrimSpace(spec); spec != "" {
			text.Options = append(text.Options, spec)
		}
	}
	for _, spec := range text.Offered() {
		if _, err := text.Model(spec); err != nil {
			return err
		}
	}
	if cmd == "serve" {
		return serve(ctx, *addr, envOr("LECTURES_DATA", "data"), text, speech, backend.prepare, ffmpeg, *useDocker, *workers, *requestChars, joiner, *publicURL)
	}
	if fs.NArg() < 1 {
		return fmt.Errorf("%s needs a lecture slug", cmd)
	}
	// Flag parsing stops at the slug, so a flag written after it would be
	// ignored without this check.
	for _, arg := range fs.Args()[1:] {
		if strings.HasPrefix(arg, "-") {
			return fmt.Errorf("%s: flags go before the lecture slug, but %s comes after it", cmd, arg)
		}
	}
	dir := lecture.Dir(filepath.Join(envOr("LECTURES_DATA", "data"), fs.Arg(0)))
	set, err := text.Set(models.Load(string(dir)))
	if err != nil {
		return err
	}
	p := lecture.Pipeline{Model: set.Write, Researcher: set.Research, Reviewer: set.Review, Dir: dir, Log: os.Stderr}
	renderer := audio.Renderer{CacheDir: dir.Path("audio/chunks"), Workers: *workers, Log: os.Stderr}

	chunk := func(doc lecture.Doc) []audio.Chunk { return audio.Chunks(doc, *requestChars, joiner) }

	fmt.Fprintf(os.Stderr, "%s %s\n", cmd, dir)
	switch cmd {
	case "brief":
		topic := strings.Join(fs.Args()[1:], " ")
		if topic == "" {
			return fmt.Errorf("brief needs a topic after the slug")
		}
		if err := p.Brief(ctx, topic, !*noChat, os.Stdin, os.Stdout); err != nil {
			return err
		}
		return wrote(dir, lecture.BriefFile)
	case "research":
		if err := p.Research(ctx); err != nil {
			return err
		}
		return wrote(dir, lecture.ResearchFile)
	case "outline":
		if err := p.Outline(ctx); err != nil {
			return err
		}
		return wrote(dir, lecture.OutlineFile)
	case "draft":
		var err error
		if *redo > 0 {
			err = p.Redraft(ctx, *redo, *note)
		} else {
			err = p.Draft(ctx)
		}
		if err != nil {
			return err
		}
		return wrote(dir, lecture.TranscriptFile)
	case "review":
		if err := p.Review(ctx); err != nil {
			return err
		}
		return wrote(dir, lecture.ReviewFile)
	case "voices", "render", "pauses":
		if backend.missing != "" {
			return fmt.Errorf("%s", backend.missing)
		}
		if backend.prepare != nil && !(cmd == "render" && *cached) {
			stop, err := backend.prepare(ctx)
			if err != nil {
				return err
			}
			defer stop()
		}
	}
	switch cmd {
	case "voices":
		return sampleVoices(ctx, dir, renderer, backend.speaker, strings.Split(*voices, ","), chunk)
	case "pauses":
		renderer.Speaker = speech
		return comparePauses(ctx, dir, renderer)
	case "render":
		renderer.Speaker = speech
		doc, err := transcript(dir)
		if err != nil {
			return err
		}
		info, err := audio.Production{
			Dir: dir.Path("audio"), Speaker: speech, Workers: *workers,
			MaxChars: *requestChars, Joiner: joiner, Log: os.Stderr, FFmpeg: ffmpeg,
		}.Run(ctx, doc, *cached)
		if err != nil {
			return err
		}
		return wrote(dir, "audio/"+info.File)
	}
	return fmt.Errorf("unknown command %q", cmd)
}

var joiners = map[string]string{
	"separate": "",
	"break":    "\n\n",
	"short":    " <short pause> ",
	"long":     " <long pause> ",
}

type chunker func(lecture.Doc) []audio.Chunk

// narrator describes one narration backend: its defaults and how to build a
// speaker for a voice. missing says what is needed before it can speak.
type narrator struct {
	defaultVoice string
	sampleVoices string
	workers      int
	missing      string
	speaker      func(voice string) audio.Speaker
	// prepare, when set, makes sure the backend's server is running. The
	// function it returns stops anything it started.
	prepare func(ctx context.Context) (stop func(), err error)
}

// sampleVoices renders the first minute or so of the transcript once per voice.
func sampleVoices(ctx context.Context, dir lecture.Dir, r audio.Renderer, speaker func(string) audio.Speaker, voices []string, chunk chunker) error {
	doc, err := transcript(dir)
	if err != nil {
		return err
	}
	chunks := chunk(doc)
	n, chars := 0, 0
	for n < len(chunks) && chars < 900 {
		chars += len(chunks[n].Text)
		n++
	}
	chunks = chunks[:n]
	if err := os.MkdirAll(dir.Path("audio/voices"), 0o755); err != nil {
		return err
	}
	for _, v := range voices {
		v = strings.TrimSpace(v)
		r.Speaker = speaker(v)
		paths, err := r.Render(ctx, chunks)
		if err != nil {
			return fmt.Errorf("voice %s: %w", v, err)
		}
		wav := dir.Path("audio/voices/" + v + ".wav")
		if _, _, err := audio.Assemble(wav, chunks, paths, titles(doc)); err != nil {
			return err
		}
		fmt.Println(wav)
	}
	return nil
}

// comparePauses speaks the first two paragraphs as one request for each way of
// joining them, and reports the longest silence in each result.
func comparePauses(ctx context.Context, dir lecture.Dir, r audio.Renderer) error {
	doc, err := transcript(dir)
	if err != nil {
		return err
	}
	paras := doc.Sections[0].Paragraphs()
	if len(paras) < 2 {
		return fmt.Errorf("the first section needs at least two paragraphs")
	}
	if err := os.MkdirAll(dir.Path("audio/pauses"), 0o755); err != nil {
		return err
	}
	for _, name := range []string{"break", "short", "long"} {
		chunks := []audio.Chunk{{Text: paras[0] + joiners[name] + paras[1]}}
		paths, err := r.Render(ctx, chunks)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		pcm, err := os.ReadFile(paths[0])
		if err != nil {
			return err
		}
		wav := dir.Path("audio/pauses/" + name + ".wav")
		_, total, err := audio.Assemble(wav, chunks, paths, []string{""})
		if err != nil {
			return err
		}
		at, length := audio.LongestSilence(pcm)
		fmt.Printf("%-6s longest silence %v at %v of %v  %s\n", name,
			length.Round(10*time.Millisecond), at.Round(100*time.Millisecond), total.Round(100*time.Millisecond), wav)
	}
	return nil
}

func titles(doc lecture.Doc) []string {
	out := make([]string, len(doc.Sections))
	for i, s := range doc.Sections {
		out[i] = s.Title
	}
	return out
}

func transcript(dir lecture.Dir) (lecture.Doc, error) {
	text, err := dir.Read(lecture.TranscriptFile)
	if err != nil {
		return lecture.Doc{}, err
	}
	doc := lecture.ParseDoc(text)
	if doc.WordCount() == 0 {
		return doc, fmt.Errorf("%s has no spoken text", dir.Path(lecture.TranscriptFile))
	}
	return doc, nil
}

func wrote(dir lecture.Dir, name string) error {
	fmt.Println(dir.Path(name))
	return nil
}

func envOr(name, fallback string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return fallback
}

// serve runs the web interface and the Temporal worker that performs the
// stages it starts, until ctx is done.
func serve(ctx context.Context, addr, dataDir string, text models.Config, speech audio.Speaker, prepare func(context.Context) (func(), error), ffmpeg audio.FFmpeg, useDocker bool, workers, maxChars int, joiner, publicURL string) error {
	if useDocker {
		hostPort, err := flow.HostPort()
		if err != nil {
			return fmt.Errorf("temporal: %w", err)
		}
		stop, err := local.Temporal{
			HostPort: hostPort,
			Dir:      filepath.Join(dataDir, ".temporal"),
			Log:      os.Stderr,
			Probe: func(context.Context) error {
				c, err := flow.Dial()
				if err == nil {
					c.Close()
				}
				return err
			},
		}.Ensure(ctx)
		if err != nil {
			return err
		}
		defer stop()
	}
	tc, err := flow.Dial()
	if err != nil {
		return fmt.Errorf("temporal: %w", err)
	}
	defer tc.Close()
	app := server.New(server.Config{
		DataDir: dataDir, Models: &text, Jobs: &flow.Runner{Client: tc}, Workers: workers, Static: web.Files,
		PublicURL: publicURL,
	})
	w := worker.New(tc, flow.TaskQueue, worker.Options{})
	flow.Register(w, &flow.Activities{
		DataDir: dataDir, Speaker: speech, MaxChars: maxChars, Joiner: joiner, FFmpeg: ffmpeg,
		Models: func(slug string) (models.Set, error) {
			return text.Set(models.Load(filepath.Join(dataDir, slug)))
		},
		Log: os.Stderr, Complete: app.StepComplete,
	})
	if err := w.Start(); err != nil {
		return fmt.Errorf("temporal worker: %w", err)
	}
	defer w.Stop()

	// The speech server is started in the background, because its first start
	// can take minutes and nothing needs it until a lecture is narrated. A
	// speech request that arrives sooner is retried until the server is up.
	if prepare != nil {
		prepared := make(chan func(), 1)
		go func() {
			stop, err := prepare(ctx)
			if err != nil && ctx.Err() == nil {
				fmt.Fprintln(os.Stderr, "narration is not available:", err)
			}
			prepared <- stop
		}()
		defer func() { (<-prepared)() }()
	}

	srv := &http.Server{Addr: addr, Handler: app}
	go func() {
		<-ctx.Done()
		srv.Shutdown(context.Background())
	}()
	fmt.Fprintf(os.Stderr, "listening on http://%s\n", addr)
	if err := srv.ListenAndServe(); err != http.ErrServerClosed {
		return err
	}
	return nil
}
