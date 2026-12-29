// Package chat generates text from a server that speaks the OpenAI chat
// completions API, such as OpenRouter, OpenAI, or a local Ollama.
package chat

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/collinvandyck/lectures/internal/llm"
)

type Model struct {
	// URL is the API's base address, such as https://openrouter.ai/api/v1.
	URL   string
	Key   string
	Model string
	// Effort is the reasoning effort. It is sent only when OpenRouter is set,
	// because other servers name the setting differently or reject it.
	Effort string
	// OpenRouter says the server is OpenRouter, which can search the web and
	// read pages on the model's behalf and reports what each request cost.
	OpenRouter bool
}

type message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type tool struct {
	Type string `json:"type"`
}

type request struct {
	Model     string         `json:"model"`
	Messages  []message      `json:"messages"`
	Tools     []tool         `json:"tools,omitempty"`
	Reasoning map[string]any `json:"reasoning,omitempty"`
}

type apiError struct {
	Message string `json:"message"`
}

type response struct {
	Choices []struct {
		FinishReason string    `json:"finish_reason"`
		Message      message   `json:"message"`
		Error        *apiError `json:"error"`
	} `json:"choices"`
	Usage struct {
		PromptTokens     int     `json:"prompt_tokens"`
		CompletionTokens int     `json:"completion_tokens"`
		Cost             float64 `json:"cost"`
	} `json:"usage"`
	Error *apiError `json:"error"`
}

// Generate sends the prompt as one request and returns the model's reply. A
// prompt that needs web search fails unless the server is OpenRouter. Sources
// are cited in the reply text; Reply.Sources is left empty.
func (m Model) Generate(ctx context.Context, p llm.Prompt) (llm.Reply, error) {
	req := request{Model: m.Model}
	if p.System != "" {
		req.Messages = append(req.Messages, message{Role: "system", Content: p.System})
	}
	for _, msg := range p.Messages {
		req.Messages = append(req.Messages, message{Role: msg.Role, Content: msg.Content})
	}
	if p.WebSearch {
		if !m.OpenRouter {
			return llm.Reply{}, fmt.Errorf("%s cannot search the web, so it cannot do the research", m.Model)
		}
		req.Tools = []tool{{Type: "openrouter:web_search"}, {Type: "openrouter:web_fetch"}}
	}
	if m.OpenRouter && m.Effort != "" {
		req.Reasoning = map[string]any{"effort": m.Effort}
	}
	body, err := json.Marshal(req)
	if err != nil {
		return llm.Reply{}, err
	}
	hreq, err := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(m.URL, "/")+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return llm.Reply{}, err
	}
	hreq.Header.Set("Content-Type", "application/json")
	if m.Key != "" {
		hreq.Header.Set("Authorization", "Bearer "+m.Key)
	}
	resp, err := http.DefaultClient.Do(hreq)
	if err != nil {
		return llm.Reply{}, fmt.Errorf("%s: %w", m.Model, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return llm.Reply{}, fmt.Errorf("%s: %w", m.Model, err)
	}
	var res response
	parseErr := json.Unmarshal(data, &res)
	if res.Error != nil {
		return llm.Reply{}, fmt.Errorf("%s: %s", m.Model, res.Error.Message)
	}
	if resp.StatusCode != http.StatusOK {
		return llm.Reply{}, fmt.Errorf("%s: %s: %s", m.Model, resp.Status, tail(string(data)))
	}
	if parseErr != nil {
		return llm.Reply{}, fmt.Errorf("%s: unreadable reply: %s", m.Model, tail(string(data)))
	}
	reply := llm.Reply{InputTokens: res.Usage.PromptTokens, OutputTokens: res.Usage.CompletionTokens, Cost: res.Usage.Cost}
	if len(res.Choices) == 0 {
		return reply, fmt.Errorf("%s: the reply has no choices", m.Model)
	}
	choice := res.Choices[0]
	reply.Text = choice.Message.Content
	switch {
	case choice.Error != nil:
		return reply, fmt.Errorf("%s: %s", m.Model, choice.Error.Message)
	case choice.FinishReason == "length":
		return reply, fmt.Errorf("%s: the reply was cut off at the model's output limit", m.Model)
	case strings.TrimSpace(reply.Text) == "":
		return reply, fmt.Errorf("%s: empty reply (finish reason %q)", m.Model, choice.FinishReason)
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
