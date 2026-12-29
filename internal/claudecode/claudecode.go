// Package claudecode generates text by running the Claude Code CLI in print
// mode, which uses whatever account the CLI is logged in with.
package claudecode

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/collinvandyck/lectures/internal/llm"
)

type Model struct {
	Model  string
	Effort string
}

type result struct {
	IsError bool   `json:"is_error"`
	Result  string `json:"result"`
	Usage   struct {
		InputTokens         int `json:"input_tokens"`
		CacheCreationTokens int `json:"cache_creation_input_tokens"`
		CacheReadTokens     int `json:"cache_read_input_tokens"`
		OutputTokens        int `json:"output_tokens"`
	} `json:"usage"`
}

// Generate runs one CLI invocation in an empty directory with user settings
// excluded, so no CLAUDE.md, hooks, or MCP servers reach the model. Web search
// results are cited in the reply text; Reply.Sources is left empty.
func (m Model) Generate(ctx context.Context, p llm.Prompt) (llm.Reply, error) {
	dir, err := os.MkdirTemp("", "lectures-claude-")
	if err != nil {
		return llm.Reply{}, err
	}
	defer os.RemoveAll(dir)

	args := []string{"-p",
		"--model", m.Model,
		"--system-prompt", p.System,
		"--setting-sources", "project",
		"--strict-mcp-config",
		"--no-session-persistence",
		"--output-format", "json",
	}
	if m.Effort != "" {
		args = append(args, "--effort", m.Effort)
	}
	if p.WebSearch {
		args = append(args, "--tools", "WebSearch,WebFetch", "--allowedTools", "WebSearch,WebFetch")
	} else {
		args = append(args, "--tools", "")
	}
	cmd := exec.CommandContext(ctx, "claude", args...)
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(llm.Flatten(p.Messages))
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	runErr := cmd.Run()

	var res result
	if err := json.Unmarshal(stdout.Bytes(), &res); err != nil {
		if runErr != nil {
			return llm.Reply{}, fmt.Errorf("claude: %w: %s", runErr, tail(stderr.String()+stdout.String()))
		}
		return llm.Reply{}, fmt.Errorf("claude: unreadable output: %s", tail(stdout.String()))
	}
	reply := llm.Reply{
		Text:         res.Result,
		InputTokens:  res.Usage.InputTokens + res.Usage.CacheCreationTokens + res.Usage.CacheReadTokens,
		OutputTokens: res.Usage.OutputTokens,
	}
	if res.IsError || runErr != nil {
		return reply, fmt.Errorf("claude: %s", tail(res.Result))
	}
	if strings.TrimSpace(reply.Text) == "" {
		return reply, fmt.Errorf("claude: empty reply")
	}
	return reply, nil
}

func tail(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 600 {
		return "..." + s[len(s)-600:]
	}
	return s
}
