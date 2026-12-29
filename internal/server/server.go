// Package server exposes the lecture pipeline over HTTP for the web interface.
package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/collinvandyck/lectures/internal/audio"
	"github.com/collinvandyck/lectures/internal/flow"
	"github.com/collinvandyck/lectures/internal/lecture"
	"github.com/collinvandyck/lectures/internal/llm"
	"github.com/collinvandyck/lectures/internal/models"
)

// Jobs runs a lecture's stages and reports on its latest run.
type Jobs interface {
	// Start begins a run and returns flow.ErrRunning if the lecture has one in progress.
	Start(ctx context.Context, req flow.Request) error
	// Cancel asks the lecture's run to stop.
	Cancel(ctx context.Context, slug string) error
	// Stop cancels the lecture's run and waits until it has ended.
	Stop(ctx context.Context, slug string) error
	// Job returns the lecture's latest run, or nil if it has none that started after since.
	Job(ctx context.Context, slug string, since time.Time) (*flow.Job, error)
}

type Config struct {
	DataDir string
	// Model answers the planning chat. The stages themselves run in Jobs.
	Model llm.Model
	// Models, when set, chooses the planning chat's model for each lecture in
	// place of Model, and is what a lecture's own choice is checked against.
	Models *models.Config
	Jobs   Jobs
	// Workers is the number of speech requests a render sends at once.
	Workers int
	Static  fs.FS
	// PublicURL is the address podcast apps reach the server at. When it is
	// empty the feed uses the address each request was sent to.
	PublicURL string
}

type Server struct {
	cfg Config
	mux *http.ServeMux
}

func New(cfg Config) *Server {
	s := &Server{cfg: cfg, mux: http.NewServeMux()}
	s.mux.HandleFunc("GET /api/lectures", s.handleList)
	s.mux.HandleFunc("POST /api/lectures", s.handleCreate)
	s.mux.HandleFunc("GET /api/lectures/{slug}", s.handleGet)
	s.mux.HandleFunc("DELETE /api/lectures/{slug}", s.handleDelete)
	s.mux.HandleFunc("POST /api/lectures/{slug}/chat", s.handleChat)
	s.mux.HandleFunc("PUT /api/lectures/{slug}/files/{name}", s.handlePutFile)
	s.mux.HandleFunc("POST /api/lectures/{slug}/run", s.handleRun)
	s.mux.HandleFunc("POST /api/lectures/{slug}/cancel", s.handleCancel)
	s.mux.HandleFunc("GET /api/lectures/{slug}/events", s.handleEvents)
	s.mux.HandleFunc("GET /api/lectures/{slug}/audio", s.handleAudio)
	s.mux.HandleFunc("GET /api/models", s.handleModels)
	s.mux.HandleFunc("PUT /api/lectures/{slug}/models", s.handlePutModels)
	s.mux.HandleFunc("GET /feed.xml", s.handleFeed)
	s.mux.HandleFunc("GET /feed/{file}", s.handleFeedAudio)
	s.mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	s.mux.Handle("/", http.FileServerFS(cfg.Static))
	return s
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) { s.mux.ServeHTTP(w, r) }

const (
	metaFile = "meta.json"
	chatFile = "chat.json"
)

// editable lists the files the interface may read and overwrite.
var editable = map[string]string{
	"brief":      lecture.BriefFile,
	"research":   lecture.ResearchFile,
	"outline":    lecture.OutlineFile,
	"transcript": lecture.TranscriptFile,
	"review":     lecture.ReviewFile,
}

type meta struct {
	Topic   string    `json:"topic"`
	Created time.Time `json:"created"`
	// Auto says the lecture was started in one shot, without a planning chat.
	Auto bool `json:"auto,omitempty"`
	// Models is the lecture's own choice of models. Empty roles use the server's.
	Models models.Choice `json:"models,omitzero"`
}

