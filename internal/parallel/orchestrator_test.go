package parallel

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/n0ko/autoresearch/internal/git"
)

// runGit executes a git command in dir and fails the test on error.
func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@test.com",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@test.com",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// R3: the parallel orchestrator's branch naming must produce sibling refs, not
// refs nested under an existing branch ref. "autoresearch/exp-1-ch0" is
// impossible in git (a ref cannot live under an existing ref); the sibling
// form "autoresearch-exp-1-ch0" must work. This test creates a base branch,
// then creates worktrees for two channel branches with the new naming and
// asserts both succeed.
func TestChannelBranchNamingWorktreeCreation(t *testing.T) {
	base := t.TempDir()
	runGit(t, base, "init", "-b", "main")
	runGit(t, base, "config", "user.email", "test@test.com")
	runGit(t, base, "config", "user.name", "Test")
	if err := os.WriteFile(filepath.Join(base, "f.txt"), []byte("base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, base, "add", "-A")
	runGit(t, base, "commit", "-m", "initial")

	ops := git.NewOps(base)

	// Base experiment branch, as the orchestrator does.
	baseBranch := "autoresearch"
	if err := ops.CreateBranch(baseBranch); err != nil {
		t.Fatalf("creating base branch: %v", err)
	}

	wtDir := filepath.Join(t.TempDir(), "worktrees")

	// The OLD naming nests a ref under the branch ref: git cannot create it.
	oldName := "autoresearch/exp-1-ch0"
	if _, err := ops.CreateWorktree(wtDir, oldName); err == nil {
		t.Fatal("old nested branch naming unexpectedly succeeded; git should reject it")
	}

	// The NEW sibling naming must succeed for two channels.
	for _, ch := range []int{0, 1} {
		name := fmt.Sprintf("autoresearch-exp-1-ch%d", ch)
		wt, err := ops.CreateWorktree(wtDir, name)
		if err != nil {
			t.Fatalf("channel %d worktree creation failed with sibling naming %q: %v", ch, name, err)
		}
		if wt.Branch != name {
			t.Errorf("worktree branch = %q, want %q", wt.Branch, name)
		}
		if _, err := os.Stat(filepath.Join(wt.Path, "f.txt")); err != nil {
			t.Errorf("worktree %q missing base file: %v", name, err)
		}
	}
}
