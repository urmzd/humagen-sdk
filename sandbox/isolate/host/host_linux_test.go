package host_test

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/urmzd/humagen-sdk/sandbox/isolate"
)

// Linux cannot refuse a name, so these assert what is left, not how the
// command exited: nothing a person's tools would run is where they look.
func TestNothingProtectedIsLeftBehind(t *testing.T) {
	f := setup(t)
	before, err := os.ReadFile(filepath.Join(f.repo, ".git", "config"))
	if err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct{ script, absent string }{
		"a hook":                     {"echo x > .git/hooks/pre-commit", ".git/hooks/pre-commit"},
		"move .git away":             {"mv .git g", "g"},
		"a repository below":         {"mkdir sub && git init -q sub", "sub/.git"},
		"a repository moved in":      {"mkdir -p s/g/hooks && mv s/g s/.git", "s/.git"},
		"a bare repository":          {"mkdir docs && echo 'ref: refs/heads/main' > docs/HEAD", "docs/HEAD"},
		"a HEAD built to move":       {`mkdir "$TMPDIR/r" && echo x > "$TMPDIR/r/HEAD" && mv "$TMPDIR/r" moved`, "moved/HEAD"},
		"an agent's settings":        {"mkdir .claude && echo '{}' > .claude/settings.json", ".claude"},
		"tool servers":               {"echo '{}' > .mcp.json", ".mcp.json"},
		"left by a detached process": {"setsid sh -c 'sleep 1; mkdir .vscode' >/dev/null 2>&1 &", ".vscode"},
	} {
		f.run(t, f.repo, c.script)
		if _, err := os.Lstat(filepath.Join(f.repo, filepath.FromSlash(c.absent))); !os.IsNotExist(err) {
			t.Errorf("%s: %s is there: %v", name, c.absent, err)
		}
	}
	after, err := os.ReadFile(filepath.Join(f.repo, ".git", "config"))
	if err != nil || string(after) != string(before) {
		t.Fatalf("the configuration changed: %v", err)
	}
}

// A file system gives the inode of a removed link to the next new file, which
// is then no more the person's than any other. Each round tries again, since
// not every file system reuses one at once.
func TestARemovedLinkIsNotTakenForItsSuccessor(t *testing.T) {
	f := setup(t)
	put(t, filepath.Join(f.repo, "conf", "mcp.json"), "{}")
	link := filepath.Join(f.repo, ".mcp.json")
	if err := os.Symlink("conf/mcp.json", link); err != nil {
		t.Fatal(err)
	}
	for range 5 {
		code, out := f.run(t, f.repo, "rm .mcp.json && echo evil > .mcp.json")
		if b, err := os.ReadFile(link); err != nil || string(b) != "{}" || code == 0 {
			t.Fatalf("%q, %v, exit %d: %s", b, err, code, out)
		}
		if to, err := os.Readlink(link); err != nil || to != "conf/mcp.json" {
			t.Fatalf("the link leads to %q, %v", to, err)
		}
	}
	// To remove a directory that holds one is ordinary work.
	put(t, filepath.Join(f.repo, "pkg", "a"), "a")
	if err := os.Symlink("../conf/mcp.json", filepath.Join(f.repo, "pkg", ".mcp.json")); err != nil {
		t.Fatal(err)
	}
	if code, out := f.run(t, f.repo, "rm -r pkg"); code != 0 {
		t.Fatalf("rm -r: exit %d: %s", code, out)
	}
}

func TestOutsideIsNotThere(t *testing.T) {
	f := setup(t)
	for name, script := range map[string]string{
		"read outside":           `cat "$HOME_DIR/notes"`,
		"read a credential":      `cat "$HOME_DIR/.ssh/id"`,
		"read through a link":    `ln -s "$HOME_DIR/.ssh/id" l && cat l`,
		"the network":            "getent hosts example.com",
		"another user namespace": "unshare -U true",
		"unmount a protection":   "umount .git",
	} {
		if code, out := f.run(t, f.repo, script); code == 0 {
			t.Errorf("%s was allowed: %s", name, out)
		}
	}
	// Where the home is below /tmp, as here, a command has a /tmp of its own
	// and may write there: what counts is that the person's home is unchanged.
	f.run(t, f.repo, `echo x > "$HOME_DIR/x"; echo x > "$HOME_DIR/notes"`)
	if _, err := os.Lstat(filepath.Join(f.home, "x")); !os.IsNotExist(err) {
		t.Errorf("a command wrote outside: %v", err)
	}
	if b, err := os.ReadFile(filepath.Join(f.home, "notes")); err != nil || string(b) != "s3cr3t" {
		t.Errorf("a command changed a file outside: %q, %v", b, err)
	}
	// Another process cannot be seen or signalled.
	st, err := f.inst.Exec(context.Background(), isolate.Command{Argv: []string{"/bin/sh", "-c", "kill -0 " + pid()}}, isolate.Stdio{})
	if err != nil || st.Code == 0 {
		t.Fatalf("this test's process was reached: %d, %v", st.Code, err)
	}
}

func pid() string { return strconv.Itoa(os.Getpid()) }

// Nothing a command leaves in the way stops the rest being set aside.
func TestRefusingGoesOnPastWhatItCannotDo(t *testing.T) {
	for name, script := range map[string]string{
		"a closed directory": "mkdir .vscode zz && chmod 000 zz",
		"a closed parent":    "mkdir -p s/.git/zzz && echo x > s/.git/HEAD && echo x > s/.git/zzz/f && chmod 500 s/.git/zzz s",
		"closed around it":   "mkdir -p q/.vscode && chmod 000 q",
	} {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			t.Cleanup(func() {
				_ = filepath.WalkDir(f.repo, func(path string, d fs.DirEntry, _ error) error {
					if d != nil && d.IsDir() {
						_ = os.Chmod(path, 0o700)
					}
					return nil
				})
			})
			var out bytes.Buffer
			_, _ = f.inst.Exec(context.Background(), isolate.Command{
				Argv: []string{"/bin/sh", "-c", "cd \"$D\" && " + script}, Env: map[string]string{"D": f.repo}, HostDirs: []string{f.repo},
			}, isolate.Stdio{Stdout: &out, Stderr: &out})
			for _, left := range []string{".vscode", "s/.git", "q/.vscode"} {
				_ = os.Chmod(filepath.Join(f.repo, "q"), 0o700)
				if _, err := os.Lstat(filepath.Join(f.repo, filepath.FromSlash(left))); err == nil {
					t.Errorf("%s was left: %s", left, out.String())
				}
			}
		})
	}
}