type stepView struct {
	ID    string `json:"id"`
	State string `json:"state"` // done, running, failed, todo
	Done  int    `json:"done"`  // parts finished, when the step has parts
	Total int    `json:"total"`

	complete bool // the files on disk show the step is finished
}

type sectionView struct {
	Title  string `json:"title"`
	Target int    `json:"target"` // words budgeted in the outline
	Words  int    `json:"words"`  // words written in the transcript
}

type lectureView struct {
	Slug     string        `json:"slug"`
	Title    string        `json:"title"`
	Topic    string        `json:"topic"`
	Created  time.Time     `json:"created"`
	Stage    string        `json:"stage"`
	Minutes  int           `json:"minutes"`
	Words    int           `json:"words"`
	Sections []sectionView `json:"sections"`
	Steps    []stepView    `json:"steps"`
	Auto     bool          `json:"auto"`
	Audio    *audio.Info   `json:"audio"`
	// AudioStale says the transcript changed after the audio was rendered.
	AudioStale bool      `json:"audio_stale"`
	Job        *flow.Job `json:"job"`
	// Models is the lecture's own choice, and ModelsUsed is what each role
	// runs on once the server's settings fill the gaps.
	Models     models.Choice     `json:"models"`
	ModelsUsed models.Choice     `json:"models_used"`
	Chat       []llm.Message     `json:"chat,omitempty"`
	Files      map[string]string `json:"files,omitzero"`
}

var slugRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

func (s *Server) dir(slug string) lecture.Dir {
	return lecture.Dir(filepath.Join(s.cfg.DataDir, slug))
}

// lectureDir returns the directory for the request's slug, or writes a 404
// and returns false when the slug is malformed or has no directory.
func (s *Server) lectureDir(w http.ResponseWriter, r *http.Request) (string, lecture.Dir, bool) {
	slug := r.PathValue("slug")
	if slugRe.MatchString(slug) {
		if info, err := os.Stat(string(s.dir(slug))); err == nil && info.IsDir() {
			return slug, s.dir(slug), true
		}
	}
	httpError(w, http.StatusNotFound, "no such lecture")
	return "", "", false
}

// chatPipeline returns a pipeline for the planning chat of a lecture with
// the given choice of models.
func (s *Server) chatPipeline(dir lecture.Dir, choice models.Choice) (lecture.Pipeline, error) {
	p := lecture.Pipeline{Model: s.cfg.Model, Dir: dir, Log: io.Discard}
	if s.cfg.Models != nil {
		m, err := s.cfg.Models.Model(s.cfg.Models.Resolve(choice).Write)
		if err != nil {
			return p, err
		}
		p.Model = m
	}
	return p, nil
}

// checkModels returns the choice in canonical form, or an error if it names
// a model the server does not offer.
func (s *Server) checkModels(choice models.Choice) (models.Choice, error) {
	if s.cfg.Models == nil {
		if choice != (models.Choice{}) {
			return choice, errors.New("this server does not offer a choice of models")
		}
		return choice, nil
	}
	return s.cfg.Models.Check(choice)
}

type modelsView struct {
	// Default is the model each role uses when a lecture does not choose.
	Default models.Choice `json:"default"`
	Options []string      `json:"options"`
}

func (s *Server) handleModels(w http.ResponseWriter, r *http.Request) {
	v := modelsView{Options: []string{}}
	if s.cfg.Models != nil {
		v.Default, v.Options = s.cfg.Models.Resolve(models.Choice{}), s.cfg.Models.Offered()
	}
	writeJSON(w, v)
}

// handlePutModels saves the lecture's choice of models. Stages that have not
// started yet use it.
func (s *Server) handlePutModels(w http.ResponseWriter, r *http.Request) {
	slug, dir, ok := s.lectureDir(w, r)
	if !ok {
		return
	}
	var choice models.Choice
	if !decode(w, r, &choice) {
		return
	}
	choice, err := s.checkModels(choice)
	if err != nil {
		httpError(w, http.StatusBadRequest, err.Error())
		return
	}
	var m meta
	readJSON(dir.Path(metaFile), &m)
	m.Models = choice
	if err := writeJSONFile(dir.Path(metaFile), m); err != nil {
		httpError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, s.view(r.Context(), slug, true))
}

