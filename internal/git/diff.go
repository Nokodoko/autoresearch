package git

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// ApplyFileContent writes new content to a file, creating it if necessary.
// This is the primary way to apply LLM-proposed changes -- the LLM sends
// complete file content rather than unified diffs for reliability.
//
// The filename is model-provided, so it is confined to dir: absolute paths,
// paths that escape dir after cleaning ("../x", "a/../../x"), and final
// components that are symlinks resolving outside dir are all rejected.
func ApplyFileContent(dir, filename, content string) error {
	path, err := confinedPath(dir, filename)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("creating parent directory: %w", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		return fmt.Errorf("writing file %s: %w", path, err)
	}
	return nil
}

// confinedPath resolves filename against dir and verifies the result stays
// inside dir. It rejects absolute filenames, paths that escape dir after
// filepath.Clean, and a final path component that is a symlink pointing
// outside dir.
func confinedPath(dir, filename string) (string, error) {
	if filepath.IsAbs(filename) {
		return "", fmt.Errorf("refusing absolute filename %q", filename)
	}
	cleanDir := filepath.Clean(dir)
	path := filepath.Clean(filepath.Join(cleanDir, filename))
	if path != cleanDir && !strings.HasPrefix(path, cleanDir+string(os.PathSeparator)) {
		return "", fmt.Errorf("refusing path %q: escapes %s", filename, cleanDir)
	}
	// A final component that is a symlink must resolve inside dir.
	if fi, err := os.Lstat(path); err == nil && fi.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(path)
		if err != nil {
			return "", fmt.Errorf("reading symlink %s: %w", path, err)
		}
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(path), target)
		}
		resolved := filepath.Clean(target)
		if resolved != cleanDir && !strings.HasPrefix(resolved, cleanDir+string(os.PathSeparator)) {
			return "", fmt.Errorf("refusing symlink %q: resolves outside %s", filename, cleanDir)
		}
	}
	return path, nil
}

// ReadFileContent reads the content of a file.
func ReadFileContent(dir, filename string) (string, error) {
	path := filepath.Join(dir, filename)
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("reading file %s: %w", path, err)
	}
	return string(data), nil
}

// ApplyPatch applies a unified diff patch using git apply.
func (g *Ops) ApplyPatch(dir, patch string) error {
	// Write patch to temp file
	tmpFile := filepath.Join(dir, ".autoresearch-patch.tmp")
	if err := os.WriteFile(tmpFile, []byte(patch), 0o644); err != nil {
		return fmt.Errorf("writing patch file: %w", err)
	}
	defer os.Remove(tmpFile)

	_, err := g.runIn(dir, "apply", "--stat", tmpFile)
	if err != nil {
		return fmt.Errorf("applying patch: %w", err)
	}

	_, err = g.runIn(dir, "apply", tmpFile)
	return err
}
