package host

import (
	"fmt"
	"os"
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
// Another spelling in another case is refused too.
//
// A repository under another name than .git, and hooks kept in the working
// tree, are found before each command instead (guard).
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

// above are the directories between path and dir. None may be moved aside,
// edited where no rule names it, and moved back.
func above(path, dir string) []string {
	var out []string
	for up := filepath.Dir(path); up != dir && within(up, dir); up = filepath.Dir(up) {
		out = append(out, up)
	}
	return out
}