func readJSON(path string, v any) bool {
	data, err := os.ReadFile(path)
	return err == nil && json.Unmarshal(data, v) == nil
}

func writeJSONFile(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

// latestJob returns the lecture's latest run, or nil if it has none.
func (s *Server) latestJob(ctx context.Context, slug string) (*flow.Job, error) {
	// A run that started before the lecture was created belongs to a deleted
	// lecture that had the same slug.
	var m meta
	readJSON(s.dir(slug).Path(metaFile), &m)
	return s.cfg.Jobs.Job(ctx, slug, m.Created)
}

// job returns the lecture's latest run, or nil if it has none or the run
// cannot be read.
func (s *Server) job(ctx context.Context, slug string) *flow.Job {
	jb, err := s.latestJob(ctx, slug)
	if err != nil && ctx.Err() == nil {
		slog.Warn("reading the lecture's run", "slug", slug, "err", err)
	}
	return jb
}

// view builds the lecture's state from the files in its directory and its
// latest run.
func (s *Server) view(ctx context.Context, slug string, full bool) lectureView {
	return s.fileView(slug, full, s.job(ctx, slug))
}

// fileView builds the lecture's state from the files in its directory. The
// steps also show what jb, which may be nil, is doing.
func (s *Server) fileView(slug string, full bool, jb *flow.Job) lectureView {
	dir := s.dir(slug)
	v := lectureView{Slug: slug, Stage: "brief", Sections: []sectionView{}, Job: jb}
	var m meta
	if readJSON(dir.Path(metaFile), &m) {
		v.Topic, v.Created, v.Auto, v.Models = m.Topic, m.Created, m.Auto, m.Models
	} else if info, err := os.Stat(string(dir)); err == nil {
		v.Created = info.ModTime()
	}
	files := map[string]string{}
	for name, file := range editable {
		if data, err := os.ReadFile(dir.Path(file)); err == nil {
			files[name] = string(data)
		}
	}
	for _, stage := range []string{"brief", "research", "outline", "transcript"} {
		if _, ok := files[stage]; ok {
			v.Stage = stage
		}
	}
	v.Minutes = lecture.TargetMinutes(files["brief"])
	outline, transcript := lecture.ParseDoc(files["outline"]), lecture.ParseDoc(files["transcript"])
	for i, sec := range outline.Sections {
		sv := sectionView{Title: sec.Title, Target: sec.Words}
		if i < len(transcript.Sections) {
			sv.Title = transcript.Sections[i].Title
			sv.Words = len(strings.Fields(transcript.Sections[i].Body))
		}
		v.Sections = append(v.Sections, sv)
	}
	for i := len(outline.Sections); i < len(transcript.Sections); i++ {
		sec := transcript.Sections[i]
		v.Sections = append(v.Sections, sectionView{Title: sec.Title, Words: len(strings.Fields(sec.Body))})
	}
	v.Words = transcript.WordCount()
	for _, title := range []string{transcript.Title, outline.Title, lecture.ParseDoc(files["brief"]).Title, v.Topic, slug} {
		if title != "" {
			v.Title = title
			break
		}
	}
	if s.cfg.Models != nil {
		v.ModelsUsed = s.cfg.Models.Resolve(v.Models)
	}
	var info audio.Info
	if readJSON(dir.Path("audio/"+audio.InfoFile), &info) {
		v.Audio, v.Stage = &info, "audio"
	}
	if data, err := os.ReadFile(dir.Path(lecture.RevisionFile)); err == nil {
		files["revision"] = string(data)
	}
	drafted := 0
	for _, sec := range v.Sections {
		if sec.Words > 0 {
			drafted++
		}
	}
	if v.Audio != nil {
		rendered, err1 := os.Stat(dir.Path("audio/" + audio.InfoFile))
		written, err2 := os.Stat(dir.Path(lecture.TranscriptFile))
		v.AudioStale = err1 == nil && err2 == nil && rendered.ModTime().Before(written.ModTime())
	}
	v.Steps = steps(files, drafted, len(v.Sections), v.Audio, v.AudioStale, v.Job)
	if full {
		v.Files = files
		readJSON(dir.Path(chatFile), &v.Chat)
	}
	return v
}

// steps reports how far a lecture is through the pipeline, from its files and
// its latest job.
func steps(files map[string]string, drafted, sections int, info *audio.Info, stale bool, jb *flow.Job) []stepView {
	has := func(name string) bool { _, ok := files[name]; return ok }
	out := make([]stepView, len(flow.StepOrder))
	for i, id := range flow.StepOrder {
		st := stepView{ID: id, State: "todo"}
		switch id {
		case "draft":
			st.complete = has("transcript") && drafted > 0 && drafted >= sections
			if has("transcript") && !st.complete {
				st.Done, st.Total = drafted, sections
			}
		case "revise":
			st.complete = has("revision")
		case "render":
			st.complete = info != nil && info.Total > 0 && info.Rendered == info.Total && !stale
			if info != nil && info.Rendered < info.Total {
				st.Done, st.Total = info.Rendered, info.Total
			}
		default:
			st.complete = has(id)
		}
		if st.complete {
			st.State = "done"
		}
		if jb != nil && jb.Step == id {
			switch jb.Status {
			case "running":
				st.State = "running"
				if jb.Total > 0 {
					st.Done, st.Total = jb.Done, jb.Total
				}
			case "failed":
				st.State = "failed"
			}
		}
		out[i] = st
	}
	return out
}

func (s *Server) handleList(w http.ResponseWriter, r *http.Request) {
	entries, _ := os.ReadDir(s.cfg.DataDir)
	out := []lectureView{}
	for _, e := range entries {
		if e.IsDir() && slugRe.MatchString(e.Name()) {
			out = append(out, s.view(r.Context(), e.Name(), false))
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Created.After(out[j].Created) })
	writeJSON(w, out)
}

var nonSlug = regexp.MustCompile(`[^a-z0-9]+`)

func (s *Server) newSlug(topic string) string {
	base := strings.Trim(nonSlug.ReplaceAllString(strings.ToLower(topic), "-"), "-")
	if len(base) > 40 {
		base = strings.Trim(base[:40], "-")
	}
	if base == "" {
		base = "lecture"
	}
	slug := base
	for i := 2; ; i++ {
		if _, err := os.Stat(string(s.dir(slug))); errors.Is(err, fs.ErrNotExist) {
			return slug
		}
		slug = fmt.Sprintf("%s-%d", base, i)
	}
}

// handleCreate makes a lecture directory for a topic. It returns the planner's
// opening questions, or with auto it starts an auto run and asks nothing.
func (s *Server) handleCreate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Topic  string        `json:"topic"`
		Auto   bool          `json:"auto"`
		Models models.Choice `json:"models"`
	}
	if !decode(w, r, &req) {
		return
	}
	choice, err := s.checkModels(req.Models)
	if err != nil {
		httpError(w, http.StatusBadRequest, err.Error())
		return
	}
	req.Topic = strings.TrimSpace(req.Topic)
	if req.Topic == "" {
		httpError(w, http.StatusBadRequest, "a topic is required")
		return
	}
	msgs := []llm.Message{lecture.TopicMessage(req.Topic)}
	if !req.Auto {
		p, err := s.chatPipeline("", choice)
		if err != nil {
			httpError(w, http.StatusBadRequest, err.Error())
			return
		}
		reply, err := p.ChatReply(r.Context(), msgs)
		if err != nil {
			httpError(w, http.StatusBadGateway, err.Error())
			return
		}
		msgs = append(msgs, llm.Message{Role: "assistant", Content: reply})
	}
	slug := s.newSlug(req.Topic)
	dir := s.dir(slug)
	err = os.MkdirAll(string(dir), 0o755)
	if err == nil {
		err = writeJSONFile(dir.Path(metaFile), meta{Topic: req.Topic, Created: time.Now(), Auto: req.Auto, Models: choice})
	}
	if err == nil && !req.Auto {
		err = writeJSONFile(dir.Path(chatFile), msgs)
	}
	if err != nil {
		httpError(w, http.StatusInternalServerError, err.Error())
		return
	}
	if req.Auto {
		if err := s.start(r.Context(), flow.Request{Slug: slug, Stage: flow.Auto}); err != nil {
			httpError(w, http.StatusBadGateway, "the lecture was created, but its run could not start: "+err.Error())
			return
		}
	}
	writeJSON(w, s.view(r.Context(), slug, true))
}

