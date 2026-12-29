package kokoro

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Speak posts the voice, speed, and text, and returns the response body as PCM.
func TestSpeak(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/audio/speech" {
			t.Errorf("path = %s", r.URL.Path)
		}
		json.NewDecoder(r.Body).Decode(&got)
		w.Write([]byte{1, 2, 3, 4})
	}))
	defer srv.Close()

	pcm, err := Speech{URL: srv.URL + "/", Voice: "bm_george", Speed: 0.9}.Speak(context.Background(), "hello")
	if err != nil {
		t.Fatal(err)
	}
	if len(pcm) != 4 {
		t.Errorf("pcm = %v", pcm)
	}
	if got["voice"] != "bm_george" || got["speed"] != 0.9 || got["input"] != "hello" || got["response_format"] != "pcm" {
		t.Errorf("request = %v", got)
	}
}

// Speak reports the server's message when the request is refused.
func TestSpeakError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "voice not found", http.StatusBadRequest)
	}))
	defer srv.Close()

	_, err := Speech{URL: srv.URL, Voice: "nope", Speed: 1}.Speak(context.Background(), "hello")
	if err == nil || !strings.Contains(err.Error(), "voice not found") {
		t.Errorf("err = %v", err)
	}
}
