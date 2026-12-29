package codex

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/collinvandyck/lectures/internal/llm"
)

// fakeCLI writes a script that records its arguments, stdin, and the
// instructions file it was given, then prints the given output and exits
// with the given status.
func fakeCLI(t *testing.T, output string, status string) (command, record string) {
	t.Helper()
	dir := t.TempDir()
	record = filepath.Join(dir, "record")
	command = filepath.Join(dir, "codex")
	script := `#!/bin/sh
printf '%s\n' "$@" > "` + record + `.args"
cat > "` + record + `.stdin"
for a in "$@"; do
  case "$a" in model_instructions_file=*) f=${a#model_instructions_file=\"}; cat "${f%\"}" > "` + record + `.system";; esac
done
cat <<'OUT'
` + output + `
OUT
exit ` + status + "\n"
	if err := os.WriteFile(command, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return command, record
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// Generate passes the prompt on stdin and the system prompt as the instructions file, and returns the last agent message.
func TestGenerate(t *testing.T) {
	command, record := fakeCLI(t, `{"type":"thread.started"}
{"type":"item.completed","item":{"type":"agent_message","text":"Searching."}}
{"type":"item.completed","item":{"type":"web_search","text":"ignored"}}
{"type":"item.completed","item":{"type":"agent_message","text":"The notes."}}
{"type":"turn.completed","usage":{"input_tokens":100,"output_tokens":20}}`, "0")
	m := Model{Model: "gpt-x", Effort: "medium", Command: command}
	reply, err := m.Generate(context.Background(), llm.Prompt{System: "be a researcher", Messages: llm.User("the brief"), WebSearch: true})
	if err != nil {
		t.Fatal(err)
	}
	if reply.Text != "The notes." || reply.InputTokens != 100 || reply.OutputTokens != 20 {
		t.Errorf("reply = %+v", reply)
	}
	args := read(t, record+".args")
	for _, want := range []string{"exec\n", "gpt-x\n", "read-only\n", `web_search="live"`, `model_reasoning_effort="medium"`, "--ephemeral\n"} {
		if !strings.Contains(args, want) {
			t.Errorf("arguments lack %q:\n%s", want, args)
		}
	}
	if !strings.HasSuffix(args, "\n-\n") {
		t.Errorf("the prompt argument is not last:\n%s", args)
	}
	if got := read(t, record+".stdin"); got != "the brief" {
		t.Errorf("stdin = %q", got)
	}
	if got := read(t, record+".system"); got != "be a researcher" {
		t.Errorf("instructions = %q", got)
	}
}

// Generate turns web search off unless the prompt asks for it.
func TestGenerateWithoutSearch(t *testing.T) {
	command, record := fakeCLI(t, `{"type":"item.completed","item":{"type":"agent_message","text":"ok"}}`, "0")
	if _, err := (Model{Model: "gpt-x", Command: command}).Generate(context.Background(), llm.Prompt{Messages: llm.User("hi")}); err != nil {
		t.Fatal(err)
	}
	if args := read(t, record+".args"); !strings.Contains(args, `web_search="disabled"`) {
		t.Errorf("arguments:\n%s", args)
	}
}

// Generate reports a failed turn, a failed command, and an empty reply as errors.
func TestGenerateErrors(t *testing.T) {
	cases := []struct{ name, output, status, want string }{
		{"turn failed", `{"type":"turn.failed","error":{"message":"usage limit reached"}}`, "1", "usage limit reached"},
		{"error event", `{"type":"error","message":"not logged in"}`, "1", "not logged in"},
		{"exit status", `plain text`, "3", "exit status 3"},
		{"empty", `{"type":"turn.completed","usage":{}}`, "0", "empty reply"},
	}
	for _, c := range cases {
		command, _ := fakeCLI(t, c.output, c.status)
		_, err := Model{Model: "gpt-x", Command: command}.Generate(context.Background(), llm.Prompt{Messages: llm.User("hi")})
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want it to mention %q", c.name, err, c.want)
		}
	}
}