// start begins a run for a lecture, filling in what the request needs from
// the server's configuration and the lecture's files.
func (s *Server) start(ctx context.Context, req flow.Request) error {
	req.Workers = s.cfg.Workers
	if req.Stage == flow.Auto || req.Stage == "brief" {
		req.Chat = s.chat(req.Slug)
	}
	return s.cfg.Jobs.Start(ctx, req)
}

// StepComplete reports whether the lecture's files show a pipeline step is finished.
func (s *Server) StepComplete(slug, id string) bool {
	for _, st := range s.fileView(slug, false, nil).Steps {
		if st.ID == id {
			return st.complete
		}
	}
	return false
}

func (s *Server) handleGet(w http.ResponseWriter, r *http.Request) {
	if slug, _, ok := s.lectureDir(w, r); ok {
		writeJSON(w, s.view(r.Context(), slug, true))
	}
}

// handleChat adds the user's message to the scoping conversation and returns
// the conversation with the planner's reply.
// handleDelete stops the lecture's job and removes the lecture's directory.
func (s *Server) handleDelete(w http.ResponseWriter, r *http.Request) {
	slug, dir, ok := s.lectureDir(w, r)
	if !ok {
		return
	}
	if err := s.cfg.Jobs.Stop(r.Context(), slug); err != nil {
		httpError(w, http.StatusBadGateway, "the lecture's run could not be stopped: "+err.Error())
		return
	}
	if err := os.RemoveAll(string(dir)); err != nil {
		httpError(w, http.StatusInternalServerError, err.Error())
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleChat(w http.ResponseWriter, r *http.Request) {
	slug, dir, ok := s.lectureDir(w, r)
	if !ok {
		return
	}
	var req struct {
		Message string `json:"message"`
	}
	if !decode(w, r, &req) {
		return
	}
	if req.Message = strings.TrimSpace(req.Message); req.Message == "" {
		httpError(w, http.StatusBadRequest, "a message is required")
		return
	}
	msgs := s.chat(slug)
	msgs = append(msgs, llm.Message{Role: "user", Content: req.Message})
	p, err := s.chatPipeline(dir, models.Load(string(dir)))
	if err != nil {
		httpError(w, http.StatusBadRequest, err.Error())
		return
	}
	reply, err := p.ChatReply(r.Context(), msgs)
	if err != nil {
		httpError(w, http.StatusBadGateway, err.Error())
		return
	}
	msgs = append(msgs, llm.Message{Role: "assistant", Content: reply})
	if err := writeJSONFile(dir.Path(chatFile), msgs); err != nil {
		httpError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, s.view(r.Context(), slug, true))
}

// chat returns the lecture's scoping conversation, or one made from its topic
// or slug when none was saved.
func (s *Server) chat(slug string) []llm.Message {
	var msgs []llm.Message
	if readJSON(s.dir(slug).Path(chatFile), &msgs) && len(msgs) > 0 {
		return msgs
	}
	v := s.fileView(slug, false, nil)
	topic := v.Topic
	if topic == "" {
		topic = v.Title
	}
	return []llm.Message{lecture.TopicMessage(topic)}
}

func (s *Server) handlePutFile(w http.ResponseWriter, r *http.Request) {
	slug, dir, ok := s.lectureDir(w, r)
	if !ok {
		return
	}
	file, known := editable[r.PathValue("name")]
	if !known {
		httpError(w, http.StatusNotFound, "no such file")
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<20))
	if err != nil {
		httpError(w, http.StatusBadRequest, err.Error())
		return
	}
	if err := dir.Write(file, string(body)); err != nil {
		httpError(w, http.StatusInternalServerError, err.Error())
		return
	}
	writeJSON(w, s.view(r.Context(), slug, true))
}

type runRequest struct {
	Stage   string `json:"stage"`
	Section int    `json:"section"` // redraft
	Note    string `json:"note"`    // redraft
	Fresh   bool   `json:"fresh"`   // draft: discard the transcript first
	Cached  bool   `json:"cached"`  // render: assemble only what is rendered
}

func (s *Server) handleRun(w http.ResponseWriter, r *http.Request) {
	slug, _, ok := s.lectureDir(w, r)
	if !ok {
		return
	}
	var req runRequest
	if !decode(w, r, &req) {
		return
	}
	if _, known := flow.StageStep[req.Stage]; !known && req.Stage != flow.Auto {
		httpError(w, http.StatusBadRequest, fmt.Sprintf("unknown stage %q", req.Stage))
		return
	}
	err := s.start(r.Context(), flow.Request{
		Slug: slug, Stage: req.Stage, Section: req.Section, Note: req.Note, Fresh: req.Fresh, Cached: req.Cached,
	})
	if errors.Is(err, flow.ErrRunning) {
		httpError(w, http.StatusConflict, err.Error())
		return
	}
	if err != nil {
		httpError(w, http.StatusBadGateway, "the stage could not start: "+err.Error())
		return
	}
	writeJSON(w, s.view(r.Context(), slug, false))
}

func (s *Server) handleCancel(w http.ResponseWriter, r *http.Request) {
	slug, _, ok := s.lectureDir(w, r)
	if !ok {
		return
	}
	if err := s.cfg.Jobs.Cancel(r.Context(), slug); err != nil {
		httpError(w, http.StatusBadGateway, "the run could not be stopped: "+err.Error())
		return
	}
	writeJSON(w, s.view(r.Context(), slug, false))
}

// handleEvents streams the lecture's job as server-sent events, one each
// time it changes.
func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	slug, _, ok := s.lectureDir(w, r)
	if !ok {
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		httpError(w, http.StatusInternalServerError, "streaming is not supported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	poll := time.NewTicker(time.Second)
	defer poll.Stop()
	var last []byte
	var sent time.Time
	for {
		// When the run cannot be read, the page keeps the job it was last sent.
		jb, err := s.latestJob(r.Context(), slug)
		data := last
		if err == nil {
			data, _ = json.Marshal(jb)
		}
		if changed := !bytes.Equal(data, last); changed || time.Since(sent) >= 20*time.Second {
			if changed {
				fmt.Fprintf(w, "data: %s\n\n", data)
				last = data
			} else {
				fmt.Fprint(w, ": keepalive\n\n")
			}
			flusher.Flush()
			sent = time.Now()
		}
		select {
		case <-r.Context().Done():
			return
		case <-poll.C:
		}
	}
}

func (s *Server) handleAudio(w http.ResponseWriter, r *http.Request) {
	slug, _, ok := s.lectureDir(w, r)
	if !ok {
		return
	}
	path, _, ok := s.audioPath(slug)
	if !ok {
		httpError(w, http.StatusNotFound, "no audio has been rendered")
		return
	}
	http.ServeFile(w, r, path)
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(v); err != nil {
		httpError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func httpError(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(map[string]string{"error": msg})
}
