package chat

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/collinvandyck/lectures/internal/llm"
)

func serve(t *testing.T, got *map[string]any, status int, reply string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			t.Errorf("path = %s", r.URL.Path)
		}
		if auth := r.Header.Get("Authorization"); auth != "Bearer k" {
			t.Errorf("authorization = %q", auth)
		}
		json.NewDecoder(r.Body).Decode(got)
		w.WriteHeader(status)
		w.Write([]byte(reply))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// Generate sends the system prompt and conversation, and returns the text, token counts, and cost.
func TestGenerate(t *testing.T) {
	var got map[string]any
	srv := serve(t, &got, 200, `{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"hello"}}],
		"usage":{"prompt_tokens":12,"completion_tokens":3,"cost":0.004}}`)
	m := Model{URL: srv.URL + "/v1/", Key: "k", Model: "a/b", Effort: "medium", OpenRouter: true}
	reply, err := m.Generate(context.Background(), llm.Prompt{System: "be brief", Messages: llm.User("hi"), WebSearch: true})
	if err != nil {
		t.Fatal(err)
	}
	if reply.Text != "hello" || reply.InputTokens != 12 || reply.OutputTokens != 3 || reply.Cost != 0.004 {
		t.Errorf("reply = %+v", reply)
	}
	msgs := got["messages"].([]any)
	if len(msgs) != 2 || msgs[0].(map[string]any)["role"] != "system" || msgs[1].(map[string]any)["content"] != "hi" {
		t.Errorf("messages = %v", msgs)
	}
	tools := got["tools"].([]any)
	if len(tools) != 2 || tools[0].(map[string]any)["type"] != "openrouter:web_search" {
		t.Errorf("tools = %v", tools)
	}
	if got["model"] != "a/b" || got["reasoning"].(map[string]any)["effort"] != "medium" {
		t.Errorf("request = %v", got)
	}
}

// Generate leaves out OpenRouter's settings for other servers, and refuses a prompt that needs web search.
func TestGeneratePlainServer(t *testing.T) {
	var got map[string]any
	srv := serve(t, &got, 200, `{"choices":[{"finish_reason":"stop","message":{"content":"hello"}}]}`)
	m := Model{URL: srv.URL + "/v1", Key: "k", Model: "local", Effort: "medium"}
	if _, err := m.Generate(context.Background(), llm.Prompt{Messages: llm.User("hi")}); err != nil {
		t.Fatal(err)
	}
	if _, ok := got["reasoning"]; ok || got["tools"] != nil {
		t.Errorf("request = %v", got)
	}
	if _, err := m.Generate(context.Background(), llm.Prompt{Messages: llm.User("hi"), WebSearch: true}); err == nil {
		t.Error("a web search prompt was accepted")
	}
}

// Generate reports the server's message, a cut-off reply, and an empty reply as errors.
func TestGenerateErrors(t *testing.T) {
	cases := []struct {
		name, reply, want string
		status            int
	}{
		{"refused", `{"error":{"message":"no credits"}}`, "no credits", 402},
		{"not json", `bad gateway`, "502", 502},
		{"cut off", `{"choices":[{"finish_reason":"length","message":{"content":"half"}}]}`, "cut off", 200},
		{"empty", `{"choices":[{"finish_reason":"stop","message":{"content":" "}}]}`, "empty reply", 200},
		{"provider error", `{"choices":[{"error":{"message":"overloaded"},"message":{"content":""}}]}`, "overloaded", 200},
	}
	for _, c := range cases {
		var got map[string]any
		srv := serve(t, &got, c.status, c.reply)
		_, err := Model{URL: srv.URL + "/v1", Key: "k", Model: "m"}.Generate(context.Background(), llm.Prompt{Messages: llm.User("hi")})
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want it to mention %q", c.name, err, c.want)
		}
	}
}
