package server

import (
	"encoding/xml"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/collinvandyck/lectures/internal/audio"
)

type rss struct {
	XMLName xml.Name `xml:"rss"`
	Version string   `xml:"version,attr"`
	Itunes  string   `xml:"xmlns:itunes,attr"`
	Channel channel  `xml:"channel"`
}

type channel struct {
	Title       string `xml:"title"`
	Link        string `xml:"link"`
	Description string `xml:"description"`
	Language    string `xml:"language"`
	Author      string `xml:"itunes:author"`
	Explicit    string `xml:"itunes:explicit"`
	Block       string `xml:"itunes:block"`
	Items       []item `xml:"item"`
}

type item struct {
	Title       string    `xml:"title"`
	Link        string    `xml:"link"`
	GUID        guid      `xml:"guid"`
	PubDate     string    `xml:"pubDate"`
	Description string    `xml:"description"`
	Duration    int       `xml:"itunes:duration"`
	Enclosure   enclosure `xml:"enclosure"`

	published time.Time
}

type guid struct {
	Value     string `xml:",chardata"`
	PermaLink bool   `xml:"isPermaLink,attr"`
}

type enclosure struct {
	URL    string `xml:"url,attr"`
	Length int64  `xml:"length,attr"`
	Type   string `xml:"type,attr"`
}

// baseURL returns the address podcast apps should use to reach the server:
// the configured public URL, or else the address the request was sent to.
func (s *Server) baseURL(r *http.Request) string {
	if s.cfg.PublicURL != "" {
		return strings.TrimRight(s.cfg.PublicURL, "/")
	}
	scheme := "http"
	if r.TLS != nil || r.Header.Get("X-Forwarded-Proto") == "https" {
		scheme = "https"
	}
	return scheme + "://" + r.Host
}

// audioPath returns the path of the lecture's rendered audio and its info, or
// false if nothing has been rendered.
func (s *Server) audioPath(slug string) (string, audio.Info, bool) {
	dir := s.dir(slug)
	var info audio.Info
	if !readJSON(dir.Path("audio/"+audio.InfoFile), &info) {
		return "", info, false
	}
	return dir.Path("audio/" + filepath.Base(info.File)), info, true
}

// handleFeed serves a podcast feed with one episode for each lecture whose
// audio is complete, newest first.
func (s *Server) handleFeed(w http.ResponseWriter, r *http.Request) {
	base := s.baseURL(r)
	ch := channel{
		Title:       "Lectures",
		Link:        base + "/",
		Description: "Long-form lectures, written and narrated to order.",
		Language:    "en",
		Author:      "Lectures",
		Explicit:    "false",
		Block:       "Yes",
	}
	entries, _ := os.ReadDir(s.cfg.DataDir)
	for _, e := range entries {
		slug := e.Name()
		if !e.IsDir() || !slugRe.MatchString(slug) {
			continue
		}
		path, info, ok := s.audioPath(slug)
		if !ok || info.Rendered < info.Total {
			continue
		}
		stat, err := os.Stat(path)
		if err != nil {
			continue
		}
		v := s.fileView(slug, false, nil)
		desc := v.Topic
		if len(info.Chapters) > 0 {
			var b strings.Builder
			b.WriteString(desc)
			b.WriteString("\n\nSections:\n")
			for i, c := range info.Chapters {
				fmt.Fprintf(&b, "%d. %s (%s)\n", i+1, c.Title, clock(c.Seconds))
			}
			desc = strings.TrimSpace(b.String())
		}
		ch.Items = append(ch.Items, item{
			Title:       v.Title,
			Link:        base + "/#/l/" + slug,
			GUID:        guid{Value: "lecture:" + slug},
			PubDate:     stat.ModTime().UTC().Format(time.RFC1123Z),
			Description: desc,
			Duration:    int(info.Seconds + 0.5),
			Enclosure:   enclosure{URL: base + "/feed/" + slug + ".mp3", Length: stat.Size(), Type: "audio/mpeg"},
			published:   stat.ModTime(),
		})
	}
	sort.Slice(ch.Items, func(i, j int) bool { return ch.Items[i].published.After(ch.Items[j].published) })

	w.Header().Set("Content-Type", "application/rss+xml; charset=utf-8")
	fmt.Fprint(w, xml.Header)
	enc := xml.NewEncoder(w)
	enc.Indent("", "  ")
	enc.Encode(rss{Version: "2.0", Itunes: "http://www.itunes.com/dtds/podcast-1.0.dtd", Channel: ch})
}

// handleFeedAudio serves a lecture's audio at /feed/<slug>.mp3.
func (s *Server) handleFeedAudio(w http.ResponseWriter, r *http.Request) {
	slug, ok := strings.CutSuffix(r.PathValue("file"), ".mp3")
	if ok && slugRe.MatchString(slug) {
		if path, _, ok := s.audioPath(slug); ok {
			http.ServeFile(w, r, path)
			return
		}
	}
	http.NotFound(w, r)
}

// clock formats seconds as m:ss, or h:mm:ss from an hour up.
func clock(seconds float64) string {
	t := int(seconds + 0.5)
	if t >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", t/3600, t/60%60, t%60)
	}
	return fmt.Sprintf("%d:%02d", t/60, t%60)
}
