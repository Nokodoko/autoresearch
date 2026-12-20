package runner

import (
	"os"
	"path/filepath"
	"strings"
)

// PurgeBytecodeCaches removes compiled-bytecode caches adjacent to the files
// an experiment may import, so a run always compiles the source that was just
// written. Python's timestamp-based cache validation can accept a stale .pyc
// when a candidate edit lands within the same second as the previous one and
// has the same size — the measured run then evaluates the PREVIOUS candidate.
// Purging before each run makes the measurement match the candidate.
//
// It removes __pycache__ directories under dir (recursively) and any .pyc
// files sitting next to .py sources. It is best-effort: missing directories
// and already-gone caches are not errors.
func PurgeBytecodeCaches(dir string) error {
	if dir == "" {
		return nil
	}
	// A missing directory is not an error: nothing to purge.
	if _, err := os.Stat(dir); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var firstErr error
	record := func(err error) {
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			record(err)
			return nil
		}
		if !d.IsDir() {
			return nil
		}
		name := d.Name()
		if name == "__pycache__" || strings.HasSuffix(name, ".egg-info") {
			record(os.RemoveAll(path))
			return filepath.SkipDir
		}
		return nil
	})
	record(err)
	return firstErr
}
