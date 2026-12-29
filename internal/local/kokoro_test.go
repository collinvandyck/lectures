package local

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeDocker writes a docker stand-in that records each invocation. It
// reports that no container exists, and "run" creates the file started.
func fakeDocker(t *testing.T) (command, record, started string) {
	t.Helper()
	dir := t.TempDir()
	record, started = filepath.Join(dir, "record"), filepath.Join(dir, "started")
	command = filepath.Join(dir, "docker")
	script := `#!/bin/sh
echo "$@" >> "` + record + `"
case "$1" in
  container) exit 1;;
  run) touch "` + started + `";;
esac
`
	if err := os.WriteFile(command, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return command, record, started
}

// Ensure leaves a server that already answers alone.
func TestEnsureHealthy(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	command, record, _ := fakeDocker(t)
	stop, err := Kokoro{URL: srv.URL, Log: io.Discard, Docker: command}.Ensure(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	stop()
	if _, err := os.Stat(record); err == nil {
		t.Error("docker was run for a server that was already healthy")
	}
}

// Ensure starts the container when nothing answers, waits for it, and stops it afterwards.
func TestEnsureStarts(t *testing.T) {
	command, record, started := fakeDocker(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := os.Stat(started); err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	}))
	defer srv.Close()
	stop, err := Kokoro{URL: srv.URL, Log: io.Discard, Docker: command}.Ensure(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	port := srv.URL[strings.LastIndex(srv.URL, ":")+1:]
	data, _ := os.ReadFile(record)
	if want := "--publish 127.0.0.1:" + port + ":8880 " + KokoroImage; !strings.Contains(string(data), want) {
		t.Errorf("docker was not asked to publish the port:\n%s", data)
	}
	stop()
	data, _ = os.ReadFile(record)
	if !strings.HasSuffix(strings.TrimSpace(string(data)), "rm --force "+kokoroContainer) {
		t.Errorf("the container was not removed:\n%s", data)
	}
}

// Ensure fails for a server on another machine, without Docker, and when the container never answers.
func TestEnsureFails(t *testing.T) {
	command, _, _ := fakeDocker(t)
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer down.Close()
	cases := []struct {
		name, want string
		k          Kokoro
	}{
		{"remote", "no Kokoro server answers", Kokoro{URL: "http://192.0.2.1:8880", Docker: command}},
		{"no docker", "Docker is not installed", Kokoro{URL: down.URL, Docker: "/nonexistent/docker"}},
		{"never healthy", "did not become healthy", Kokoro{URL: down.URL, Docker: command, Wait: time.Millisecond}},
	}
	for _, c := range cases {
		c.k.Log = io.Discard
		if _, err := c.k.Ensure(context.Background()); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v, want it to mention %q", c.name, err, c.want)
		}
	}
}

// Temporal's Ensure leaves a listening server alone, and otherwise starts the container with the database directory mounted and waits for the probe.
func TestTemporalEnsure(t *testing.T) {
	command, record, started := fakeDocker(t)
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := lis.Addr().String()
	probe := func(context.Context) error {
		if _, err := os.Stat(started); err != nil {
			return err
		}
		return nil
	}
	dir := filepath.Join(t.TempDir(), "db")
	srv := Temporal{HostPort: addr, Dir: dir, Probe: probe, Log: io.Discard, Docker: command}
	if _, err := srv.Ensure(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(record); err == nil {
		t.Fatal("docker was run for a server that was already listening")
	}

	lis.Close()
	stop, err := srv.Ensure(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	_, port, _ := net.SplitHostPort(addr)
	data, _ := os.ReadFile(record)
	for _, want := range []string{"--publish 127.0.0.1:" + port + ":7233", "--volume " + dir + ":/data", "--db-filename /data/temporal.db"} {
		if !strings.Contains(string(data), want) {
			t.Errorf("docker arguments lack %q:\n%s", want, data)
		}
	}
	stop()
	data, _ = os.ReadFile(record)
	if !strings.HasSuffix(strings.TrimSpace(string(data)), "rm --force "+temporalContainer) {
		t.Errorf("the container was not removed:\n%s", data)
	}

	srv.Probe = func(context.Context) error { return os.ErrNotExist }
	srv.Wait = time.Millisecond
	if _, err := srv.Ensure(context.Background()); err == nil || !strings.Contains(err.Error(), "did not become ready") {
		t.Errorf("err = %v", err)
	}
	srv.HostPort = "192.0.2.1:7233"
	if _, err := srv.Ensure(context.Background()); err == nil || !strings.Contains(err.Error(), "no Temporal server answers") {
		t.Errorf("err = %v", err)
	}
}
