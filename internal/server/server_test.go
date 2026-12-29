package server

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/collinvandyck/lectures/internal/flow"
	"github.com/collinvandyck/lectures/internal/flow/flowtest"
	"github.com/collinvandyck/lectures/internal/lecture"
	"github.com/collinvandyck/lectures/internal/llm"
	"github.com/collinvandyck/lectures/internal/models"
)

// fakeModel answers each stage's prompt with something that stage can use.
type fakeModel struct{ calls atomic.Int64 }

func (f *fakeModel) Generate(_ context.Context, p llm.Prompt) (llm.Reply, error) {
	n := f.calls.Add(1)
	ask := p.Messages[len(p.Messages)-1].Content
	switch {
	case strings.Contains(ask, "so the target is"):
		return llm.Reply{Text: "# A Title\n\n## 1. One (~50 words)\n- a\n\n## 2. Two (~50 words)\n- b\n"}, nil
	case strings.Contains(p.System, "Write the brief for"):
		return llm.Reply{Text: "# A Title\n\nTarget length: 5 minutes\n"}, nil
	case strings.Contains(p.System, "UNCHANGED"):
		return llm.Reply{Text: "UNCHANGED"}, nil
	}
	return llm.Reply{Text: fmt.Sprintf("reply %d", n)}, nil
}

// fakeSpeaker returns a tenth of a second of silence for any text.
type fakeSpeaker struct{}

func (fakeSpeaker) Speak(context.Context, string) ([]byte, error) { return make([]byte, 4800), nil }
func (fakeSpeaker) Fingerprint() string                           { return "fake" }

// newServerIn serves lectures from dir. Their stages run as workflows in the
// Temporal SDK's test environment.
func newServerIn(t *testing.T, dir string) *httptest.Server {
	t.Helper()
	model := &fakeModel{}
	acts := &flow.Activities{DataDir: dir, Model: model, Speaker: fakeSpeaker{}, MaxChars: 1500}
	app := New(Config{
		DataDir: dir, Model: model, Jobs: &flowtest.Runner{Activities: acts}, Workers: 1, Static: fstest.MapFS{},
	})
	acts.Complete = app.StepComplete
	srv := httptest.NewServer(app)
	t.Cleanup(srv.Close)
	return srv
}

func newTestServer(t *testing.T) (*httptest.Server, string) {
	t.Helper()
	dir := t.TempDir()
	return newServerIn(t, dir), dir
}

