// Package walker enumerates the files in a project that are candidates for
// indexing. It defers to git's ignore semantics by shelling out to
// `git ls-files`, which respects .gitignore, nested ignores, and global
// excludes without us reimplementing them.
//
// On top of git's ignores, a project may carry a .semanticignore file at its
// root: a .gitignore-syntax list of paths to exclude from indexing only. This
// is the lever for dropping files that are deliberately committed but make
// poor retrieval targets — generated code, vendored docs, fixture trees —
// which git itself has no reason to ignore.
package walker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	ignore "github.com/sabhiram/go-gitignore"
)

// ignoreFileName is the per-project ignore file, read from the project root.
const ignoreFileName = ".semanticignore"

// File is a candidate for indexing.
type File struct {
	// AbsPath is the absolute filesystem path.
	AbsPath string
	// RelPath is the path relative to the project root, as reported by git.
	RelPath string
	// Language is a stable identifier ("go", "typescript", "markdown", ...) the
	// chunker uses to dispatch between AST and text strategies. Empty means
	// "unknown" — the caller may still index it as plain text.
	Language string
	// SizeBytes is the on-disk size at the time of walking.
	SizeBytes int64
}

// Options tunes filtering behavior.
type Options struct {
	// MaxBytes drops files larger than this (default 1 MiB). Minified bundles,
	// vendored blobs, and lockfiles are rarely useful as retrieval targets and
	// blow up embedding cost.
	MaxBytes int64
	// IncludeUnknown, if true, returns files whose extension does not map to a
	// known language. The chunker will treat them as text.
	IncludeUnknown bool
}

const defaultMaxBytes = 1 << 20 // 1 MiB

// Walk enumerates indexable files under root.
func Walk(ctx context.Context, root string, opts Options) ([]File, error) {
	if opts.MaxBytes == 0 {
		opts.MaxBytes = defaultMaxBytes
	}

	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("walker: abs root: %w", err)
	}

	rels, err := gitListFiles(ctx, absRoot)
	if err != nil {
		return nil, err
	}

	ignored, err := loadIgnore(absRoot)
	if err != nil {
		return nil, err
	}

	out := make([]File, 0, len(rels))
	for _, rel := range rels {
		// git ls-files only applies its --exclude flags to untracked files,
		// so .semanticignore is the only thing that can drop tracked ones.
		if ignored != nil && ignored.MatchesPath(rel) {
			continue
		}

		abs := filepath.Join(absRoot, rel)

		info, err := os.Lstat(abs)
		if err != nil {
			// File was removed between `git ls-files` and our stat; skip.
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return nil, fmt.Errorf("walker: stat %s: %w", rel, err)
		}
		if !info.Mode().IsRegular() {
			continue
		}
		if info.Size() > opts.MaxBytes {
			continue
		}

		lang := languageForPath(rel)
		if lang == "" && !opts.IncludeUnknown {
			continue
		}

		out = append(out, File{
			AbsPath:   abs,
			RelPath:   rel,
			Language:  lang,
			SizeBytes: info.Size(),
		})
	}
	return out, nil
}

// gitListFiles returns repo-tracked and untracked-but-not-ignored paths,
// relative to root, using null delimiters so filenames with newlines or
// special characters are handled safely.
func gitListFiles(ctx context.Context, root string) ([]string, error) {
	cmd := exec.CommandContext(ctx, "git",
		"-C", root,
		"ls-files",
		"-z",
		"--cached",
		"--others",
		"--exclude-standard",
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("walker: git ls-files: %w (%s)", err, strings.TrimSpace(stderr.String()))
	}

	raw := stdout.Bytes()
	if len(raw) == 0 {
		return nil, nil
	}
	// Trailing NUL after the final entry — trim before splitting.
	if raw[len(raw)-1] == 0 {
		raw = raw[:len(raw)-1]
	}
	parts := bytes.Split(raw, []byte{0})
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if len(p) == 0 {
			continue
		}
		out = append(out, string(p))
	}
	return out, nil
}

// loadIgnore reads <root>/.semanticignore. A missing file is not an error —
// it just means nothing beyond git's own ignores is excluded, and a nil
// matcher is returned. Patterns use .gitignore syntax (anchoring, **,
// trailing-slash directory matches, and ! negation) and are matched against
// repo-relative paths.
func loadIgnore(root string) (*ignore.GitIgnore, error) {
	matcher, err := ignore.CompileIgnoreFile(filepath.Join(root, ignoreFileName))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("walker: read %s: %w", ignoreFileName, err)
	}
	return matcher, nil
}

// languageForPath maps a file path to a language identifier. Returns "" if
// unknown. The chunker uses this to pick AST vs line-based chunking.
func languageForPath(path string) string {
	name := strings.ToLower(filepath.Base(path))

	if lang, ok := filenameToLanguage[name]; ok {
		return lang
	}
	ext := strings.ToLower(filepath.Ext(name))
	return extensionToLanguage[ext]
}

var extensionToLanguage = map[string]string{
	".go":    "go",
	".ts":    "typescript",
	".tsx":   "tsx",
	".js":    "javascript",
	".jsx":   "jsx",
	".mjs":   "javascript",
	".cjs":   "javascript",
	".py":    "python",
	".rb":    "ruby",
	".rs":    "rust",
	".java":  "java",
	".kt":    "kotlin",
	".swift": "swift",
	".c":     "c",
	".h":     "c",
	".cc":    "cpp",
	".cpp":   "cpp",
	".cxx":   "cpp",
	".hpp":   "cpp",
	".cs":    "csharp",
	".php":   "php",
	".scala": "scala",
	".sh":    "bash",
	".bash":  "bash",
	".zsh":   "bash",
	".sql":   "sql",
	".md":    "markdown",
	".mdx":   "markdown",
	".rst":   "text",
	".txt":   "text",
	".yaml":  "yaml",
	".yml":   "yaml",
	".toml":  "toml",
	".json":  "json",
	".html":  "html",
	".css":   "css",
	".scss":  "css",
}

var filenameToLanguage = map[string]string{
	"dockerfile": "dockerfile",
	"makefile":   "make",
}
