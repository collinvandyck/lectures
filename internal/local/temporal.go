package local

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"
)

// TemporalImage is the Temporal CLI's image, which includes a development
// server.
const TemporalImage = "temporalio/temporal:1.11.0"

const temporalContainer = "lectures-temporal"

// Temporal is a Temporal development server that can be started in Docker.
type Temporal struct {
	// HostPort is where the server is expected, such as 127.0.0.1:7233.
	HostPort string
	// Dir is the directory on this machine that holds the server's SQLite
	// database, so runs survive the container.
	Dir string
	// Probe reports whether the server at HostPort is ready for clients.
	Probe func(ctx context.Context) error
	Log   io.Writer
	// Docker is the docker command. It is docker when empty.
	Docker string
	// Wait is how long to wait for a started server. It is two minutes when zero.
	Wait time.Duration
}

func (t Temporal) docker() string {
	if t.Docker != "" {
		return t.Docker
	}
	return "docker"
}

// Ensure makes sure a server is ready at HostPort, starting a development
// server in Docker if nothing listens there. The Web UI is published on the
// port 1000 above the server's. The returned function removes the container
// if Ensure started it, and does nothing otherwise. Ensure fails if nothing
// listens and HostPort is on another machine, Docker is not available, or
// the server does not become ready in time.
func (t Temporal) Ensure(ctx context.Context) (stop func(), err error) {
	stop = func() {}
	if conn, err := (&net.Dialer{Timeout: 2 * time.Second}).DialContext(ctx, "tcp", t.HostPort); err == nil {
		conn.Close()
		return stop, nil
	}
	host, portText, err := net.SplitHostPort(t.HostPort)
	if err != nil {
		return stop, err
	}
	port, err := strconv.Atoi(portText)
	if err != nil {
		return stop, fmt.Errorf("temporal address %s: %w", t.HostPort, err)
	}
	if ip := net.ParseIP(host); host != "localhost" && (ip == nil || !ip.IsLoopback()) {
		return stop, fmt.Errorf("no Temporal server answers at %s", t.HostPort)
	}
	if _, err := exec.LookPath(t.docker()); err != nil {
		return stop, fmt.Errorf("no Temporal server answers at %s, and Docker is not installed to start one", t.HostPort)
	}
	dir, err := filepath.Abs(t.Dir)
	if err != nil {
		return stop, err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return stop, err
	}
	exec.CommandContext(ctx, t.docker(), "rm", "--force", temporalContainer).Run()
	fmt.Fprintf(t.Log, "starting a Temporal development server in Docker on %s (Web UI on http://127.0.0.1:%d)\n", t.HostPort, port+1000)
	run := exec.CommandContext(ctx, t.docker(), "run", "--detach", "--name", temporalContainer,
		"--user", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()),
		"--publish", fmt.Sprintf("127.0.0.1:%d:7233", port),
		"--publish", fmt.Sprintf("127.0.0.1:%d:8233", port+1000),
		"--volume", dir+":/data",
		TemporalImage, "server", "start-dev", "--ip", "0.0.0.0", "--db-filename", "/data/temporal.db")
	run.Stderr = t.Log
	if err := run.Run(); err != nil {
		return stop, fmt.Errorf("starting Temporal in Docker: %w", err)
	}
	stop = func() {
		exec.Command(t.docker(), "rm", "--force", temporalContainer).Run()
	}
	wait := t.Wait
	if wait == 0 {
		wait = 2 * time.Minute
	}
	deadline := time.Now().Add(wait)
	for {
		probeErr := t.Probe(ctx)
		if probeErr == nil {
			return stop, nil
		}
		if ctx.Err() != nil || time.Now().After(deadline) {
			stop()
			return func() {}, fmt.Errorf("Temporal did not become ready at %s: %w", t.HostPort, probeErr)
		}
		select {
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
}
