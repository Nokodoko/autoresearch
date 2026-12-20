// Package host identifies the machine an experiment ran on, so metrics are only
// compared against results measured on the same host.
//
// The safety property this exists to protect: a metric (e.g. val_bpb) measured on
// one host is not comparable to the same metric on another host — different GPU,
// driver, or time budget changes the number. Dedupe and any cross-run comparison
// must therefore be host-scoped, or a config that did not improve on host A could
// be wrongly skipped on host B where it would have improved.
package host

import (
	"os"
	"os/exec"
	"strings"
	"sync"
)

// Info identifies a host. ID is the stable key used to scope comparisons.
type Info struct {
	Hostname string `json:"hostname"`
	GPU      string `json:"gpu,omitempty"` // best-effort GPU model, empty if undetectable
	ID       string `json:"id"`            // comparison key: hostname (+ GPU when known)
}

var (
	once   sync.Once
	cached Info
)

// Detect returns the current host's identity, computed once and cached.
func Detect() Info {
	once.Do(func() { cached = detect() })
	return cached
}

func detect() Info {
	hn, _ := os.Hostname()
	gpu := detectGPU()
	id := hn
	if gpu != "" {
		id = hn + "|" + gpu
	}
	return Info{Hostname: hn, GPU: gpu, ID: id}
}

// detectGPU returns the first GPU model reported by nvidia-smi, or "" if the
// tool is absent or fails. Best-effort: a missing GPU name only makes the host
// key coarser (hostname-only), which is still safe — it never merges two
// different hostnames.
func detectGPU() string {
	out, err := exec.Command("nvidia-smi", "--query-gpu=name", "--format=csv,noheader").Output()
	if err != nil {
		return ""
	}
	line := strings.TrimSpace(strings.SplitN(string(out), "\n", 2)[0])
	return line
}

// SameHost reports whether two host IDs are comparable. An empty ID is treated
// as "unknown" and never matches a known ID, so an un-stamped result is never
// used to justify skipping a stamped one.
func SameHost(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	return a == b
}
