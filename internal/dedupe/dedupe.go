// Package dedupe prevents the loop from re-running an experiment whose proposed
// file content has already been tried and did not improve the metric.
//
// The key is a content fingerprint (SHA-256) of the proposed target file. The
// safety argument: the loop's keep rule compares a single run's metric against a
// monotonically improving bestMetric (it models no run-to-run variance). Under
// that same assumption, content that did not improve bestMetric when it was tried
// cannot improve the now-equal-or-better bestMetric on a re-run. So skipping a
// previously-non-improving fingerprint cannot skip an improvement.
//
// That argument holds only on the SAME host: a metric measured on one host is not
// comparable to another (different GPU/driver/budget change the number), so an
// index is host-scoped — it only ingests results measured on its own host. A
// config that did not improve on host A is therefore never skipped on host B.
//
// A fingerprint whose only prior outcome was "keep" is the current best; re-running
// it reproduces the same metric, which is not better by threshold, so it is also
// safe to skip. We still record it as seen so it is not re-proposed.
package dedupe

import (
	"crypto/sha256"
	"encoding/hex"
	"sync"

	"github.com/n0ko/autoresearch/internal/host"
	"github.com/n0ko/autoresearch/internal/results"
)

// Fingerprint returns the content hash of a proposed file's new content.
func Fingerprint(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}

// Index is a set of content fingerprints that have already been run and did not
// improve. It is built from the results log; ob1 history is not required (the
// local log is the source of truth for what this run has already tried).
// Index is safe for concurrent use: the parallel orchestrator queries and
// updates it from multiple channel goroutines.
type Index struct {
	hostID       string // results from other hosts are ignored; "" = host-agnostic
	mu           sync.RWMutex
	nonImproving map[string]bool // fingerprint -> seen and did not improve
	improving    map[string]bool // fingerprint -> seen and improved (keep)
}

// NewIndex returns an empty host-agnostic index (used by tests). Production code
// should use NewIndexForHost so cross-host results cannot justify a skip.
func NewIndex() *Index {
	return &Index{
		nonImproving: make(map[string]bool),
		improving:    make(map[string]bool),
	}
}

// NewIndexForHost returns an index scoped to hostID: Seed ignores results whose
// host does not match, so a non-improver recorded on another host never suppresses
// a proposal here.
func NewIndexForHost(hostID string) *Index {
	idx := NewIndex()
	idx.hostID = hostID
	return idx
}

// Seed classifies every result's fingerprint into the index. Results with an
// empty fingerprint (older entries recorded before dedupe existed) are ignored,
// so enabling dedupe never skips anything it has no evidence about.
func (idx *Index) Seed(all []results.Result) {
	idx.mu.Lock()
	defer idx.mu.Unlock()
	for _, r := range all {
		if r.Fingerprint == "" {
			continue
		}
		// Host-scoping: when this index has a host, ignore results from any other
		// host (including un-stamped pre-G3 results, whose empty host never matches).
		if idx.hostID != "" && !host.SameHost(r.Host, idx.hostID) {
			continue
		}
		if r.Status == "keep" {
			idx.improving[r.Fingerprint] = true
		} else {
			// discard, crash, conflict: did not improve.
			idx.nonImproving[r.Fingerprint] = true
		}
	}
}

// BuildIndex returns an index seeded from all.
func BuildIndex(all []results.Result) *Index {
	idx := NewIndex()
	idx.Seed(all)
	return idx
}

// ShouldSkip reports whether a proposed fingerprint has already been tried and
// did not improve. A fingerprint that ever improved is never skipped (it is the
// current best and re-proposing it is the loop's business, not dedupe's).
func (idx *Index) ShouldSkip(fp string) bool {
	if fp == "" {
		return false
	}
	idx.mu.RLock()
	defer idx.mu.RUnlock()
	if idx.improving[fp] {
		return false
	}
	return idx.nonImproving[fp]
}

// Seen reports whether a fingerprint has any recorded outcome at all.
func (idx *Index) Seen(fp string) bool {
	idx.mu.RLock()
	defer idx.mu.RUnlock()
	return idx.nonImproving[fp] || idx.improving[fp]
}

// Mark records a fingerprint's outcome in the live index so a later iteration in
// the same run sees it without re-reading the log.
func (idx *Index) Mark(fp string, improved bool) {
	if fp == "" {
		return
	}
	idx.mu.Lock()
	defer idx.mu.Unlock()
	if improved {
		idx.improving[fp] = true
		delete(idx.nonImproving, fp)
		return
	}
	if !idx.improving[fp] {
		idx.nonImproving[fp] = true
	}
}
