package resident

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func testSocketPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "resident.sock")
}

// startServer binds and serves a Server in the background, returning a cancel
// that stops it and a channel that closes when Serve returns.
func startServer(t *testing.T, handler Handler) (*Server, context.CancelFunc, <-chan error) {
	t.Helper()
	srv, err := NewServer(testSocketPath(t), handler)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	if err := srv.Listen(); err != nil {
		t.Fatalf("Listen: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx) }()
	// Wait until the socket accepts a connection before returning.
	waitForSocket(t, srv.Path())
	return srv, cancel, done
}

func waitForSocket(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		c, err := net.Dial("unix", path)
		if err == nil {
			c.Close()
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("socket %q never became live", path)
}

func TestRoundTrip(t *testing.T) {
	srv, cancel, done := startServer(t, func(_ context.Context, req Request) (string, error) {
		return "echo:" + req.Prompt, nil
	})
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Fatalf("Serve: %v", err)
		}
	}()

	resp, err := Dial(context.Background(), srv.Path(), Request{TaskID: "t1", Prompt: "hi"}, time.Second)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	if resp.Reply != "echo:hi" || resp.Error != "" {
		t.Fatalf("got %+v, want reply echo:hi", resp)
	}
}

func TestRequestRequiresTaskID(t *testing.T) {
	srv, cancel, done := startServer(t, func(context.Context, Request) (string, error) {
		t.Error("handler must not run for an unthreaded request")
		return "no", nil
	})
	defer func() { cancel(); <-done }()

	resp, err := Dial(context.Background(), srv.Path(), Request{TaskID: "", Prompt: "hi"}, time.Second)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	if resp.Reply != "" || resp.Error == "" {
		t.Fatalf("unthreaded request must be refused, got %+v", resp)
	}
}

// TestBusyRefusesConcurrent pins the single-owner guard: while one handler is
// in flight, a second request is refused with ErrBusy rather than queued.
func TestBusyRefusesConcurrent(t *testing.T) {
	release := make(chan struct{})
	handlerStarted := make(chan struct{})
	srv, cancel, done := startServer(t, func(context.Context, Request) (string, error) {
		close(handlerStarted)
		<-release
		return "first", nil
	})
	defer func() { cancel(); <-done }()

	// First request occupies the handler.
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = Dial(context.Background(), srv.Path(), Request{TaskID: "t1", Prompt: "a"}, 5*time.Second)
	}()

	<-handlerStarted

	// Second request while the first is blocked must be refused immediately.
	resp, err := Dial(context.Background(), srv.Path(), Request{TaskID: "t2", Prompt: "b"}, time.Second)
	if err != nil {
		t.Fatalf("Dial second: %v", err)
	}
	if !strings.Contains(resp.Error, ErrBusy.Error()) {
		t.Fatalf("second request must get ErrBusy, got %+v", resp)
	}

	close(release)
	wg.Wait()
}

func TestHandlerErrorPropagates(t *testing.T) {
	srv, cancel, done := startServer(t, func(context.Context, Request) (string, error) {
		return "", errors.New("loop exploded")
	})
	defer func() { cancel(); <-done }()

	resp, err := Dial(context.Background(), srv.Path(), Request{TaskID: "t1", Prompt: "x"}, time.Second)
	if err != nil {
		t.Fatalf("Dial: %v", err)
	}
	if resp.Reply != "" || resp.Error != "loop exploded" {
		t.Fatalf("handler error not propagated: %+v", resp)
	}
}

func TestStaleSocketRemoved(t *testing.T) {
	path := testSocketPath(t)
	// A stale socket file from a "previous crashed run": a plain file at the path.
	if err := os.WriteFile(path, []byte("stale"), 0o600); err != nil {
		t.Fatalf("seed stale: %v", err)
	}
	srv, err := NewServer(path, func(context.Context, Request) (string, error) { return "ok", nil })
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	if err := srv.Listen(); err != nil {
		t.Fatalf("Listen must clear a stale socket, got: %v", err)
	}
	defer srv.Close()
}

func TestLiveSocketRefused(t *testing.T) {
	srv, cancel, done := startServer(t, func(context.Context, Request) (string, error) { return "ok", nil })
	defer func() { cancel(); <-done }()

	other, err := NewServer(srv.Path(), func(context.Context, Request) (string, error) { return "ok", nil })
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	if err := other.Listen(); err == nil {
		t.Fatal("Listen must refuse a path held by a live listener")
	}
}

func TestServeRemovesSocketOnCancel(t *testing.T) {
	srv, cancel, done := startServer(t, func(context.Context, Request) (string, error) { return "ok", nil })
	path := srv.Path()
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Serve on cancel: %v", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket must be removed on shutdown, stat err=%v", err)
	}
}
