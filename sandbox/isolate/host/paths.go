package host

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/urmzd/humagen-sdk/sandbox/isolate"
)

// protected are the names no command may write, anywhere it can write at
// all: what is written under them later runs as the person, unconfined.
//
// A rule judges the names an operation gives, never what lies below a moved
// directory. So each name here is one that nothing a command writes can
// contain, so that there is never such a tree to move:
//
//   - .git, whole. Too much in it runs something (hooks, configuration, a
//     rebase's todo list, a submodule's record) to open it in part;
//   - a file named HEAD, without which no directory is a repository, so that
//     none can be assembled elsewhere;
//   - the files editors and coding agents run from a project.
//
// macOS matches the name the file system holds, so another spelling in
// another case is refused too.
var protected = []string{
	`/\.git(/|$)`,
	`/HEAD$`,
	`/\.(claude|codex|cursor|gemini|vscode|zed|idea|husky)(/|$)`,
	`/\.mcp\.json$`,
}

func pathOf(env []string) string {
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "PATH="); ok {
			return v
		}
	}
	return ""
}

// hostDir resolves a host directory a command names, or refuses one that
// would open the home directory or a denied path.
func (i *instance) hostDir(raw string) (string, error) {
	dir, err := filepath.EvalSymlinks(raw)
	if err != nil {
		return "", fmt.Errorf("%w: host directory %q cannot be resolved", isolate.ErrInvalidCommand, raw)
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return "", fmt.Errorf("%w: host directory %q is not a directory", isolate.ErrInvalidCommand, raw)
	}
	// The caller names the directory itself. Following a link here would
	// let an earlier command swap one in and widen the next command's reach.
	if !strings.EqualFold(dir, filepath.Clean(raw)) {
		return "", fmt.Errorf("%w: host directory %q is reached through a link; name %q", isolate.ErrInvalidCommand, raw, dir)
	}
	home, err := homeDir()
	if err != nil {
		return "", fmt.Errorf("%w: host: %w", isolate.ErrStart, err)
	}
	if dir == "/" || within(home, dir) {
		return "", fmt.Errorf("%w: host directory %q holds the home directory", isolate.ErrInvalidCommand, raw)
	}
	for _, d := range append([]string{i.root}, i.denied...) {
		if within(dir, d) || within(d, dir) {
			return "", fmt.Errorf("%w: host directory %q overlaps %q, which is not for commands", isolate.ErrInvalidCommand, raw, d)
		}
	}
	return dir, nil
}

// within reports whether path is dir or below it. It ignores case, as the
// usual macOS file system does, which errs towards refusing.
func within(path, dir string) bool {
	path, dir = strings.ToLower(path), strings.ToLower(dir)
	return path == dir || strings.HasPrefix(path, strings.TrimSuffix(dir, "/")+"/")
}

// linkedRepository is the repository of a linked worktree at dir, which is
// outside it, or empty. The repository must name dir back, so a .git file
// alone opens nothing.
func linkedRepository(dir string) string {
	dotgit := filepath.Join(dir, ".git")
	record, ok := gitPath(dotgit, "gitdir: ", dir)
	if !ok {
		return ""
	}
	common, ok := gitPath(filepath.Join(record, "commondir"), "", record)
	if !ok || filepath.Dir(record) != filepath.Join(common, "worktrees") {
		return ""
	}
	if back, ok := gitPath(filepath.Join(record, "gitdir"), "", record); !ok || !strings.EqualFold(back, dotgit) {
		return ""
	}
	return common
}

// configuredHooks is where the repository's configuration says its hooks
// are, or empty. Git only reads configuration to answer this.
func configuredHooks(dir string) string {
	cmd := exec.Command("git", "-C", dir, "config", "--path", "--get", "core.hooksPath") //nolint:gosec // dir is the caller's own directory
	out, err := cmd.Output()
	path := strings.TrimRight(string(out), "\n")
	if err != nil || path == "" {
		return ""
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(dir, path)
	}
	return resolved(path)
}

// gitPath reads the path a git pointer file holds, relative to base.
func gitPath(file, prefix, base string) (string, bool) {
	if info, err := os.Lstat(file); err != nil || !info.Mode().IsRegular() || info.Size() > 4096 {
		return "", false
	}
	raw, err := os.ReadFile(file) //nolint:gosec // a repository file of a directory the caller named
	if err != nil {
		return "", false
	}
	path, ok := strings.CutPrefix(strings.TrimSpace(string(raw)), prefix)
	if !ok || path == "" {
		return "", false
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(base, path)
	}
	// The last element may be a file; resolve what exists.
	resolved, err := filepath.EvalSymlinks(path)
	return resolved, err == nil
}
