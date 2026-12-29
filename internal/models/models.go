// Package models chooses which text model does each part of a lecture, from
// the server's settings and the lecture's own.
package models

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/collinvandyck/lectures/internal/chat"
	"github.com/collinvandyck/lectures/internal/claudecode"
	"github.com/collinvandyck/lectures/internal/codex"
	"github.com/collinvandyck/lectures/internal/llm"
)

// Choice names a model for each role as backend:model, such as
// claude:claude-fable-5-2. An empty role inherits. In the server's choice,
// research and review inherit from write. In a lecture's choice, each role
// inherits the server's model for that role.
type Choice struct {
	// Write plans, outlines, drafts, and revises the lecture.
	Write string `json:"write,omitempty"`
	// Research searches the web and writes the research notes.
	Research string `json:"research,omitempty"`
	// Review writes the editor's report on the transcript.
	Review string `json:"review,omitempty"`
}

// Set is the model for each role, ready to use.
type Set struct {
	Write, Research, Review llm.Model
}

// Backend builds the model with the given name on one provider.
type Backend func(model string) (llm.Model, error)

type Config struct {
	Backends map[string]Backend
	// Default is the server's choice. Its Write must be set.
	Default Choice
	// Options are the models a lecture may choose from, besides the defaults.
	Options []string
}

// Standard returns the built-in backends. They read API keys and addresses
// from env when a model is built, so a backend that is never chosen needs
// no settings.
func Standard(env func(string) string, effort string) map[string]Backend {
	key := func(name string) (string, error) {
		if v := env(name); v != "" {
			return v, nil
		}
		return "", fmt.Errorf("%s is not set", name)
	}
	return map[string]Backend{
		"claude": func(model string) (llm.Model, error) {
			return claudecode.Model{Model: model, Effort: effort}, nil
		},
		"codex": func(model string) (llm.Model, error) {
			return codex.Model{Model: model, Effort: effort}, nil
		},
		"openrouter": func(model string) (llm.Model, error) {
			k, err := key("OPENROUTER_API_KEY")
			return chat.Model{URL: "https://openrouter.ai/api/v1", Key: k, Model: model, Effort: effort, OpenRouter: true}, err
		},
		"openai": func(model string) (llm.Model, error) {
			k, err := key("OPENAI_API_KEY")
			return chat.Model{URL: "https://api.openai.com/v1", Key: k, Model: model}, err
		},
		"ollama": func(model string) (llm.Model, error) {
			url := env("OLLAMA_URL")
			if url == "" {
				url = "http://127.0.0.1:11434/v1"
			}
			return chat.Model{URL: url, Model: model}, nil
		},
	}
}

// Canonical returns spec in its backend:model form. A name with no backend is
// a Claude model.
func Canonical(spec string) string {
	spec = strings.TrimSpace(spec)
	if spec == "" || strings.Contains(spec, ":") {
		return spec
	}
	return "claude:" + spec
}

// Model builds the model that spec names.
func (c Config) Model(spec string) (llm.Model, error) {
	backend, name, _ := strings.Cut(Canonical(spec), ":")
	build, ok := c.Backends[backend]
	if !ok {
		known := make([]string, 0, len(c.Backends))
		for b := range c.Backends {
			known = append(known, b)
		}
		sort.Strings(known)
		return nil, fmt.Errorf("model %q: unknown backend %q (the backends are %s)", spec, backend, strings.Join(known, ", "))
	}
	if name == "" {
		return nil, fmt.Errorf("model %q: the model's name is missing", spec)
	}
	m, err := build(name)
	if err != nil {
		return nil, fmt.Errorf("model %q: %w", spec, err)
	}
	return m, nil
}

// Resolve returns the model each role uses for a lecture with the given
// choice, with every role filled in.
func (c Config) Resolve(lecture Choice) Choice {
	pick := func(specs ...string) string {
		for _, s := range specs {
			if s != "" {
				return Canonical(s)
			}
		}
		return ""
	}
	return Choice{
		Write:    pick(lecture.Write, c.Default.Write),
		Research: pick(lecture.Research, c.Default.Research, c.Default.Write),
		Review:   pick(lecture.Review, c.Default.Review, c.Default.Write),
	}
}

// Set builds the models for a lecture with the given choice.
func (c Config) Set(lecture Choice) (Set, error) {
	r := c.Resolve(lecture)
	var set Set
	var err error
	if set.Write, err = c.Model(r.Write); err != nil {
		return set, err
	}
	if set.Research, err = c.Model(r.Research); err != nil {
		return set, err
	}
	set.Review, err = c.Model(r.Review)
	return set, err
}

// Offered lists the models a lecture may choose: the server's defaults
// followed by Options, without repeats.
func (c Config) Offered() []string {
	var out []string
	for _, s := range append([]string{c.Default.Write, c.Default.Research, c.Default.Review}, c.Options...) {
		if s = Canonical(s); s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

// Check returns the lecture's choice in canonical form, or an error if it
// names a model the server does not offer.
func (c Config) Check(lecture Choice) (Choice, error) {
	offered := c.Offered()
	out := Choice{Write: Canonical(lecture.Write), Research: Canonical(lecture.Research), Review: Canonical(lecture.Review)}
	for _, s := range []string{out.Write, out.Research, out.Review} {
		if s != "" && !slices.Contains(offered, s) {
			return Choice{}, fmt.Errorf("model %q is not one this server offers", s)
		}
	}
	return out, nil
}

// MetaFile is the file in a lecture's directory that holds its choice, under
// the "models" key.
const MetaFile = "meta.json"

// Load returns the choice saved in the lecture directory, which is empty if
// the lecture has none.
func Load(dir string) Choice {
	var meta struct {
		Models Choice `json:"models"`
	}
	if data, err := os.ReadFile(filepath.Join(dir, MetaFile)); err == nil {
		json.Unmarshal(data, &meta)
	}
	return meta.Models
}
