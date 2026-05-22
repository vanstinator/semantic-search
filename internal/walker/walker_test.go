package walker

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"testing"
)

// newRepo creates a git repository in a temp dir containing the given files
// (repo-relative path -> contents). Files are left untracked on purpose:
// `git ls-files --others` still enumerates them, so Walk sees them without
// the test needing to stage or commit anything.
func newRepo(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()

	if out, err := exec.Command("git", "-C", root, "init").CombinedOutput(); err != nil {
		t.Fatalf("git init: %v\n%s", err, out)
	}

	for rel, content := range files {
		abs := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
			t.Fatalf("mkdir for %s: %v", rel, err)
		}
		if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
			t.Fatalf("write %s: %v", rel, err)
		}
	}
	return root
}

// walkPaths runs Walk and returns the sorted RelPath of every result.
func walkPaths(t *testing.T, root string) []string {
	t.Helper()
	files, err := Walk(context.Background(), root, Options{})
	if err != nil {
		t.Fatalf("Walk: %v", err)
	}
	out := make([]string, len(files))
	for i, f := range files {
		out[i] = f.RelPath
	}
	sort.Strings(out)
	return out
}

func TestWalkSemanticIgnoreExcludesTrackedTree(t *testing.T) {
	root := newRepo(t, map[string]string{
		"main.go":                 "package main",
		"internal/a.go":           "package internal",
		".agents/skills/skill.go": "package skills",
		".semanticignore":         ".agents/\n",
	})

	got := walkPaths(t, root)
	want := []string{"internal/a.go", "main.go"}
	if !slices.Equal(got, want) {
		t.Errorf("Walk paths = %v, want %v (.agents/ tree should be excluded)", got, want)
	}
}

func TestWalkSemanticIgnoreNegation(t *testing.T) {
	root := newRepo(t, map[string]string{
		"docs/skip.md": "# skip",
		"docs/keep.md": "# keep",
		".semanticignore": "docs/\n" +
			"!docs/keep.md\n",
	})

	got := walkPaths(t, root)
	want := []string{"docs/keep.md"}
	if !slices.Equal(got, want) {
		t.Errorf("Walk paths = %v, want %v (negation should re-include keep.md)", got, want)
	}
}

func TestWalkNoIgnoreFile(t *testing.T) {
	root := newRepo(t, map[string]string{
		"main.go":       "package main",
		"internal/a.go": "package internal",
	})

	got := walkPaths(t, root)
	want := []string{"internal/a.go", "main.go"}
	if !slices.Equal(got, want) {
		t.Errorf("Walk paths = %v, want %v (a missing .semanticignore must not error)", got, want)
	}
}
