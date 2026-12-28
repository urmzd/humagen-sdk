package host

import (
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
)

// protectedNames are the protected names in any case.
var protectedNames = func() []*regexp.Regexp {
	out := make([]*regexp.Regexp, len(protected))
	for i, re := range protected {
		out[i] = regexp.MustCompile("(?i)" + re)
	}
	return out
}()

// isProtected reports whether a protected name is in path.
func isProtected(path string) bool {
	for _, re := range protectedNames {
		if re.MatchString(path) {
			return true
		}
	}
	return false
}

// anyCase is re for a matcher that has no option to ignore case: each letter
// in it becomes both of its cases.
func anyCase(re string) string {
	var b strings.Builder
	for _, r := range re {
		if up, low := unicode.ToUpper(r), unicode.ToLower(r); up != low {
			b.WriteString("[" + string(up) + string(low) + "]")
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// Protected reports whether rel, under the host directory dir, is a path no
// command may write. A host that writes files into a command's directory
// itself asks it, so that its own file tools are no way round the sandbox.
// Links are followed, as the sandbox follows them, and one that leads out of
// dir is protected. Where git cannot say what
// it runs from dir, everything is protected, as no command starts there.
func Protected(dir, rel string) bool {
	root, _, _ := follow("/", dir)
	asked := root + "/" + strings.TrimRight(filepath.FromSlash(rel), "/")
	end, _, _ := follow("/", asked)
	named := filepath.Join(root, filepath.FromSlash(rel))
	if !within(end, root) || isProtected(named) || isProtected(end) {
		return true
	}
	g, err := guard(root, false)
	if err != nil {
		return true
	}
	for _, path := range g.whole {
		if within(end, path) {
			return true
		}
	}
	// The entry itself, for a caller that replaces or removes a link.
	entry := end
	if up, name := filepath.Split(asked); name != "." && name != ".." {
		parent, _, _ := follow("/", up)
		entry = filepath.Join(parent, name)
	}
	for _, path := range g.turns {
		if strings.EqualFold(entry, path) {
			return true
		}
	}
	return false
}
