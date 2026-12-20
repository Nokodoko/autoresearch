// Package resident turns the autoresearch loop into a long-lived server that a
// fleet_bus seat can drive over a local unix socket (SPEC/fleet_bus B2, option
// B). It exists so the loop's live state — bestMetric, the dedupe index, the
// results log — survives across inbound prompts: a prompt is answered by the
// SAME engine that has been running, not a cold-started one.
//
// The central invariant is single-ownership: exactly one goroutine (the
// Resident's serve loop) touches the Engine. Inbound requests are handled
// serially, one at a time, so a prompt can never race the loop's mutation of
// git or bestMetric. There is no concurrent access to guard because there is
// no concurrency to guard against.
package resident

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"
)

// ErrBusy is returned when a request arrives while the loop is mid-iteration.
// The resident is single-threaded by design: a second prompt must not run
// concurrently with the first, so it is refused rather than queued, and the
// caller (a seat) can retry or report backpressure.
var ErrBusy = errors.New("resident: loop is busy")

// Request is one inbound prompt from a seat. TaskID is the fleet_bus thread it
// arrived on (required — an unthreaded prompt is refused, mirroring the bus
// rule). Prompt is the free-text directive.
type Request struct {
	TaskID string `json:"task_id"`
	Prompt string `json:"prompt"`
}

// Response is the loop's answer to a Request. Reply is the human/agent-readable
// text; Error is non-empty when the loop could not satisfy the request, in
// which case Reply is empty.
type Response struct {
	Reply string `json:"reply"`
	Error string `json:"error,omitempty"`
}

// Handler answers one request from the loop's live state. The Server never
// runs two Handlers concurrently, so a Handler may mutate loop state without
// locking.
type Handler func(ctx context.Context, req Request) (string, error)

// Server is a unix-socket server that answers Requests via a Handler, with at
// most one Handler call in flight at a time. It is transport only — it knows
// nothing about the loop — so it is testable with a stub handler and no engine.
type Server struct {
	path    string
	handler Handler
	ln      net.Listener
	busy    atomic.Bool
}

// NewServer prepares a unix-socket server at path. It removes a stale socket
// file from a previous crashed run (a live listener on the path is an error,
// not silently stolen). The socket is created on Listen, not here.
func NewServer(path string, handler Handler) (*Server, error) {
	if path == "" {
		return nil, errors.New("resident: socket path is required")
	}
	if handler == nil {
		return nil, errors.New("resident: handler is required")
	}
	return &Server{path: path, handler: handler}, nil
}

// Listen binds the unix socket, clearing a stale socket file first. It errors
// if another live process already holds the path.
func (s *Server) Listen() error {
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return fmt.Errorf("resident: mkdir socket dir: %w", err)
	}
	if existing, err := net.Dial("unix", s.path); err == nil {
		existing.Close()
		return fmt.Errorf("resident: socket %q is already live", s.path)
	}
	// No live listener: any file at the path is a stale socket from a dead
	// process and is safe to remove.
	_ = os.Remove(s.path)
	ln, err := net.Listen("unix", s.path)
	if err != nil {
		return fmt.Errorf("resident: listen unix: %w", err)
	}
	s.ln = ln
	return nil
}

// Path returns the socket path the server is bound to (valid after Listen).
func (s *Server) Path() string { return s.path }

// Close releases the listener and removes the socket file. Serve calls it on
// shutdown; callers who only Listen (or want to stop before ctx cancel) use it
// directly. Safe to call more than once.
func (s *Server) Close() error {
	if s.ln != nil {
		_ = s.ln.Close()
		s.ln = nil
	}
	s.cleanup()
	return nil
}

// Serve accepts connections until ctx is cancelled, then closes the listener
// and removes the socket file. Connections are accepted concurrently, but the
// single busy guard admits at most one Handler call at a time: a request that
// arrives while the loop is mid-iteration is refused with ErrBusy immediately
// rather than queued behind a slow iteration. This keeps the loop single-owner
// (only one Handler runs at a time) without making a second caller hang.
func (s *Server) Serve(ctx context.Context) error {
	if s.ln == nil {
		return errors.New("resident: Serve before Listen")
	}
	go func() {
		<-ctx.Done()
		_ = s.ln.Close()
	}()
	for {
		conn, err := s.ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				s.cleanup()
				return nil
			}
			return fmt.Errorf("resident: accept: %w", err)
		}
		go s.handleConn(ctx, conn)
	}
}

// handleConn reads one Request, answers it if the loop is free, writes one
// Response, and closes. The busy guard is held for the whole Handler call and
// released before the response is written, so exactly one Handler runs at a
// time and a concurrent request is refused rather than serialized behind it.
func (s *Server) handleConn(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	var req Request
	if err := json.NewDecoder(bufio.NewReader(conn)).Decode(&req); err != nil {
		writeResponse(conn, Response{Error: "resident: bad request: " + err.Error()})
		return
	}
	if req.TaskID == "" {
		writeResponse(conn, Response{Error: "resident: request requires a task_id"})
		return
	}
	if !s.busy.CompareAndSwap(false, true) {
		writeResponse(conn, Response{Error: ErrBusy.Error()})
		return
	}
	defer s.busy.Store(false)
	reply, herr := s.handler(ctx, req)
	if herr != nil {
		writeResponse(conn, Response{Error: herr.Error()})
		return
	}
	writeResponse(conn, Response{Reply: reply})
}

func writeResponse(w io.Writer, resp Response) {
	_ = json.NewEncoder(w).Encode(resp)
}

func (s *Server) cleanup() {
	_ = os.Remove(s.path)
}

// Dial opens a client connection to a resident socket and sends one Request,
// returning the Response. It is the counterpart the icarus seat's prompt
// handler uses. A zero timeout applies DefaultDialTimeout.
func Dial(ctx context.Context, path string, req Request, timeout time.Duration) (Response, error) {
	if timeout <= 0 {
		timeout = DefaultDialTimeout
	}
	dctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var d net.Dialer
	conn, err := d.DialContext(dctx, "unix", path)
	if err != nil {
		return Response{}, fmt.Errorf("resident: dial %q: %w", path, err)
	}
	defer conn.Close()
	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return Response{}, fmt.Errorf("resident: send request: %w", err)
	}
	// Half-close the write side so the server sees EOF after the request and
	// does not wait for a second one.
	if tc, ok := conn.(*net.UnixConn); ok {
		_ = tc.CloseWrite()
	}
	var resp Response
	if err := json.NewDecoder(bufio.NewReader(conn)).Decode(&resp); err != nil {
		return Response{}, fmt.Errorf("resident: read response: %w", err)
	}
	return resp, nil
}

// DefaultDialTimeout bounds a single request/response round-trip.
const DefaultDialTimeout = 5 * time.Minute
