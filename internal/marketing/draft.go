// Package marketing implements the marketing fleet loop (gap G6): an always-on
// loop that drafts channel content, records it for human review, and learns from
// prior outcomes via OpenBrain. It is deliberately NOT an autoresearch instance —
// its "metric" is channel growth and its output is drafts, not committed code.
//
// The package's central invariant is that it can only PRODUCE DRAFTS. There is no
// code path from this package to an outward channel: DraftStore exposes no
// publish/send/post method, and a test (TestDraftStoreHasNoOutwardMethod) fails
// if one is ever added. Approval is a separate human action that flips a draft's
// Status field; even an approved draft is not transmitted by anything here.
package marketing

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"time"
)

// Status is the review state of a draft. The loop only ever writes
// StatusPendingReview; StatusApproved/StatusRejected are set by a human.
type Status string

const (
	// StatusPendingReview is the only status the loop may assign to a draft.
	StatusPendingReview Status = "pending_review"
	// StatusApproved is set by a human reviewer, never by the loop.
	StatusApproved Status = "approved"
	// StatusRejected is set by a human reviewer, never by the loop.
	StatusRejected Status = "rejected"
)

// Draft is a single piece of proposed marketing content awaiting review.
type Draft struct {
	ID        string    `json:"id"`
	Timestamp time.Time `json:"timestamp"`
	Channel   string    `json:"channel"` // e.g. "blog", "newsletter", "social"
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	Status    Status    `json:"status"`
	Iteration int       `json:"iteration"`
	// Fingerprint is a content hash used to avoid re-drafting identical copy.
	Fingerprint string `json:"fingerprint,omitempty"`
	// Host records which host generated the draft (for cross-host dedupe).
	Host string `json:"host,omitempty"`
}

// FingerprintContent returns a stable SHA-256 hash of the draft's channel, title
// and body. Two drafts with the same fingerprint are the same copy.
func FingerprintContent(channel, title, body string) string {
	h := sha256.New()
	h.Write([]byte(channel))
	h.Write([]byte{0})
	h.Write([]byte(title))
	h.Write([]byte{0})
	h.Write([]byte(body))
	return hex.EncodeToString(h.Sum(nil))
}

// DraftStore is an append-only on-disk store for drafts (JSONL). It has NO
// publish/send/post capability by construction — the only mutating operations
// are Append (add a pending draft) and SetStatus (a human review decision).
type DraftStore struct {
	path string
	mu   sync.Mutex
}

// NewDraftStore returns a store backed by the given JSONL file path. The file is
// created on first Append; it need not exist yet.
func NewDraftStore(path string) *DraftStore {
	return &DraftStore{path: path}
}

// Append writes a draft. It forces Status to StatusPendingReview regardless of
// what the caller passed, so the loop cannot mark its own output approved.
func (s *DraftStore) Append(d Draft) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	d.Status = StatusPendingReview
	if d.Timestamp.IsZero() {
		d.Timestamp = time.Now().UTC()
	}
	if d.Fingerprint == "" {
		d.Fingerprint = FingerprintContent(d.Channel, d.Title, d.Body)
	}
	if d.ID == "" {
		d.ID = fmt.Sprintf("%d-%s", d.Timestamp.UnixNano(), d.Fingerprint[:8])
	}

	data, err := json.Marshal(d)
	if err != nil {
		return fmt.Errorf("marketing: marshaling draft: %w", err)
	}

	f, err := os.OpenFile(s.path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("marketing: opening draft store %s: %w", s.path, err)
	}
	defer f.Close()

	if _, err := f.Write(append(data, '\n')); err != nil {
		return fmt.Errorf("marketing: writing draft: %w", err)
	}
	return f.Sync()
}

// ReadAll returns every draft in the store, oldest first.
func (s *DraftStore) ReadAll() ([]Draft, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	f, err := os.Open(s.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()

	var drafts []Draft
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1024*1024), 4*1024*1024)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var d Draft
		if err := json.Unmarshal(line, &d); err != nil {
			continue // skip malformed lines
		}
		drafts = append(drafts, d)
	}
	return drafts, sc.Err()
}

// SetStatus records a human review decision on an existing draft by rewriting the
// store with that draft's status changed. This is the ONLY way a draft leaves
// StatusPendingReview, and it is a review decision, not a transmission: nothing
// in this package sends the approved content anywhere.
func (s *DraftStore) SetStatus(id string, status Status) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	switch status {
	case StatusApproved, StatusRejected:
	default:
		return fmt.Errorf("marketing: SetStatus only accepts approved/rejected, got %q", status)
	}

	drafts, err := s.readAllLocked()
	if err != nil {
		return err
	}

	found := false
	for i := range drafts {
		if drafts[i].ID == id {
			drafts[i].Status = status
			found = true
		}
	}
	if !found {
		return fmt.Errorf("marketing: no draft with id %q", id)
	}

	return s.rewriteLocked(drafts)
}

// readAllLocked reads the store assuming s.mu is already held.
func (s *DraftStore) readAllLocked() ([]Draft, error) {
	f, err := os.Open(s.path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()

	var drafts []Draft
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1024*1024), 4*1024*1024)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var d Draft
		if err := json.Unmarshal(line, &d); err != nil {
			continue
		}
		drafts = append(drafts, d)
	}
	return drafts, sc.Err()
}

// rewriteLocked atomically replaces the store with drafts (temp + rename),
// assuming s.mu is already held.
func (s *DraftStore) rewriteLocked(drafts []Draft) error {
	tmp, err := os.CreateTemp("", "mkt-drafts-*")
	if err != nil {
		return fmt.Errorf("marketing: creating temp store: %w", err)
	}
	name := tmp.Name()
	defer os.Remove(name)

	enc := json.NewEncoder(tmp)
	for _, d := range drafts {
		if err := enc.Encode(d); err != nil {
			tmp.Close()
			return fmt.Errorf("marketing: rewriting draft: %w", err)
		}
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("marketing: closing temp store: %w", err)
	}
	if err := os.Rename(name, s.path); err != nil {
		return fmt.Errorf("marketing: replacing store: %w", err)
	}
	return nil
}
