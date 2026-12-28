package host

import (
	"strings"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// folded is path as the usual macOS file system compares names: accents apart
// from their letters, and every case of a letter as one, which lowercasing
// does not do (the long s is an s). Where names are compared more strictly it
// errs towards refusing.
func folded(path string) string {
	return norm.NFD.String(cases.Fold().String(norm.NFD.String(path)))
}

// sameName reports whether the two paths can name one file.
func sameName(a, b string) bool { return folded(a) == folded(b) }

// within reports whether path is dir or below it.
func within(path, dir string) bool {
	path, dir = folded(path), folded(dir)
	return path == dir || strings.HasPrefix(path, strings.TrimSuffix(dir, "/")+"/")
}
