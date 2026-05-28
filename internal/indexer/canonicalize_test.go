package indexer

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestCanonicalizeRoot(t *testing.T) {
	t.Run("empty input", func(t *testing.T) {
		if _, err := CanonicalizeRoot(""); err == nil {
			t.Fatal("expected error for empty path")
		}
	})

	t.Run("nonexistent path", func(t *testing.T) {
		if _, err := CanonicalizeRoot("/nonexistent/path/that/should/not/exist/xyzzy"); err == nil {
			t.Fatal("expected error for missing path")
		}
	})

	t.Run("file instead of directory", func(t *testing.T) {
		f, err := os.CreateTemp("", "canon-*.txt")
		if err != nil {
			t.Fatalf("temp file: %v", err)
		}
		t.Cleanup(func() { os.Remove(f.Name()) })
		if _, err := CanonicalizeRoot(f.Name()); err == nil {
			t.Fatal("expected error for non-directory")
		}
	})

	t.Run("non-git directory returns abs+evalsymlinks", func(t *testing.T) {
		dir := t.TempDir()
		realDir, err := filepath.EvalSymlinks(dir)
		if err != nil {
			t.Fatalf("evalsymlinks: %v", err)
		}
		got, err := CanonicalizeRoot(dir)
		if err != nil {
			t.Fatalf("canonicalize: %v", err)
		}
		if got != realDir {
			t.Errorf("got %s, want %s", got, realDir)
		}
	})

	t.Run("subdirectory collapses to repo root", func(t *testing.T) {
		repo := initRepo(t)
		sub := filepath.Join(repo, "src", "deep", "nested")
		if err := os.MkdirAll(sub, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		got, err := CanonicalizeRoot(sub)
		if err != nil {
			t.Fatalf("canonicalize: %v", err)
		}
		if got != repo {
			t.Errorf("subdirectory: got %s, want %s", got, repo)
		}
	})

	t.Run("linked worktree collapses to main worktree", func(t *testing.T) {
		repo := initRepo(t)
		// A linked worktree must reference a real branch, so create one.
		mustGit(t, repo, "checkout", "-b", "feature")
		mustGit(t, repo, "checkout", "main")
		wtParent := t.TempDir()
		wt := filepath.Join(wtParent, "feature-checkout")
		mustGit(t, repo, "worktree", "add", wt, "feature")

		got, err := CanonicalizeRoot(wt)
		if err != nil {
			t.Fatalf("canonicalize: %v", err)
		}
		if got != repo {
			t.Errorf("linked worktree: got %s, want %s", got, repo)
		}

		// A subdirectory of the linked worktree should ALSO land on the main.
		wtSub := filepath.Join(wt, "src")
		if err := os.MkdirAll(wtSub, 0o755); err != nil {
			t.Fatalf("mkdir: %v", err)
		}
		got, err = CanonicalizeRoot(wtSub)
		if err != nil {
			t.Fatalf("canonicalize subdir: %v", err)
		}
		if got != repo {
			t.Errorf("linked worktree subdir: got %s, want %s", got, repo)
		}
	})

	t.Run("symlinked path resolves to target", func(t *testing.T) {
		repo := initRepo(t)
		linkParent := t.TempDir()
		link := filepath.Join(linkParent, "via-symlink")
		if err := os.Symlink(repo, link); err != nil {
			t.Skipf("symlink unsupported: %v", err)
		}
		got, err := CanonicalizeRoot(link)
		if err != nil {
			t.Fatalf("canonicalize: %v", err)
		}
		if got != repo {
			t.Errorf("symlink: got %s, want %s", got, repo)
		}
	})
}

// initRepo creates a real git repo in a temp dir and returns its
// canonical (symlink-resolved) absolute path.
func initRepo(t *testing.T) string {
	t.Helper()
	raw := t.TempDir()
	repo, err := filepath.EvalSymlinks(raw)
	if err != nil {
		t.Fatalf("evalsymlinks: %v", err)
	}
	mustGit(t, repo, "init", "-b", "main")
	// A worktree must have a commit before linked worktrees can be added.
	mustGit(t, repo, "-c", "user.email=t@example.com", "-c", "user.name=Test",
		"commit", "--allow-empty", "-m", "init")
	return repo
}

func mustGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=t@example.com",
		"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=t@example.com",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}
