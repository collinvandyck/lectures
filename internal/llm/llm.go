// Package llm defines the provider-neutral types the script stages use to talk to a text model.
package llm

import (
	"context"
	"fmt"
	"strings"
)

type Message struct {
	Role    string `json:"role"` // "user" or "assistant"
	Content string `json:"content"`
}

type Prompt struct {
	System    string
	Messages  []Message
	WebSearch bool
}

type Source struct {
	Title string
	URL   string
}

type Reply struct {
	Text         string
	Sources      []Source
	InputTokens  int
	OutputTokens int
	// Cost is what the request cost in US dollars. It is zero when the
	// backend does not report one, as with a subscription.
	Cost float64
}

type Model interface {
	Generate(ctx context.Context, p Prompt) (Reply, error)
}

func User(content string) []Message {
	return []Message{{Role: "user", Content: content}}
}

// Flatten renders a conversation as one prompt, for a backend that takes a
// single block of text. A single user message is returned as it is.
func Flatten(msgs []Message) string {
	if len(msgs) == 1 {
		return msgs[0].Content
	}
	var b strings.Builder
	b.WriteString("This is the conversation so far. Reply with your next turn only.\n")
	for _, m := range msgs {
		who := "Them"
		if m.Role == "assistant" {
			who = "You"
		}
		fmt.Fprintf(&b, "\n%s: %s\n", who, m.Content)
	}
	return b.String()
}
