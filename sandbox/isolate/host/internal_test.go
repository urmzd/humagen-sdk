package host

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"testing"
)

// A caller that cannot free an instance calls Close again, and its place in
// a pool is free once that works.
func TestCloseTriesAgain(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes what a directory's mode keeps")
	}
	i := &instance{id: "x", root: t.TempDir(), done: make(chan struct{})}
	if err := i.layout(nil); err != nil {
		t.Fatal(err)
	}
	held := filepath.Join(i.root, "work", "held")
	if err := os.MkdirAll(filepath.Join(held, "a"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(held, 0o500); err != nil { //nolint:gosec // a directory needs its search bit
		t.Fatal(err)
	}
	if err := i.Close(context.Background()); err == nil {
		t.Fatal("the first Close removed a directory it could not write")
	}
	if err := os.Chmod(held, 0o700); err != nil { //nolint:gosec // as above
		t.Fatal(err)
	}
	if err := i.Close(context.Background()); err != nil {
		t.Fatalf("the second Close: %v", err)
	}
	if _, err := os.Stat(i.root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the instance's directory is still there: %v", err)
	}
	if err := i.Close(context.Background()); err != nil {
		t.Fatalf("a Close after that: %v", err)
	}
}

// ".." goes up from where the names before it lead, so another link in the
// place of one would lead git elsewhere.
func TestGuardKeepsWhatDotDotGoesUpFrom(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"x/y", "githooks", "far/end", "far/githooks", ".git/hooks", "conf", "pkg"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for link, to := range map[string]string{"hop": "far/end", "pkg/.mcp.json": "../conf/mcp.json"} {
		if err := os.Symlink(to, filepath.Join(root, link)); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := exec.Command("git", "-C", root, "init", "-q").CombinedOutput(); err != nil { //nolint:gosec // the test's own directory
		t.Fatalf("%v: %s", err, out)
	}
	for _, c := range []struct {
		hooks, whole string
		passed       []string
	}{
		{"githooks", "githooks", nil},
		{"x/../githooks", "githooks", []string{"x"}},
		{"x/y/../../githooks", "githooks", []string{"x/y", "x"}},
		{root + "/x/../githooks", "githooks", []string{"x"}},
		{"hop/../githooks", "far/githooks", []string{"far/end"}},
	} {
		if out, err := exec.Command("git", "-C", root, "config", "core.hooksPath", c.hooks).CombinedOutput(); err != nil { //nolint:gosec // as above
			t.Fatalf("%v: %s", err, out)
		}
		g, err := guard(root, true)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(g.whole, filepath.Join(root, c.whole)) {
			t.Errorf("%s: guards %q, want %s among them", c.hooks, g.whole, c.whole)
		}
		var want []string
		for _, path := range c.passed {
			want = append(want, filepath.Join(root, path))
		}
		// pkg is not one: moved, it takes its link along.
		if !slices.Equal(g.passed, want) {
			t.Errorf("%s: goes up from %q, want %q", c.hooks, g.passed, want)
		}
	}
}

// A profile's matcher has no option to ignore case.
func TestAnyCase(t *testing.T) {
	for _, re := range protected {
		spelled := regexp.MustCompile(anyCase(re))
		for path, want := range map[string]bool{
			"/r/.git/config": true, "/r/.GIT/config": true, "/r/.Git": true, "/r/docs/HEAD": true, "/r/docs/Head": true,
			"/r/.VSCODE/tasks.json": true, "/r/.Claude": true, "/r/.MCP.json": true,
			"/r/.gitignore": false, "/r/.github/x": false, "/r/ahead": false, "/r/header": false, "/r/.mcpxjson": false,
		} {
			if got := regexp.MustCompile("(?i)" + re).MatchString(path); got != spelled.MatchString(path) {
				t.Errorf("%s on %s: %v, want %v", re, path, !got, got)
			}
			if !want && spelled.MatchString(path) {
				t.Errorf("%s refuses %s", re, path)
			}
		}
	}
}
