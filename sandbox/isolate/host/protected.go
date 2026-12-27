package host

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// Protected reports whether rel, under the host directory dir, is a path no
// command may write. A host that writes files into a command's directory
// itself asks it, so that its own file tools are no way round the sandbox.
// Links are followed, as the sandbox follows them.
func Protected(dir, rel string) bool {
	root := resolved(dir)
	target := resolved(filepath.Join(root, filepath.FromSlash(rel)))
	for _, re := range protected {
		match := regexp.MustCompile("(?i)" + re)
		if match.MatchString(filepath.Join(root, filepath.FromSlash(rel))) || match.MatchString(target) {
			return true
		}
	}
	hooks := configuredHooks(root)
	return hooks != "" && within(target, hooks)
}

// resolved is path with the links of its longest existing part followed.
func resolved(path string) string {
	path = filepath.Clean(path)
	rest := ""
	for {
		if r, err := filepath.EvalSymlinks(path); err == nil {
			return filepath.Join(r, rest)
		}
		// A link to nothing yet still leads where it says.
		if to, err := os.Readlink(path); err == nil {
			if !filepath.IsAbs(to) {
				to = filepath.Join(filepath.Dir(path), to)
			}
			return resolved(filepath.Join(to, rest))
		}
		parent := filepath.Dir(path)
		if parent == path {
			return filepath.Join(path, rest)
		}
		rest = filepath.Join(strings.TrimPrefix(path, parent), rest)
		path = parent
	}
}
