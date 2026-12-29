# lectures

Give it a topic and it writes and narrates a long-form audio lecture: a single narrator, 30 to 60 minutes, in the manner of a good science documentary. It researches the topic on the web, outlines and writes a transcript, has an editor review it, revises it, and narrates it to an MP3 with chapters.

Every step writes a plain file that you can read and edit before the next step runs. You can let it run from topic to audio without stopping, or work through it one step at a time.

It runs on your own machine. A text model does the writing (Claude through a Claude subscription by default, or any model on OpenRouter), and [Kokoro](https://github.com/remsky/Kokoro-FastAPI), a speech model that runs locally, does the narration.

<img width="1906" height="1152" alt="blop-2026-12-29 02 18 08" src="https://github.com/user-attachments/assets/f9bfae87-4ce8-400c-9cc2-fd1dc5e16529" />


## What you need

- **Go 1.26** or newer, to build it.
- **Docker**. The server uses it to run the speech model, the workflow engine, and ffmpeg, so none of those has to be installed.
- **A text model**, one of:
  - The [Claude Code](https://claude.com/claude-code) CLI, signed in to a Claude subscription. This is the default and needs no settings.
  - An [OpenRouter](https://openrouter.ai) API key, billed per use.
- About 6 GB of disk for the Docker images, and 2 GB of free memory while narrating.

[just](https://github.com/casey/just) is optional. The commands below use `go` directly.

## Your first lecture

1. Build it.

   ```bash
   git clone https://github.com/collinvandyck/lectures
   cd lectures
   go build -o bin/lectures ./cmd/lectures
   ```

2. Start the server.

   ```bash
   bin/lectures serve
   ```

   To write with OpenRouter in place of Claude, set the key and name a model:

   ```bash
   export OPENROUTER_API_KEY=...
   bin/lectures serve -model openrouter:google/gemini-4-neon
   ```

   The first start downloads the Docker images. The page is available after a few seconds, and the speech model (about 5 GB) carries on downloading in the background.

3. Open http://127.0.0.1:8484, type what you want to hear about, and press **Make the lecture**. A specific request works better than a subject. "Why the night sky is dark, and what that says about the age of the universe" will get a better lecture than "cosmology". You can ask for a length, such as "a 20 minute lecture on...".

4. Watch it work. The lecture's page shows the seven steps and which one is running. Each document appears in its tab as it is written, and you can read along.

5. Listen. When the last step finishes, the player appears at the top of the lecture's page, with a block for each section that you can select to jump to it.

A long lecture can take most of an hour to write. Narration is about three times faster than real time on four cores, so a 30-minute lecture takes around ten minutes to narrate.

Lectures are saved in `data/<slug>/`. Stop the server with Ctrl-C at any time. A lecture that was being made carries on from where it was when you start the server again.

## How a lecture is made

```mermaid
flowchart LR
    topic([Topic]) --> brief[Brief]
    brief --> research[Research]
    research --> outline[Outline]
    outline --> draft[Transcript]
    draft --> review[Review]
    review --> revise[Revision]
    revise --> render[Audio]
```

| Step | Writes | What it does |
|---|---|---|
| Brief | `brief.md` | Fixes the scope: the angle, the listener, the depth, and the target length |
| Research | `research.md` | Searches the web and writes notes on the mechanisms, the facts, and the sources |
| Outline | `outline.md` | Splits the lecture into sections, each with a word budget |
| Transcript | `transcript.md` | Writes the lecture one section at a time |
| Review | `review.md` | An editor's report on the transcript, checked against the brief and the research |
| Revision | `revision.md` | Rewrites each section the report has notes on, and lists what changed |
| Audio | `audio/lecture.mp3` | Narrates the transcript and assembles an MP3 with a chapter per section |

Each step reads the files of the steps before it. A step is finished when its file exists, so a lecture that was stopped or failed carries on from the first unfinished step. Because each file is plain text, you can change the brief before the research, cut a section from the outline, or rewrite a paragraph of the transcript before it is narrated.

## Working step by step

**Plan it with me first** starts a short conversation about what you want before anything is written. The planner asks a few questions about angle, depth, and length, and writes the brief from your answers. From there you run each step from the lecture's page and read its result before going on.

On the lecture's page:

- Each tab shows one document. **Edit** lets you change it, and later steps use your version.
- In the transcript, each section has **Rewrite this section**, which takes a note such as "more on the horn antenna" and rewrites only that section.
- In the review tab, **Apply the review** runs the revision step.
- **Finish the lecture** runs every remaining step without stopping.
- **Stop** ends the current run. What was already written is kept, and **Carry on from here** resumes it.
- **Delete this lecture**, at the bottom of the page, removes the lecture and its files.

If you change the transcript after the audio is made, the page says the audio is out of date. **Render audio again** narrates only the paragraphs that changed, because the audio for each paragraph is cached.

## Listening

The player stays at the top of the window while you scroll, so you can read the transcript as it plays. The blocks under it are the sections, sized by their running time.

Finished lectures are also a podcast feed at `/feed.xml`, with one episode per lecture and the sections as chapters. Add the address to a podcast app on a device that can reach the server. If the server is behind a proxy, set `LECTURES_PUBLIC_URL` to the address the app should use, so the episode links in the feed are right.

## Temporal

The web interface runs each lecture as a [Temporal](https://temporal.io) workflow. Temporal is a workflow engine: it records each step of a long job as it completes, so the job can be retried and resumed without redoing finished work. Lectures suit it because a run is an hour of calls to outside services, any of which can fail.

You do not have to install or learn Temporal to use the app. When no Temporal server is running on your machine, `serve` starts a development server in Docker and removes it on exit. Its database is a SQLite file in `data/.temporal/`, which is why a run survives a restart.

What it gives you:

- **Resuming.** A run that was in progress when the server stopped carries on when it starts again, from the section or speech request it was on.
- **Retries.** Each call to the text model or the speech server is its own activity: one per section when drafting and revising, and one per speech request when narrating. A failed call to the text model is retried for several hours, long enough to wait out a usage limit. A failed speech request is retried for about half an hour. While that happens, the lecture's page shows the attempt number and the last error.
- **Failing fast on real errors.** A problem in the lecture's own files, such as a brief with no target length, fails the run at once, because retrying would not fix it.
- **A record of every run.** The Temporal Web UI at http://127.0.0.1:8233 shows each workflow, every activity it ran, the attempts, and the errors.

A run is one workflow with the ID `lecture-<slug>`, so a lecture has one run at a time. The `lectures` process is both the web server and the Temporal worker that performs the run.

### Using your own Temporal server

`serve` connects to whatever the standard Temporal client settings name, and starts its own server only when the address is on this machine and nothing answers there.

| Variable | Meaning |
|---|---|
| `TEMPORAL_ADDRESS` | The server's address (default `127.0.0.1:7233`) |
| `TEMPORAL_NAMESPACE` | The namespace for the workflows (default `default`) |
| `TEMPORAL_TLS_CLIENT_CERT_PATH`, `TEMPORAL_TLS_CLIENT_KEY_PATH` | A client certificate, for a server that requires one |
| `TEMPORAL_TLS_SERVER_CA_CERT_PATH`, `TEMPORAL_TLS_SERVER_NAME` | How to verify the server |

If you already run `temporal server start-dev`, the app uses it. The namespace has to exist on a server the app did not start.

The command-line stages described below call the steps directly and do not use Temporal.

## Choosing models

A text model is named `backend:model`. A name with no backend is a Claude model.

| Backend | Runs through | Needs |
|---|---|---|
| `claude` | the `claude` CLI in print mode | a Claude sign-in, or `CLAUDE_CODE_OAUTH_TOKEN` |
| `openrouter` | OpenRouter's chat completions API | `OPENROUTER_API_KEY` |
| `codex` | `codex exec` | a Codex sign-in |
| `openai` | OpenAI's chat completions API | `OPENAI_API_KEY` |
| `ollama` | a local Ollama server | `OLLAMA_URL` if it is not on `127.0.0.1:11434` |

The work is split into three roles, and each can use a different model. A second model as the reviewer tends to catch more than a model reviewing its own writing.

| Role | Covers | Flag | Environment |
|---|---|---|---|
| Writing | the planning chat, brief, outline, transcript, and revision | `-model` | `LECTURES_MODEL` (default `claude:claude-fable-5-2`) |
| Research | the web research | `-model-research` | `LECTURES_MODEL_RESEARCH` (default is the writing model) |
| Review | the editor's report | `-model-review` | `LECTURES_MODEL_REVIEW` (default is the writing model) |

A lecture can also choose its own model for any role. List the models to offer in `LECTURES_MODELS` (or `-models`), separated by commas, and the new-lecture form and each lecture's page show a picker for each role. A role the lecture leaves alone uses the server's model for that role. The choice is saved in the lecture's `meta.json`, and changing it affects only the steps that have not run yet.

```bash
export LECTURES_MODELS=openrouter:google/gemini-4-neon,openrouter:moonshotai/kimi-k3.2-flash
bin/lectures serve
```

Things to know:

- **Research needs web search.** `claude` and `codex` use the CLI's own search, and `openrouter` uses OpenRouter's search and page-fetch tools. `openai` and `ollama` cannot search, so they cannot do the research role.
- **Cost.** A Claude subscription has no charge per lecture. OpenRouter bills per request, and each step's log line includes what it cost. In one trial in December 2026, the research step for a 30-minute lecture cost between $0.13 and $0.51 depending on the model. Research reads the most, so it is usually the most expensive step.
- **The prompts were tuned on Claude.** Other models follow them with varying success. Try a short lecture before trusting a model with a long one.
- **`codex` is untested.** It was written from the Codex CLI's documentation and has not been run against the real CLI.

## Narration

Kokoro narrates by default, with the voice `bm_george` at 0.9 speed. When no Kokoro server answers at `KOKORO_URL` (default `http://127.0.0.1:8880`) and that address is on this machine, the app starts one in Docker and removes it on exit. `just kokoro` starts one that stays up between runs, which saves the start-up time.

```bash
bin/lectures voices cmb                      # the opening of a lecture in several voices, to compare
bin/lectures serve -voice am_michael -speed 1.0
```

Each section's title is spoken before its text. The audio for each paragraph is cached in `audio/chunks/`, keyed by the text, the voice, and the speed, so rendering again after an edit narrates only what changed.

`-tts gemini` uses Gemini's speech model in place of Kokoro. It needs `GEMINI_API_KEY`, and Gemini limits requests per day.

The MP3 is encoded by ffmpeg, with loudness normalisation and chapter markers. When ffmpeg is not installed, the app runs it from a small Docker image.

`-docker=false` (or `LECTURES_DOCKER=0`) stops the app from starting anything in Docker. Then Kokoro and Temporal have to be running already, and without ffmpeg the audio is a WAV with no chapters.

## The command line

Every step is also a command, which is useful for scripting and needs no server. Flags go before the lecture's name.

```bash
bin/lectures brief cmb "the cosmic microwave background"   # planning chat, writes brief.md
bin/lectures research cmb                                  # web research, writes research.md
bin/lectures outline cmb                                   # outline.md with a word budget per section
bin/lectures draft cmb                                     # transcript.md, one section at a time
bin/lectures review cmb                                    # review.md, an editor's report
bin/lectures draft -redo 3 -note "more on the horn antenna" cmb
bin/lectures voices cmb                                    # the opening in several voices
bin/lectures render -voice bm_george cmb                   # audio/lecture.wav and lecture.mp3
```

`draft` skips sections that are already in `transcript.md`, so it resumes after a failure and keeps your edits. `render -cached` assembles the audio from what is already narrated without narrating anything new. `bin/lectures help` lists every flag.

## Troubleshooting

- **The page loads but narration does not start.** On the first run the speech model is still downloading. The terminal prints "Kokoro is ready" when it is up, and a run that is waiting carries on by itself.
- **"claude: ..." errors in the first step.** The Claude CLI is not installed or not signed in. Run `claude` once and sign in, or use an OpenRouter model.
- **A step shows an attempt number and keeps retrying.** The text model or the speech server is failing, often because of a usage limit. The run waits and retries for hours. **Stop** ends it, and nothing already written is lost.
- **"OPENROUTER_API_KEY is not set" at start-up.** A model named in `-model` or `LECTURES_MODELS` needs the key. The server checks every model it offers before it starts.
- **Port already in use.** `-addr 127.0.0.1:9000` moves the web interface. Kokoro uses 8880, and the Temporal server uses 7233 and 8233.
- **Docker permission errors.** The user running `lectures` has to be able to run `docker`.

## Security

The web interface has no login. Anyone who can reach it can read your lectures, start runs that spend your model usage, and delete lectures. It listens on `127.0.0.1` by default, which only your machine can reach. If you serve it to other machines, put it on a private network or behind a proxy that handles sign-in.

## Deploying

Pushing to `main` runs the tests and publishes a container image, `ghcr.io/collinvandyck/lectures:latest`. The image contains the `lectures` binary, ffmpeg, and the `claude` CLI, and runs `lectures serve` on port 8484.

A deployment needs:

- A volume at `/data` (`LECTURES_DATA`) for the lectures' files. The server's Temporal worker writes to it, so run one replica.
- A Temporal server, named by the `TEMPORAL_*` variables above.
- A Kokoro server at `KOKORO_URL`. The image `ghcr.io/remsky/kokoro-fastapi-cpu` works as it is.
- `CLAUDE_CODE_OAUTH_TOKEN` for the default text model, which `claude setup-token` prints. `OPENROUTER_API_KEY` and the other backends' settings are needed only for their models.
- `LECTURES_PUBLIC_URL` if the podcast feed is used through a proxy.

The container has no Docker, so it starts none of these itself.

## Developing

```bash
just build          # bin/lectures
just serve          # build and run the web interface
just lint           # gofmt, vet, staticcheck, Biome, shellcheck, shfmt
just test           # Go tests and JavaScript tests
just test-temporal  # the one test that needs a real Temporal server
```

Each non-trivial target is a script in `scripts/`. JavaScript and CSS are linted and format-checked by [Biome](https://biomejs.dev), run from its container image, so `just lint` needs Docker. `just lint-js --write` applies its formatting. The JavaScript tests need Node.

| Directory | Contents |
|---|---|
| `cmd/lectures` | The CLI and `serve` |
| `internal/lecture` | The steps and their prompts |
| `internal/flow` | The Temporal workflow and activities |
| `internal/server` | The HTTP API, the podcast feed, and each lecture's state as read from its files |
| `internal/models` | Choosing a model for each role |
| `internal/claudecode`, `internal/codex`, `internal/chat` | The text model backends |
| `internal/audio`, `internal/kokoro`, `internal/gemini` | Narration, audio assembly, and the speech backends |
| `internal/local` | Starting Kokoro and Temporal in Docker |
| `web` | The page: plain HTML, CSS, and JavaScript modules, embedded in the binary with no build step |

A lecture's files are the source of truth. The server reads a lecture's state from its directory on every request and keeps nothing else, so you can edit, copy, or delete a lecture's directory by hand.

## Settings

| Flag | Environment | Default | Meaning |
|---|---|---|---|
| `-addr` | | `127.0.0.1:8484` | Where the web interface listens |
| | `LECTURES_DATA` | `data` | Where lectures are stored |
| `-model` | `LECTURES_MODEL` | `claude:claude-fable-5-2` | The writing model |
| `-model-research` | `LECTURES_MODEL_RESEARCH` | the writing model | The research model |
| `-model-review` | `LECTURES_MODEL_REVIEW` | the writing model | The review model |
| `-models` | `LECTURES_MODELS` | | Models a lecture may choose in the web interface |
| `-effort` | | `medium` | Reasoning effort, for backends that take one |
| `-tts` | `LECTURES_TTS` | `kokoro` | The narration backend, `kokoro` or `gemini` |
| `-kokoro-url` | `KOKORO_URL` | `http://127.0.0.1:8880` | The Kokoro server |
| `-voice` | `LECTURES_VOICE` | `bm_george` | The narrator's voice |
| `-speed` | | `0.9` | Speaking speed, for Kokoro |
| `-docker` | `LECTURES_DOCKER` | on | Start Kokoro and Temporal, and run ffmpeg, in Docker when they are missing |
| `-public-url` | `LECTURES_PUBLIC_URL` | the request's address | The address in the podcast feed's episode links |

`bin/lectures help` lists the rest, which apply to single commands.

## License

MIT. See [LICENSE](LICENSE).
