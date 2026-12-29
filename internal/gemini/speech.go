// Package gemini renders speech with the Gemini text-to-speech models.
package gemini

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

type Speech struct {
	Key   string
	Model string
	Voice string
	Style string
}

type speechResponse struct {
	Status string `json:"status"`
	Steps  []struct {
		Type    string `json:"type"`
		Content []struct {
			Type string `json:"type"`
			Data string `json:"data"`
		} `json:"content"`
	} `json:"steps"`
}

// Speak returns text spoken as 24kHz 16-bit mono little-endian PCM. It retries
// rate limits, server errors, and transport errors with backoff.
func (s Speech) Speak(ctx context.Context, text string) ([]byte, error) {
	part := map[string]any{"type": "text", "text": text}
	if s.Style != "" {
		part["annotations"] = []map[string]any{{"type": "speech_metadata", "style": s.Style}}
	}
	payload, err := json.Marshal(map[string]any{
		"model":             s.Model,
		"input":             []map[string]any{{"type": "user_input", "content": []any{part}}},
		"response_format":   map[string]any{"type": "audio", "mime_type": "audio/l16", "sample_rate": 24000},
		"generation_config": map[string]any{"speech_config": []map[string]any{{"voice": s.Voice}}},
	})
	if err != nil {
		return nil, err
	}
	const attempts = 5
	var lastErr error
	for i := range attempts {
		if i > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Duration(i*i) * 3 * time.Second):
			}
		}
		pcm, retry, err := s.request(ctx, payload)
		if err == nil {
			return pcm, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		lastErr = err
		if !retry {
			break
		}
	}
	return nil, lastErr
}

func (s Speech) request(ctx context.Context, payload []byte) (pcm []byte, retry bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		"https://generativelanguage.googleapis.com/v1beta/interactions", bytes.NewReader(payload))
	if err != nil {
		return nil, false, err
	}
	req.Header.Set("x-goog-api-key", s.Key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, true, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, true, err
	}
	if resp.StatusCode != http.StatusOK {
		if len(data) > 500 {
			data = data[:500]
		}
		// A daily quota will not clear within the backoff window.
		daily := bytes.Contains(data, []byte("per day"))
		retry = (resp.StatusCode == http.StatusTooManyRequests && !daily) || resp.StatusCode >= 500
		return nil, retry, fmt.Errorf("gemini speech: %s: %s", resp.Status, data)
	}
	var out speechResponse
	if err := json.Unmarshal(data, &out); err != nil {
		return nil, false, fmt.Errorf("gemini speech: decode response: %w", err)
	}
	for _, step := range out.Steps {
		for _, c := range step.Content {
			if c.Type != "audio" {
				continue
			}
			chunk, err := base64.StdEncoding.DecodeString(c.Data)
			if err != nil {
				return nil, false, fmt.Errorf("gemini speech: decode audio: %w", err)
			}
			pcm = append(pcm, chunk...)
		}
	}
	if len(pcm) == 0 {
		return nil, true, fmt.Errorf("gemini speech: no audio in response (status %q)", out.Status)
	}
	return pcm, false, nil
}

// Fingerprint identifies the settings that change how a given text sounds.
func (s Speech) Fingerprint() string {
	return "gemini|" + s.Model + "|" + s.Voice + "|" + s.Style
}
