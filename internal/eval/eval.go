// Package eval implements the Recurva X/Y evaluation separation: a
// method-visible calibration channel (X) and a sealed held-out channel (Y),
// plus the noise-aware retention gate and the generalization-gap diagnostic
// from the paper (arXiv:2612.29132).
package eval

import (
	"sync"
	"time"
)

// Record is one evaluation record: the metric measured at an iteration, the
// keep/discard/crash status the method saw, and a human-readable description.
type Record struct {
	Iteration   int       `json:"iteration"`
	Metric      float64   `json:"metric"`
	Status      string    `json:"status"`
	Description string    `json:"description"`
	Timestamp   time.Time `json:"timestamp"`
}

// Channel holds two logically separated evaluation stores: X (visible to the
// method) and Y (sealed held-out). All methods are safe for concurrent use.
type Channel struct {
	mu sync.Mutex
	x  []Record
	y  []Record
}

// NewChannel creates an empty evaluation channel.
func NewChannel() *Channel {
	return &Channel{}
}

// AppendX adds a record to the visible X channel.
func (c *Channel) AppendX(r Record) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.x = append(c.x, r)
}

// AppendY adds a record to the sealed Y channel.
func (c *Channel) AppendY(r Record) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.y = append(c.y, r)
}

// Visible returns a copy of the X channel: the records the method may read.
func (c *Channel) Visible() []Record {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]Record, len(c.x))
	copy(out, c.x)
	return out
}

// Sealed returns a copy of the Y channel: held-out records for retention
// decisions and diagnostics only. Methods must never call this; the method's
// decisions are made from Visible alone (Recurva X/Y separation).
func (c *Channel) Sealed() []Record {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]Record, len(c.y))
	copy(out, c.y)
	return out
}

// Reset clears both channels.
func (c *Channel) Reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.x = nil
	c.y = nil
}
