package host

import "testing"

func TestDetectNonEmpty(t *testing.T) {
	h := Detect()
	if h.ID == "" {
		t.Fatal("host ID must be non-empty")
	}
	if h.Hostname == "" {
		t.Fatal("hostname must be non-empty")
	}
	// ID is at least the hostname; GPU may or may not be present.
	if len(h.ID) < len(h.Hostname) {
		t.Fatalf("ID %q shorter than hostname %q", h.ID, h.Hostname)
	}
}

func TestDetectCached(t *testing.T) {
	if Detect().ID != Detect().ID {
		t.Fatal("Detect must be stable across calls")
	}
}

func TestSameHost(t *testing.T) {
	if !SameHost("monty", "monty") {
		t.Fatal("identical IDs match")
	}
	if SameHost("monty", "cai") {
		t.Fatal("different IDs do not match")
	}
	// An empty ID is "unknown" and never matches, so an un-stamped result can
	// never justify skipping a stamped one.
	if SameHost("", "monty") || SameHost("monty", "") || SameHost("", "") {
		t.Fatal("empty host never matches")
	}
}
