// Package kokoro renders speech with a Kokoro-FastAPI server.
package kokoro

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/collinvandyck/lectures/internal/audio"
)

type Speech struct {
	URL   string
	Voice string
	Speed float64
}

// Speak returns text spoken as 24kHz 16-bit mono little-endian PCM.
func (s Speech) Speak(ctx context.Context, text string) ([]byte, error) {
	payload, err := json.Marshal(map[string]any{
		"model":           "kokoro",
		"input":           text,
		"voice":           s.Voice,
		"speed":           s.Speed,
		"response_format": "pcm",
		"stream":          false,
	})
	if err != nil {
		return nil, err
	}
	url := strings.TrimRight(s.URL, "/") + "/v1/audio/speech"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("kokoro at %s: %w", s.URL, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		err := fmt.Errorf("kokoro: %s: %s", resp.Status, bytes.TrimSpace(body))
		if c := resp.StatusCode; c >= 400 && c < 500 && c != http.StatusRequestTimeout && c != http.StatusTooManyRequests {
			err = fmt.Errorf("%w: %w", err, audio.ErrRejected)
		}
		return nil, err
	}
	if len(body) == 0 {
		return nil, fmt.Errorf("kokoro returned no audio")
	}
	return body, nil
}

// Fingerprint identifies the settings that change how a given text sounds.
func (s Speech) Fingerprint() string {
	return fmt.Sprintf("kokoro|%s|%g", s.Voice, s.Speed)
}
