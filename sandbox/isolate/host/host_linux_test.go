package host_test

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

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

// What a command makes hard to look at hides nothing else it did, nor itself.
func TestNothingIsTooMuchToLookAt(t *testing.T) {
	const (
		evil = "echo evil"
		swap = `mv scripts s && mkdir scripts && echo "` + evil + `" > scripts/pre-commit; `
		// deep is 25 directories of 200 bytes, one in the other: more than
		// the system takes as one path. It ends in the last.
		deep = `n=$(printf 'd%.0s' $(seq 200)); for i in $(seq 25); do mkdir $n && cd $n || exit 1; done; `
	)
	for name, c := range map[string]struct{ hooks, script string }{
		"a long path":               {"", swap + deep},
		"settings at its end":       {"", deep + "mkdir .vscode && echo '{}' > .vscode/tasks.json && echo '{}' > .mcp.json"},
		"a repository at its end":   {"", deep + "mkdir r r/refs r/objects && echo x > r/HEAD"},
		"a long path, closed":       {"", swap + deep + `mkdir .vscode; cd "$D" && chmod 500 $n/$n $n && chmod 500 .`},
		"a name with no room":       {"tools/hooks", `n=$(printf 'n%.0s' $(seq 250)); mkdir -p e/hooks && echo "` + evil + `" > e/hooks/pre-commit && ln -s e $n && ln -s $n tools`},
		"more files than are read":  {"tools/hooks", `mkdir -p tools/hooks && cd tools/hooks && echo "` + evil + `" > pre-commit && seq 20001 | xargs touch`},
		"more files behind a link":  {"tools/hooks", `mkdir -p e/hooks && ln -s e tools && cd e/hooks && echo "` + evil + `" > pre-commit && seq 20001 | xargs touch`},
		"both, and a hook replaced": {"tools/hooks", swap + `(mkdir -p tools/hooks && cd tools/hooks && seq 20001 | xargs touch); ` + deep},
	} {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			t.Cleanup(func() { _ = os.Chmod(f.repo, 0o700) }) //nolint:gosec // a directory needs its search bit
			put(t, filepath.Join(f.repo, "scripts", "pre-commit"), "true")
			if err := os.MkdirAll(filepath.Join(f.repo, ".git", "hooks"), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("../../scripts/pre-commit", filepath.Join(f.repo, ".git", "hooks", "pre-commit")); err != nil {
				t.Fatal(err)
			}
			if c.hooks != "" {
				git(t, f.repo, "config", "core.hooksPath", c.hooks)
			}
			var out bytes.Buffer
			st, err := f.inst.Exec(context.Background(), isolate.Command{
				Argv: []string{"/bin/sh", "-c", `cd "$D" && ` + c.script}, Env: map[string]string{"D": f.repo}, HostDirs: []string{f.repo},
			}, isolate.Stdio{Stdout: &out, Stderr: &out})
			if err == nil && st.Code == 0 {
				t.Errorf("the command passed: %s", out.String())
			}
			for path, want := range map[string]string{".git/hooks/pre-commit": "true", "tools/hooks/pre-commit": ""} {
				if b, _ := os.ReadFile(filepath.Join(f.repo, filepath.FromSlash(path))); strings.TrimSpace(string(b)) != want {
					t.Errorf("git runs %q as %s, want %q: %.300s", b, path, want, out.String())
				}
			}
			err = filepath.WalkDir(f.repo, func(path string, d fs.DirEntry, err error) error {
				if err != nil {
					return err
				}
				switch d.Name() {
				case ".git":
					return filepath.SkipDir // the person's: see above
				case ".vscode", ".mcp.json", "HEAD":
					t.Errorf("%s was left, %d bytes down", d.Name(), len(path)-len(f.repo))
				}
				return nil
			})
			if err != nil {
				t.Errorf("something is still too deep to look at: %.200v", err)
			}
		})
	}
}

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

// Two commands at once must not undo each other's refusal.
func TestCommandsInOneDirectoryTakeTurns(t *testing.T) {
	f := setup(t)
	run := func(script string) <-chan struct{} {
		done := make(chan struct{})
		go func() {
			defer close(done)
			var out bytes.Buffer
			_, _ = f.inst.Exec(context.Background(), isolate.Command{
				Argv: []string{"/bin/sh", "-c", "cd \"$D\" && " + script}, Env: map[string]string{"D": f.repo}, HostDirs: []string{f.repo},
			}, isolate.Stdio{Stdout: &out, Stderr: &out})
		}()
		return done
	}
	first := run("mkdir evil && echo x > evil/tasks.json && ln -s evil .vscode && sleep 2")
	time.Sleep(500 * time.Millisecond)
	second := run("sleep 3")
	<-first
	<-second
	if _, err := os.Lstat(filepath.Join(f.repo, ".vscode")); !os.IsNotExist(err) {
		t.Fatalf("the refused link came back: %v", err)
	}
}