// waitForJob polls the lecture until its job is no longer running.
func waitForJob(t *testing.T, url string) lectureView {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		var l lectureView
		call(t, "GET", url, nil, &l)
		if l.Job != nil && l.Job.Status != "running" {
			return l
		}
		if time.Now().After(deadline) {
			t.Fatalf("the job did not finish: %+v", l.Job)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Tests that an auto lecture runs every step from the topic to the audio with no further requests.
func TestAutoLecture(t *testing.T) {
	srv, dir := newTestServer(t)
	var l lectureView
	if code := call(t, "POST", srv.URL+"/api/lectures", map[string]any{"topic": "Tides", "auto": true}, &l); code != 200 {
		t.Fatalf("create: status %d", code)
	}
	if !l.Auto || len(l.Chat) != 0 || l.Job == nil || l.Job.Stage != "auto" {
		t.Fatalf("unexpected lecture after create: %+v", l)
	}
	l = waitForJob(t, srv.URL+"/api/lectures/"+l.Slug)
	if l.Job.Status != "done" {
		t.Fatalf("auto run: %s: %s", l.Job.Status, l.Job.Error)
	}
	for _, st := range l.Steps {
		if st.State != "done" {
			t.Errorf("step %s is %s, want done", st.ID, st.State)
		}
	}
	if l.Audio == nil || l.Audio.Rendered != l.Audio.Total || len(l.Sections) != 2 || l.Files["revision"] == "" {
		t.Errorf("unexpected finished lecture: audio=%+v sections=%d", l.Audio, len(l.Sections))
	}
	var m meta
	if !readJSON(filepath.Join(dir, l.Slug, metaFile), &m) || !m.Auto {
		t.Errorf("meta after the run = %+v", m)
	}
}

// Tests that an auto run skips the steps whose files are already written.
func TestAutoSkipsFinishedSteps(t *testing.T) {
	dir := t.TempDir()
	ld := lecture.Dir(filepath.Join(dir, "tides"))
	ld.Write(lecture.BriefFile, "# Kept Title\n\nTarget length: 5 minutes\n")
	writeJSONFile(ld.Path(metaFile), meta{Topic: "Tides"})
	srv := newServerIn(t, dir)
	url := srv.URL + "/api/lectures/tides"
	if code := call(t, "POST", url+"/run", map[string]string{"stage": "auto"}, nil); code != 200 {
		t.Fatalf("run: status %d", code)
	}
	l := waitForJob(t, url)
	if l.Job.Status != "done" || l.Audio == nil {
		t.Fatalf("auto run: %+v", l.Job)
	}
	if brief := l.Files["brief"]; !strings.Contains(brief, "Kept Title") {
		t.Errorf("the finished brief step ran again: %q", brief)
	}
}

// Tests that a stage which cannot run fails with the reason, and names the step that failed.
func TestStageFails(t *testing.T) {
	srv, _ := newTestServer(t)
	var l lectureView
	call(t, "POST", srv.URL+"/api/lectures", map[string]string{"topic": "Tides"}, &l)
	url := srv.URL + "/api/lectures/" + l.Slug
	if code := call(t, "POST", url+"/run", map[string]string{"stage": "outline"}, nil); code != 200 {
		t.Fatalf("run: status %d", code)
	}
	l = waitForJob(t, url)
	if l.Job.Status != "failed" || l.Job.Step != "outline" || !strings.Contains(l.Job.Error, "brief.md does not exist yet") {
		t.Fatalf("job = %+v", l.Job)
	}
	if code := call(t, "POST", url+"/run", map[string]string{"stage": "nope"}, nil); code != 400 {
		t.Errorf("unknown stage: status %d, want 400", code)
	}
}

func call(t *testing.T, method, url string, body any, out any) int {
	t.Helper()
	var buf bytes.Buffer
	if s, ok := body.(string); ok {
		buf.WriteString(s)
	} else if body != nil {
		json.NewEncoder(&buf).Encode(body)
	}
	req, _ := http.NewRequest(method, url, &buf)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if out != nil {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			t.Fatalf("%s %s: decode: %v", method, url, err)
		}
	}
	return resp.StatusCode
}

// Tests planning a lecture through the API: create, chat, write the brief, then edit it.
func TestPlanLecture(t *testing.T) {
	srv, dir := newTestServer(t)
	var l lectureView
	if code := call(t, "POST", srv.URL+"/api/lectures", map[string]string{"topic": "The Tides & the Moon!"}, &l); code != 200 {
		t.Fatalf("create: status %d", code)
	}
	if l.Slug != "the-tides-the-moon" || len(l.Chat) != 2 || l.Chat[1].Role != "assistant" {
		t.Fatalf("unexpected lecture after create: %+v", l)
	}
	if l.Files == nil {
		t.Fatal("a lecture with no files yet must still include an empty files object")
	}
	base := srv.URL + "/api/lectures/" + l.Slug
	call(t, "POST", base+"/chat", map[string]string{"message": "mostly the moon"}, &l)
	if len(l.Chat) != 4 || l.Chat[2].Content != "mostly the moon" {
		t.Fatalf("unexpected chat: %+v", l.Chat)
	}

	if code := call(t, "POST", base+"/run", map[string]string{"stage": "brief"}, nil); code != 200 {
		t.Fatalf("run: status %d", code)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		call(t, "GET", base, nil, &l)
		if l.Job != nil && l.Job.Status != "running" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the brief job did not finish")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if l.Job.Status != "done" || l.Title != "A Title" || l.Minutes != 5 {
		t.Fatalf("unexpected lecture after brief: status=%s title=%q minutes=%d", l.Job.Status, l.Title, l.Minutes)
	}

	call(t, "PUT", base+"/files/brief", "# Edited\n\nTarget length: 9 minutes\n", &l)
	if l.Title != "Edited" || l.Minutes != 9 {
		t.Fatalf("edit was not applied: %+v", l)
	}
	if code := call(t, "PUT", base+"/files/meta", "x", nil); code != 404 {
		t.Fatalf("writing an unknown file: status %d, want 404", code)
	}
	var list []lectureView
	call(t, "GET", srv.URL+"/api/lectures", nil, &list)
	if len(list) != 1 || list[0].Files != nil {
		t.Fatalf("unexpected list: %+v", list)
	}
	if _, err := os.Stat(filepath.Join(dir, l.Slug, "brief.md")); err != nil {
		t.Fatal(err)
	}
}

// Tests that deleting a lecture stops its run and removes its files.
func TestDeleteLecture(t *testing.T) {
	srv, dir := newTestServer(t)
	var l lectureView
	call(t, "POST", srv.URL+"/api/lectures", map[string]any{"topic": "Why the sky is dark at night", "auto": true}, &l)
	url := srv.URL + "/api/lectures/" + l.Slug
	if code := call(t, "DELETE", url, nil, nil); code != 204 {
		t.Fatalf("delete: status %d, want 204", code)
	}
	if _, err := os.Stat(filepath.Join(dir, l.Slug)); !os.IsNotExist(err) {
		t.Fatalf("the lecture's directory is still there: %v", err)
	}
	if code := call(t, "GET", url, nil, nil); code != 404 {
		t.Errorf("get after delete: status %d, want 404", code)
	}
	var list []lectureView
	call(t, "GET", srv.URL+"/api/lectures", nil, &list)
	if len(list) != 0 {
		t.Errorf("the list still has %d lectures", len(list))
	}
	if code := call(t, "DELETE", url, nil, nil); code != 404 {
		t.Errorf("second delete: status %d, want 404", code)
	}
}

// Tests that the podcast feed lists a finished lecture and serves its audio.
func TestFeed(t *testing.T) {
	srv, _ := newTestServer(t)
	var feed struct {
		Items []struct {
			Title     string `xml:"title"`
			Duration  int    `xml:"duration"`
			Enclosure struct {
				URL    string `xml:"url,attr"`
				Length int64  `xml:"length,attr"`
			} `xml:"enclosure"`
		} `xml:"channel>item"`
	}
	fetch := func() {
		t.Helper()
		resp, err := http.Get(srv.URL + "/feed.xml")
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		feed.Items = nil
		if err := xml.NewDecoder(resp.Body).Decode(&feed); err != nil {
			t.Fatal(err)
		}
	}
	var planned lectureView
	call(t, "POST", srv.URL+"/api/lectures", map[string]any{"topic": "A lecture with no audio yet"}, &planned)
	if fetch(); len(feed.Items) != 0 {
		t.Fatalf("a lecture without audio is in the feed: %+v", feed.Items)
	}

	var l lectureView
	call(t, "POST", srv.URL+"/api/lectures", map[string]any{"topic": "Why the sky is dark at night", "auto": true}, &l)
	l = waitForJob(t, srv.URL+"/api/lectures/"+l.Slug)
	if fetch(); len(feed.Items) != 1 {
		t.Fatalf("the feed has %d episodes, want 1", len(feed.Items))
	}
	ep := feed.Items[0]
	if ep.Title != l.Title || ep.Enclosure.URL != srv.URL+"/feed/"+l.Slug+".mp3" {
		t.Errorf("unexpected episode: %+v", ep)
	}
	resp, err := http.Get(ep.Enclosure.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 || resp.ContentLength != ep.Enclosure.Length {
		t.Errorf("audio: status %d, %d bytes, want 200 and %d bytes", resp.StatusCode, resp.ContentLength, ep.Enclosure.Length)
	}
	if code := call(t, "GET", srv.URL+"/feed/nope.mp3", nil, nil); code != 404 {
		t.Errorf("missing audio: status %d, want 404", code)
	}
}

// Tests that a lecture can choose its models from those the server offers, and that each role runs on its model.
func TestLectureModels(t *testing.T) {
	dir := t.TempDir()
	var asked sync.Map // backend:model -> a system prompt it was sent
	backend := func(name string) models.Backend {
		return func(model string) (llm.Model, error) {
			return recorder{inner: &fakeModel{}, note: func(system string) { asked.Store(name+":"+model, system) }}, nil
		}
	}
	cfg := &models.Config{
		Backends: map[string]models.Backend{"claude": backend("claude"), "other": backend("other")},
		Default:  models.Choice{Write: "fable"},
		Options:  []string{"other:searcher", "other:critic"},
	}
	acts := &flow.Activities{DataDir: dir, Speaker: fakeSpeaker{}, MaxChars: 1500, Models: func(slug string) (models.Set, error) {
		return cfg.Set(models.Load(filepath.Join(dir, slug)))
	}}
	app := New(Config{DataDir: dir, Models: cfg, Jobs: &flowtest.Runner{Activities: acts}, Workers: 1, Static: fstest.MapFS{}})
	acts.Complete = app.StepComplete
	srv := httptest.NewServer(app)
	t.Cleanup(srv.Close)

	var offered modelsView
	call(t, "GET", srv.URL+"/api/models", nil, &offered)
	if offered.Default.Review != "claude:fable" || len(offered.Options) != 3 {
		t.Fatalf("offered = %+v", offered)
	}
	body := map[string]any{"topic": "Why the sky is dark at night", "auto": true, "models": map[string]string{"research": "other:nope"}}
	if code := call(t, "POST", srv.URL+"/api/lectures", body, nil); code != 400 {
		t.Fatalf("a model that is not offered: status %d, want 400", code)
	}

	body["models"] = map[string]string{"research": "other:searcher"}
	var l lectureView
	call(t, "POST", srv.URL+"/api/lectures", body, &l)
	want := models.Choice{Write: "claude:fable", Research: "other:searcher", Review: "claude:fable"}
	if l.ModelsUsed != want || l.Models != (models.Choice{Research: "other:searcher"}) {
		t.Fatalf("models = %+v, used = %+v", l.Models, l.ModelsUsed)
	}
	url := srv.URL + "/api/lectures/" + l.Slug
	if l = waitForJob(t, url); l.Job.Status != "done" {
		t.Fatalf("job = %+v", l.Job)
	}
	if _, ok := asked.Load("other:searcher"); !ok {
		t.Error("the research model was never asked")
	}
	if _, ok := asked.Load("claude:fable"); !ok {
		t.Error("the writing model was never asked")
	}

	if code := call(t, "PUT", url+"/models", map[string]string{"review": "other:critic"}, &l); code != 200 {
		t.Fatalf("put models: status %d", code)
	}
	if l.ModelsUsed.Review != "other:critic" || l.ModelsUsed.Research != "claude:fable" {
		t.Errorf("used = %+v", l.ModelsUsed)
	}
	call(t, "POST", url+"/run", map[string]any{"stage": "review"}, nil)
	waitForJob(t, url)
	if _, ok := asked.Load("other:critic"); !ok {
		t.Error("the review model was never asked")
	}
}

// recorder notes the system prompt of each request before passing it on.
type recorder struct {
	inner llm.Model
	note  func(system string)
}

func (r recorder) Generate(ctx context.Context, p llm.Prompt) (llm.Reply, error) {
	r.note(p.System)
	return r.inner.Generate(ctx, p)
}

// Tests that slugs which could escape the data directory are rejected.
func TestRejectsBadSlugs(t *testing.T) {
	srv, _ := newTestServer(t)
	for _, slug := range []string{"..", "..%2f..%2fetc", "UPPER", "nope"} {
		if code := call(t, "GET", srv.URL+"/api/lectures/"+slug, nil, nil); code != 404 {
			t.Errorf("slug %q: status %d, want 404", slug, code)
		}
	}
}
