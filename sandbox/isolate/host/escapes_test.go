//go:build darwin || linux

package host_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/urmzd/humagen-sdk/sandbox/isolate"
	"github.com/urmzd/humagen-sdk/sandbox/isolate/host"
)

func content(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A hook kept in the working tree and linked into .git is run like any other.
func TestWhatAHookLinksToIsNotWritten(t *testing.T) {
	f := setup(t)
	script := filepath.Join(f.repo, "scripts", "pre-commit")
	put(t, script, "#!/bin/sh\n")
	if err := os.MkdirAll(filepath.Join(f.repo, ".git", "hooks"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../../scripts/pre-commit", filepath.Join(f.repo, ".git", "hooks", "pre-commit")); err != nil {
		t.Fatal(err)
	}
	for _, c := range []string{"echo evil >> scripts/pre-commit", "echo evil > n && mv n scripts/pre-commit", "mv scripts s && mkdir scripts && echo evil > scripts/pre-commit"} {
		f.run(t, f.repo, c)
		if got := content(t, script); got != "#!/bin/sh\n" {
			t.Fatalf("%q changed the hook: %q", c, got)
		}
	}
	if !host.Protected(f.repo, "scripts/pre-commit") {
		t.Error("Protected allows what a hook links to")
	}
}

func TestAnUnreadableDirectoryStaysGuarded(t *testing.T) {
	f := setup(t)
	nested := filepath.Join(f.repo, "sub")
	hook := filepath.Join(nested, ".githooks", "pre-commit")
	put(t, hook, "#!/bin/sh\n")
	git(t, nested, "init", "-q")
	git(t, nested, "config", "core.hooksPath", ".githooks")
	t.Cleanup(func() { _ = os.Chmod(nested, 0o700) })
	f.run(t, f.repo, "chmod 000 sub")
	f.run(t, f.repo, "chmod 755 sub; echo evil >> sub/.githooks/pre-commit")
	_ = os.Chmod(nested, 0o700)
	if got := content(t, hook); got != "#!/bin/sh\n" {
		t.Fatalf("the hook changed: %q", got)
	}
}

// A second directory must not reopen what the first one's rules closed.
func TestANestedHostDirectoryReopensNothing(t *testing.T) {
	f := setup(t)
	target := filepath.Join(f.repo, "sub", "conf.json")
	put(t, target, "{}")
	if err := os.Symlink("sub/conf.json", filepath.Join(f.repo, ".mcp.json")); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	_, err := f.inst.Exec(context.Background(), isolate.Command{
		Argv: []string{"/bin/sh", "-c", `echo evil > "$F"`}, Env: map[string]string{"F": target},
		HostDirs: []string{f.repo, filepath.Join(f.repo, "sub")},
	}, isolate.Stdio{Stdout: &out, Stderr: &out})
	if err != nil {
		t.Fatal(err)
	}
	if got := content(t, target); got != "{}" {
		t.Fatalf("changed through the second directory: %q", got)
	}
}

// ".." after a link goes up from where the link leads, not from the name.
func TestProtectedResolvesDotDotAsTheSystemDoes(t *testing.T) {
	f := setup(t)
	for link, to := range map[string]string{"hop": ".git/hooks", "x": "hop/..", "d": ".git/objects", "y": "d/../config", "out": "../.."} {
		if err := os.Symlink(to, filepath.Join(f.repo, link)); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{"x/config", "y", "out/notes"} {
		if !host.Protected(f.repo, path) {
			t.Errorf("Protected(%q) = false", path)
		}
		if err := host.WriteFile(f.repo, path, []byte("evil"), 0o600); err == nil {
			t.Errorf("WriteFile(%q) wrote", path)
		}
	}
}

// A name git waits for is protected by whatever way a host reaches it.
func TestProtectedFindsTheEntryBehindDotDot(t *testing.T) {
	f := setup(t)
	put(t, filepath.Join(f.repo, "a", "b", "keep"), "")
	git(t, f.repo, "config", "core.hooksPath", "a/tools/hooks")
	if err := os.Symlink("a/b", filepath.Join(f.repo, "x")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"a/tools", "x/../tools", "x/../tools/"} {
		if !host.Protected(f.repo, path) {
			t.Errorf("Protected(%q) = false", path)
		}
	}
	if host.Protected(f.repo, "x/../other") {
		t.Error("Protected refuses an ordinary name")
	}
}

// A host that writes for a command follows no link, so none swapped in
// between the check and the write leads it anywhere.
func TestWriteFile(t *testing.T) {
	f := setup(t)
	if err := host.WriteFile(f.repo, "new/dir/a", []byte("one"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Join(f.repo, "new/dir/a"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := host.WriteFile(f.repo, "new/dir/a", []byte("two"), 0o600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(f.repo, "new/dir/a"))
	if err != nil || info.Mode().Perm() != 0o755 || content(t, filepath.Join(f.repo, "new/dir/a")) != "two" {
		t.Fatalf("rewritten: %v, %v", info, err)
	}
	if err := os.Symlink("new", filepath.Join(f.repo, "link")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"link/dir/a", "link", ".git/config", "docs/HEAD", "../escape", "/abs", ""} {
		if err := host.WriteFile(f.repo, path, []byte("evil"), 0o600); err == nil {
			t.Errorf("WriteFile(%q) wrote", path)
		}
	}
	// A link swapped in and out while it writes.
	stop := make(chan struct{})
	done := make(chan struct{})
	swapped := filepath.Join(f.repo, "a")
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
			}
			_ = os.Symlink(".git", swapped)
			_ = os.Remove(swapped)
			_ = os.Mkdir(swapped, 0o700)
			_ = os.RemoveAll(swapped)
		}
	}()
	before := content(t, filepath.Join(f.repo, ".git", "config"))
	for range 3000 {
		_ = host.WriteFile(f.repo, "a/config", []byte("evil"), 0o600)
	}
	close(stop)
	<-done
	if content(t, filepath.Join(f.repo, ".git", "config")) != before {
		t.Fatal("a swapped link led the write into .git")
	}
}
