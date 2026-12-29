// Package local starts the services a lecture needs in Docker, for running on
// a machine that does not have them installed.
package local

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"strings"
	"time"
)

// KokoroImage is the Kokoro speech server's image.
const KokoroImage = "ghcr.io/remsky/kokoro-fastapi-cpu:v0.10.0"

// FFmpegImage is a small image whose entry point is ffmpeg.
const FFmpegImage = "mwader/static-ffmpeg:9.1-1"

// Kokoro is a Kokoro speech server that can be started in Docker.
type Kokoro struct {
	// URL is where the server is expected, such as http://127.0.0.1:8880.
	URL string
	Log io.Writer
	// Docker is the docker command. It is docker when empty.
	Docker string
	// Wait is how long to wait for a started server to answer. It is five
	// minutes when zero, because the first start loads the voice model.
	Wait time.Duration
}

const kokoroContainer = "lectures-kokoro"

func (k Kokoro) docker() string {
	if k.Docker != "" {
		return k.Docker
	}
	return "docker"
}

// Healthy reports whether the server answers at URL.
func (k Kokoro) Healthy(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", strings.TrimRight(k.URL, "/")+"/health", nil)
	if err != nil {
		return false
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// Ensure makes sure a server answers at URL, starting one in Docker if none
// does. The returned function stops the container if Ensure started it, and
// does nothing otherwise. Ensure fails if no server answers and URL is on
// another machine, Docker is not available, or the container does not become
// healthy in time.
func (k Kokoro) Ensure(ctx context.Context) (stop func(), err error) {
	stop = func() {}
	if k.Healthy(ctx) {
		return stop, nil
	}
	u, err := url.Parse(k.URL)
	if err != nil {
		return stop, err
	}
	host, port := u.Hostname(), u.Port()
	if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return stop, fmt.Errorf("no Kokoro server answers at %s", k.URL)
	}
	if port == "" {
		port = "80"
	}
	if _, err := exec.LookPath(k.docker()); err != nil {
		return stop, fmt.Errorf("no Kokoro server answers at %s, and Docker is not installed to start one", k.URL)
	}
	if exec.CommandContext(ctx, k.docker(), "container", "inspect", kokoroContainer).Run() == nil {
		// A container from an earlier run may publish a different port, so it is replaced.
		exec.CommandContext(ctx, k.docker(), "rm", "--force", kokoroContainer).Run()
	}
	fmt.Fprintf(k.Log, "starting Kokoro in Docker on %s (the first start downloads about 5 GB)\n", k.URL)
	run := exec.CommandContext(ctx, k.docker(), "run", "--detach", "--name", kokoroContainer,
		"--publish", "127.0.0.1:"+port+":8880", KokoroImage)
	run.Stderr = k.Log
	if err := run.Run(); err != nil {
		return stop, fmt.Errorf("starting Kokoro in Docker: %w", err)
	}
	stop = func() {
		exec.Command(k.docker(), "rm", "--force", kokoroContainer).Run()
	}
	wait := k.Wait
	if wait == 0 {
		wait = 5 * time.Minute
	}
	deadline := time.Now().Add(wait)
	for !k.Healthy(ctx) {
		if ctx.Err() != nil || time.Now().After(deadline) {
			stop()
			return func() {}, fmt.Errorf("Kokoro did not become healthy at %s", k.URL)
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
	fmt.Fprintln(k.Log, "Kokoro is ready")
	return stop, nil
}
