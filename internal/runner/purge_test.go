package runner

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestPurgeRemovesStaleBytecode reproduces the R1 scenario: a module is
// imported by the experiment script, its bytecode cache is populated, then the
// source is edited. Without purging, a same-second same-size edit can make
// Python evaluate the cached (previous) source. With the purge wired into
// RunIn, every run must evaluate the current source.
func TestPurgeRemovesStaleBytecode(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available")
	}
	dir := t.TempDir()
	write := func(name, content string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("params.py", "A = 1\nB = 1\n")
	write("exp.py", "import params\nprint(params.A * 3 + params.B)\n")

	r := New("python3", "exp.py", 30*time.Second, dir)

	// First run: populates __pycache__ with A=1 (score 4).
	first := r.Run(context.Background())
	if !strings.Contains(first.Output, "4") {
		t.Fatalf("first run output = %q, want 4", first.Output)
	}
	if _, err := os.Stat(filepath.Join(dir, "__pycache__")); err != nil {
		t.Fatalf("expected __pycache__ after first run: %v", err)
	}

	// Edit to A=3 (same length as A=1, so timestamp+size validation alone
	// cannot be relied on). The purge in RunIn must remove the stale cache.
	write("params.py", "A = 3\nB = 1\n")
	second := r.Run(context.Background())
	if !strings.Contains(second.Output, "10") {
		t.Fatalf("second run output = %q, want 10 (stale cache would give 4)", second.Output)
	}
}

// TestPurgeBytecodeCachesUnit checks the purge directly: caches under the
// directory are removed, unrelated files are not, and a missing directory is
// not an error.
func TestPurgeBytecodeCachesUnit(t *testing.T) {
	dir := t.TempDir()
	cache := filepath.Join(dir, "pkg", "__pycache__")
	if err := os.MkdirAll(cache, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cache, "params.cpython-312.pyc"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	keep := filepath.Join(dir, "params.py")
	if err := os.WriteFile(keep, []byte("A = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := PurgeBytecodeCaches(dir); err != nil {
		t.Fatalf("PurgeBytecodeCaches: %v", err)
	}
	if _, err := os.Stat(cache); !os.IsNotExist(err) {
		t.Fatalf("__pycache__ still present after purge")
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("source file removed by purge: %v", err)
	}
	if err := PurgeBytecodeCaches(filepath.Join(dir, "does-not-exist")); err != nil {
		t.Fatalf("missing dir should not error: %v", err)
	}
}
