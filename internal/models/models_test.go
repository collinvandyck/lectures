package models

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/collinvandyck/lectures/internal/chat"
	"github.com/collinvandyck/lectures/internal/claudecode"
	"github.com/collinvandyck/lectures/internal/llm"
)

type named string

func (n named) Generate(context.Context, llm.Prompt) (llm.Reply, error) {
	return llm.Reply{Text: string(n)}, nil
}

func fakeConfig(def Choice, options ...string) Config {
	return Config{
		Backends: map[string]Backend{
			"claude": func(m string) (llm.Model, error) { return named("claude:" + m), nil },
			"other":  func(m string) (llm.Model, error) { return named("other:" + m), nil },
		},
		Default: def,
		Options: options,
	}
}

// Resolve fills each role from the lecture, then the server's role, then the server's write model.
func TestResolve(t *testing.T) {
	c := fakeConfig(Choice{Write: "fable", Research: "other:searcher"})
	cases := []struct {
		name          string
		lecture, want Choice
	}{
		{"inherits", Choice{}, Choice{Write: "claude:fable", Research: "other:searcher", Review: "claude:fable"}},
		{"lecture write", Choice{Write: "other:w"}, Choice{Write: "other:w", Research: "other:searcher", Review: "claude:fable"}},
		{"lecture roles", Choice{Research: "claude:r", Review: "other:v"}, Choice{Write: "claude:fable", Research: "claude:r", Review: "other:v"}},
	}
	for _, tc := range cases {
		if got := c.Resolve(tc.lecture); got != tc.want {
			t.Errorf("%s: got %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

// Set builds a model for each role, and fails on a backend that does not exist.
func TestSet(t *testing.T) {
	c := fakeConfig(Choice{Write: "fable"})
	set, err := c.Set(Choice{Review: "other:critic"})
	if err != nil {
		t.Fatal(err)
	}
	if set.Write != named("claude:fable") || set.Research != named("claude:fable") || set.Review != named("other:critic") {
		t.Errorf("set = %+v", set)
	}
	if _, err := c.Set(Choice{Write: "nope:x"}); err == nil || !strings.Contains(err.Error(), "unknown backend") {
		t.Errorf("err = %v", err)
	}
	if _, err := c.Set(Choice{Write: "other:"}); err == nil {
		t.Error("a spec with no model name was accepted")
	}
}

// Check accepts only the models the server offers, and writes them in canonical form.
func TestCheck(t *testing.T) {
	c := fakeConfig(Choice{Write: "fable"}, "other:a", "other:a", "claude:fable")
	if got := c.Offered(); len(got) != 2 || got[0] != "claude:fable" || got[1] != "other:a" {
		t.Errorf("offered = %v", got)
	}
	got, err := c.Check(Choice{Write: "fable", Review: "other:a"})
	if err != nil || got != (Choice{Write: "claude:fable", Review: "other:a"}) {
		t.Errorf("got %+v, %v", got, err)
	}
	if _, err := c.Check(Choice{Research: "other:b"}); err == nil {
		t.Error("a model that is not offered was accepted")
	}
}

// Standard builds each backend, and reports a missing API key when the model is built.
func TestStandard(t *testing.T) {
	env := map[string]string{"OPENROUTER_API_KEY": "k"}
	c := Config{Backends: Standard(func(k string) string { return env[k] }, "medium")}
	m, err := c.Model("claude-fable-5-2")
	if err != nil || m != (claudecode.Model{Model: "claude-fable-5-2", Effort: "medium"}) {
		t.Errorf("claude: %+v, %v", m, err)
	}
	m, err = c.Model("openrouter:vendor/model:free")
	if or, ok := m.(chat.Model); err != nil || !ok || or.Model != "vendor/model:free" || or.Key != "k" || !or.OpenRouter {
		t.Errorf("openrouter: %+v, %v", m, err)
	}
	if _, err := c.Model("openai:gpt"); err == nil || !strings.Contains(err.Error(), "OPENAI_API_KEY") {
		t.Errorf("openai: err = %v", err)
	}
	if _, err := c.Model("codex:gpt"); err != nil {
		t.Errorf("codex: %v", err)
	}
	if _, err := c.Model("ollama:llama"); err != nil {
		t.Errorf("ollama: %v", err)
	}
}

// Load reads the choice from a lecture's meta.json, and is empty when there is none.
func TestLoad(t *testing.T) {
	dir := t.TempDir()
	if got := Load(dir); got != (Choice{}) {
		t.Errorf("got %+v", got)
	}
	os.WriteFile(filepath.Join(dir, MetaFile), []byte(`{"topic":"x","models":{"review":"other:a"}}`), 0o644)
	if got := Load(dir); got != (Choice{Review: "other:a"}) {
		t.Errorf("got %+v", got)
	}
}
