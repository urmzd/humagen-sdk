package host_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/urmzd/humagen-sdk/sandbox/isolate/host"
)

func TestProtected(t *testing.T) {
	dir := t.TempDir()
	if err := os.Symlink(".git", filepath.Join(dir, "innocent")); err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]bool{
		"a.txt": false, "src/header": false, ".github/workflows/ci.yml": false, ".gitignore": false,
		".git/config": true, ".GIT/hooks/x": true, "sub/.git": true, "innocent/config": true,
		"docs/HEAD": true, "docs/head": true, ".claude/settings.json": true, "a/.vscode/tasks.json": true, ".mcp.json": true,
	} {
		if got := host.Protected(dir, path); got != want {
			t.Errorf("Protected(%q) = %v, want %v", path, got, want)
		}
	}
}

func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

// Git runs programs from more places than .git: a repository of any name, and
// the hooks a configuration names. Each session directory here holds one, or
// is in the repository that does.
func TestProtectedWhereGitRunsFrom(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for name, c := range map[string]struct {
		make      func(t *testing.T, top string)
		dir       string // the session's, below top
		yes, noes []string
	}{
		"a bare repository with worktrees": {func(t *testing.T, top string) {
			gitIn(t, filepath.Join(top, "src"), "init", "-q", "-b", "main")
			gitIn(t, filepath.Join(top, "src"), "commit", "-q", "--allow-empty", "-m", "a")
			gitIn(t, top, "clone", "-q", "--bare", "src", "p/.bare")
			write(t, filepath.Join(top, "p", ".git"), "gitdir: ./.bare\n")
			gitIn(t, filepath.Join(top, "p"), "worktree", "add", "-q", "main")
		}, "p", []string{".bare/config", ".bare/hooks/post-checkout", ".bare/worktrees/main/config.worktree", ".bare"}, []string{"main/a.txt", "config"}},
		"a separate git directory": {func(t *testing.T, top string) {
			gitIn(t, top, "init", "-q", "--separate-git-dir="+filepath.Join(top, "gitdata"), top)
		}, ".", []string{"gitdata/config", "gitdata/hooks/pre-commit"}, []string{"a.txt"}},
		"a bare repository nothing names": {func(t *testing.T, top string) {
			gitIn(t, top, "init", "-q", "--bare", "mirrors/lib.git")
		}, ".", []string{"mirrors/lib.git/config"}, []string{"mirrors/a.txt"}},
		"the inside of a bare repository": {func(t *testing.T, top string) {
			gitIn(t, top, "init", "-q", "--bare", "lib.git")
		}, "lib.git/hooks", []string{"pre-receive"}, nil},
		"a working tree in a bare repository": {func(t *testing.T, top string) {
			gitIn(t, filepath.Join(top, "src"), "init", "-q", "-b", "main")
			gitIn(t, filepath.Join(top, "src"), "commit", "-q", "--allow-empty", "-m", "a")
			gitIn(t, top, "clone", "-q", "--bare", "src", "lib.git")
			gitIn(t, filepath.Join(top, "lib.git"), "worktree", "add", "-q", "tree", "main")
		}, "lib.git/tree", []string{".git"}, []string{"a.txt", "pkg/a.txt"}},
		"settings behind a link": {func(t *testing.T, top string) {
			gitIn(t, filepath.Join(top, "conf"), "init", "-q", top)
			write(t, filepath.Join(top, "conf", "mcp.json"), "{}")
			for link, to := range map[string]string{".mcp.json": "conf/mcp.json", ".claude": "agents", ".vscode": "/usr"} {
				if err := os.Symlink(to, filepath.Join(top, link)); err != nil {
					t.Fatal(err)
				}
			}
		}, ".", []string{"conf/mcp.json", "agents", "agents/settings.json", ".mcp.json"}, []string{"conf/a.json", "a.txt"}},
		"hooks of the repository": {func(t *testing.T, top string) {
			gitIn(t, top, "init", "-q")
			gitIn(t, top, "config", "core.hooksPath", ".githooks")
		}, ".", []string{".githooks/pre-commit", ".githooks"}, []string{"githooks/a", "a.txt"}},
		"hooks of a repository below": {func(t *testing.T, top string) {
			gitIn(t, filepath.Join(top, "svc"), "init", "-q")
			gitIn(t, filepath.Join(top, "svc"), "config", "core.hooksPath", ".githooks")
		}, ".", []string{"svc/.githooks/pre-commit"}, []string{".githooks/pre-commit", "svc/a.txt"}},
		"hooks of the repository around": {func(t *testing.T, top string) {
			gitIn(t, filepath.Join(top, "tools", "hooks"), "init", "-q", top)
			gitIn(t, top, "config", "core.hooksPath", "tools/hooks")
		}, "tools", []string{"hooks/pre-commit"}, []string{"a.txt"}},
		"the inside of the hooks": {func(t *testing.T, top string) {
			gitIn(t, filepath.Join(top, "tools", "hooks", "lib"), "init", "-q", top)
			gitIn(t, top, "config", "core.hooksPath", "tools/hooks")
		}, "tools/hooks/lib", []string{"common.sh"}, nil},
		"hooks behind a link": {func(t *testing.T, top string) {
			gitIn(t, filepath.Join(top, "scripts", "hooks"), "init", "-q", top)
			gitIn(t, top, "config", "core.hooksPath", "tools/hooks")
			for link, to := range map[string]string{"tools": "also", "also": "scripts"} {
				if err := os.Symlink(to, filepath.Join(top, link)); err != nil {
					t.Fatal(err)
				}
			}
		}, ".", []string{"tools/hooks/pre-commit", "scripts/hooks/pre-commit", "tools", "also"}, []string{"scripts/a.sh", "tools/a.sh"}},
		"hooks not there yet": {func(t *testing.T, top string) {
			gitIn(t, top, "init", "-q")
			gitIn(t, top, "config", "core.hooksPath", "tools/hooks")
		}, ".", []string{"tools/hooks/pre-commit", "tools"}, []string{"a.txt"}},
		"a .git file that leads nowhere": {func(t *testing.T, top string) {
			write(t, filepath.Join(top, ".git"), "gitdir: gone/worktrees/x\n")
		}, ".", []string{".git", "gone/worktrees/x/config"}, []string{"a.txt"}},
		"a configuration git cannot read": {func(t *testing.T, top string) {
			gitIn(t, top, "init", "-q")
			write(t, filepath.Join(top, ".git", "config"), "[core\n")
		}, ".", []string{"a.txt"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			top := t.TempDir()
			c.make(t, top)
			dir := filepath.Join(top, c.dir)
			for _, path := range c.yes {
				if !host.Protected(dir, path) {
					t.Errorf("%s may be written", path)
				}
			}
			for _, path := range c.noes {
				if host.Protected(dir, path) {
					t.Errorf("%s may not be written", path)
				}
			}
		})
	}
	t.Run("no git to ask", func(t *testing.T) {
		top := t.TempDir()
		gitIn(t, top, "init", "-q")
		plain := t.TempDir()
		t.Setenv("PATH", t.TempDir())
		if !host.Protected(top, "a.txt") {
			t.Error("a repository whose hooks are unknown may be written")
		}
		if host.Protected(plain, "a.txt") {
			t.Error("a directory with no repository may not be written")
		}
	})
	t.Run("a git that only asks to be installed", func(t *testing.T) {
		top, bin := t.TempDir(), t.TempDir()
		gitIn(t, top, "init", "-q")
		stub := filepath.Join(bin, "git")
		write(t, stub, "#!/bin/sh\necho 'xcode-select: note: No developer tools were found' >&2\nexit 1\n")
		if err := os.Chmod(stub, 0o700); err != nil { //nolint:gosec // it is run
			t.Fatal(err)
		}
		t.Setenv("PATH", bin)
		if !host.Protected(top, "a.txt") {
			t.Error("a repository whose hooks are unknown may be written")
		}
	})
	t.Run("a trace in the environment", func(t *testing.T) {
		top := t.TempDir()
		gitIn(t, top, "init", "-q")
		t.Setenv("GIT_TRACE", "1")
		if host.Protected(top, "a.txt") {
			t.Error("a trace was taken for an error")
		}
	})
	t.Run("another repository in the environment", func(t *testing.T) {
		top, other := t.TempDir(), t.TempDir()
		gitIn(t, top, "init", "-q")
		gitIn(t, top, "config", "core.hooksPath", ".githooks")
		gitIn(t, other, "init", "-q")
		t.Setenv("GIT_DIR", filepath.Join(other, ".git"))
		if !host.Protected(top, ".githooks/pre-commit") {
			t.Error("GIT_DIR hid the repository's own hooks")
		}
	})
}

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}
