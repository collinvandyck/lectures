// Package codex generates text by running the Codex CLI in non-interactive
// mode, which uses whatever account the CLI is logged in with.
package codex

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/collinvandyck/lectures/internal/llm"
)

type Model struct {
	Model  string
	Effort string
	// Command is the CLI to run. It is codex when empty.
	Command string
}

type event struct {
	Type string `json:"type"`
	Item struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"item"`
	Usage struct {
		InputTokens  int `json:"input_tokens"`
		OutputTokens int `json:"output_tokens"`
	} `json:"usage"`
	Message string `json:"message"`
	Error   struct {
		Message string `json:"message"`
	} `json:"error"`
}

// Generate runs one CLI invocation in an empty directory with a read-only
// sandbox and the user's configuration ignored. The system prompt replaces
// the CLI's built-in instructions. Web search results are cited in the reply
// text; Reply.Sources is left empty.
func (m Model) Generate(ctx context.Context, p llm.Prompt) (llm.Reply, error) {
	dir, err := os.MkdirTemp("", "lectures-codex-")
	if err != nil {
		return llm.Reply{}, err
	}
	defer os.RemoveAll(dir)
	work := filepath.Join(dir, "work")
	if err := os.Mkdir(work, 0o755); err != nil {
		return llm.Reply{}, err
	}
	search := "disabled"
	if p.WebSearch {
		search = "live"
	}
	args := []string{"exec",
		"--model", m.Model,
		"--sandbox", "read-only",
		"--skip-git-repo-check",
		"--ephemeral",
		"--ignore-user-config",
		"--ignore-rules",
		"--json",
		"-c", "web_search=" + quote(search),
	}
	if p.System != "" {
		instructions := filepath.Join(dir, "instructions.md")
		if err := os.WriteFile(instructions, []byte(p.System), 0o600); err != nil {
			return llm.Reply{}, err
		}
		args = append(args, "-c", "model_instructions_file="+quote(instructions))
	}
	if m.Effort != "" {
		args = append(args, "-c", "model_reasoning_effort="+quote(m.Effort))
	}
	args = append(args, "-")
	name := m.Command
	if name == "" {
		name = "codex"
	}
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = work
	cmd.Stdin = strings.NewReader(llm.Flatten(p.Messages))
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	runErr := cmd.Run()

	var reply llm.Reply
	var failure string
	lines := bufio.NewScanner(&stdout)
	lines.Buffer(nil, 64<<20)
	for lines.Scan() {
		var ev event
		if json.Unmarshal(lines.Bytes(), &ev) != nil {
			continue
		}
		switch ev.Type {
		case "item.completed":
			// The last agent message is the answer. Earlier ones are commentary between tool calls.
			if ev.Item.Type == "agent_message" {
				reply.Text = ev.Item.Text
			}
		case "turn.completed":
			reply.InputTokens += ev.Usage.InputTokens
			reply.OutputTokens += ev.Usage.OutputTokens
		case "turn.failed":
			failure = ev.Error.Message
		case "error":
			failure = ev.Message
		}
	}
	switch {
	case failure != "":
		return reply, fmt.Errorf("codex: %s", tail(failure))
	case runErr != nil:
		return reply, fmt.Errorf("codex: %w: %s", runErr, tail(stderr.String()))
	case strings.TrimSpace(reply.Text) == "":
		return reply, fmt.Errorf("codex: empty reply")
	}
	return reply, nil
}

// quote writes s as a TOML string, which is how -c values are parsed.
func quote(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func tail(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 600 {
		return "..." + s[len(s)-600:]
	}
	return s
}
