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

// startServerWithTimeout is startServer with a short RequestTimeout, for the
// deadline tests.
func startServerWithTimeout(t *testing.T, timeout time.Duration, handler Handler) (*Server, context.CancelFunc, <-chan error) {
	t.Helper()
	srv, err := NewServer(testSocketPath(t), handler)
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	srv.RequestTimeout = timeout
	if err := srv.Listen(); err != nil {
		t.Fatalf("Listen: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ctx) }()
	waitForSocket(t, srv.Path())
	return srv, cancel, done
}

// TestStalledClientDoesNotWedge covers R6: a client that connects and never
// sends a request must not hold the server. After the read deadline fires the
// connection is reaped and a subsequent valid request still gets a reply.
func TestStalledClientDoesNotWedge(t *testing.T) {
	srv, cancel, done := startServerWithTimeout(t, 200*time.Millisecond, func(_ context.Context, req Request) (string, error) {
		return "echo:" + req.Prompt, nil
	})
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Fatalf("Serve: %v", err)
		}
	}()

	// A silent client: connect, send nothing, hold the connection open past
	// the server's read deadline, then close.
	stalled, err := net.Dial("unix", srv.Path())
	if err != nil {
		t.Fatalf("dial stalled: %v", err)
	}
	time.Sleep(400 * time.Millisecond)
	_ = stalled.Close()

	// The server must not be wedged: a valid request still gets a reply.
	resp, err := Dial(context.Background(), srv.Path(), Request{TaskID: "t1", Prompt: "hi"}, time.Second)
	if err != nil {
		t.Fatalf("Dial after stalled client: %v", err)
	}
	if resp.Reply != "echo:hi" || resp.Error != "" {
		t.Fatalf("got %+v, want reply echo:hi", resp)
	}
}

// TestStuckHandlerIsCancelled covers R6: a Handler that blocks until its
// context is done must be cancelled at RequestTimeout, the error must reach
// the caller, and the busy guard must be released so a following request is
// not refused with ErrBusy forever.
func TestStuckHandlerIsCancelled(t *testing.T) {
	srv, cancel, done := startServerWithTimeout(t, 200*time.Millisecond, func(ctx context.Context, req Request) (string, error) {
		if req.Prompt == "stuck" {
			<-ctx.Done()
			return "", ctx.Err()
		}
		return "echo:" + req.Prompt, nil
	})
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Fatalf("Serve: %v", err)
		}
	}()

	start := time.Now()
	resp, err := Dial(context.Background(), srv.Path(), Request{TaskID: "t1", Prompt: "stuck"}, 2*time.Second)
	if err != nil {
		t.Fatalf("Dial stuck handler: %v", err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("stuck request took %v, want it cancelled near the 200ms timeout", elapsed)
	}
	if resp.Reply != "" || !strings.Contains(resp.Error, context.DeadlineExceeded.Error()) {
		t.Fatalf("want deadline-exceeded error, got %+v", resp)
	}

	// The busy guard must be released: a following fast request succeeds.
	resp2, err := Dial(context.Background(), srv.Path(), Request{TaskID: "t2", Prompt: "fast"}, time.Second)
	if err != nil {
		t.Fatalf("Dial after stuck handler: %v", err)
	}
	if resp2.Reply != "echo:fast" || resp2.Error != "" {
		t.Fatalf("busy guard not released after cancellation, got %+v", resp2)
	}
}

// TestStuckHandlerIgnoresContext covers the hostile case: a Handler that
// never returns even after its context is cancelled. The request goroutine
// stays parked, but the busy guard must be released at the deadline so later
// prompts are not refused with ErrBusy forever.
func TestStuckHandlerIgnoresContext(t *testing.T) {
	release := make(chan struct{})
	handlerStarted := make(chan struct{})
	var first sync.Once
	srv, cancel, done := startServerWithTimeout(t, 200*time.Millisecond, func(ctx context.Context, req Request) (string, error) {
		if req.Prompt == "stuck" {
			first.Do(func() { close(handlerStarted) })
			<-release // ignores ctx entirely
			return "late", nil
		}
		return "echo:" + req.Prompt, nil
	})
	defer func() {
		cancel()
		if err := <-done; err != nil {
			t.Fatalf("Serve: %v", err)
		}
	}()

	// First request occupies the handler; its Dial will not return until the
	// handler does, so run it in the background.
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		_, _ = Dial(context.Background(), srv.Path(), Request{TaskID: "t1", Prompt: "stuck"}, 5*time.Second)
	}()
	<-handlerStarted

	// Wait past the request timeout: the busy guard must be released even
	// though the handler is still parked.
	time.Sleep(400 * time.Millisecond)

	resp, err := Dial(context.Background(), srv.Path(), Request{TaskID: "t2", Prompt: "fast"}, time.Second)
	if err != nil {
		t.Fatalf("Dial after stuck handler: %v", err)
	}
	if resp.Reply != "echo:fast" || resp.Error != "" {
		t.Fatalf("busy guard not released after cancellation, got %+v", resp)
	}

	close(release)
	wg.Wait()
}
