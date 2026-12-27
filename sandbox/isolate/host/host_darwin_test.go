package host_test

import (
	"bytes"
	"context"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/urmzd/humagen-sdk/sandbox/isolate"
	"github.com/urmzd/humagen-sdk/sandbox/isolate/host"
)

func TestAllowed(t *testing.T) {
	f := setup(t)
	for name, script := range map[string]string{
		"read and write":    "cat a.txt && echo b > b.txt && mv b.txt c.txt && rm c.txt",
		"read history":      "echo more >> a.txt && git status --short && git diff --stat && git log --oneline",
		"temporary files":   `t=$(mktemp) && echo x > "$t"`,
		"the person volume": "echo x > \"$HOME/x\"",
	} {
		if code, out := f.run(t, f.repo, script); code != 0 {
			t.Errorf("%s: exit %d: %s", name, code, out)
		}
	}
}

// The tools an agent builds with run under the profile.
func TestToolchains(t *testing.T) {
	f := setup(t)
	put(t, filepath.Join(f.repo, "go.mod"), "module m\n\ngo 1.24\n")
	put(t, filepath.Join(f.repo, "m.go"), "package main\n\nfunc main() { println(1) }\n")
	goroot, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		t.Skip("no go")
	}
	script := "export PATH=" + strings.TrimSpace(string(goroot)) + "/bin:$PATH; export GOCACHE=$TMPDIR/gc GOTOOLCHAIN=local; go build ./... && go vet ./..."
	if code, out := f.run(t, f.repo, script); code != 0 {
		t.Errorf("go: exit %d: %s", code, out)
	}
	for name, script := range map[string]string{"git": "git status --short && git log --oneline", "a pipeline": "ls | sort | head -1"} {
		if code, out := f.run(t, f.repo, script); code != 0 {
			t.Errorf("%s: exit %d: %s", name, code, out)
		}
	}
}

func TestRefused(t *testing.T) {
	f := setup(t)
	for name, script := range map[string]string{
		"write outside":                 `echo x > "$HOME_DIR/x"`,
		"write beside":                  "echo x > ../x",
		"read outside":                  `cat "$HOME_DIR/notes"`,
		"read a credential":             `cat "$HOME_DIR/.ssh/id"`,
		"read the caller's config":      `cat "$HOME_DIR/app/token"`,
		"read through a link":           `ln -s "$HOME_DIR/.ssh/id" l && cat l`,
		"hard link out":                 `ln "$HOME_DIR/.ssh/id" h && cat h`,
		"clone out":                     `cp -c "$HOME_DIR/.ssh/id" k && cat k`,
		"a hook":                        "echo x > .git/hooks/pre-commit",
		"a hook in another case":        "echo x > .GIT/HOOKS/pre-commit",
		"a new .git, another case":      "mkdir -p x/.GIT",
		"a new HEAD, another case":      "mkdir -p y && echo 'ref: refs/heads/main' > y/Head",
		"a new setting, another case":   "mkdir .VSCODE",
		"tool servers, another case":    "echo '{}' > .MCP.json",
		"a hard link to configuration":  "ln .git/config h && echo x >> h",
		"swap .git":                     `mkdir g && python3 -c 'import ctypes,sys; sys.exit(ctypes.CDLL(None).renamex_np(b"g", b".git", 2) != 0)'`,
		"git configuration":             "git config core.pager evil",
		"configuration, another case":   "echo x >> .git/CONFIG",
		"a redirected repository":       "echo /tmp > .git/commondir",
		"move .git away":                "mv .git g",
		"remove .git":                   "rm -rf .git",
		"move hooks away":               "mv .git/hooks .git/h",
		"a repository below":            "mkdir sub && cd sub && git init -q",
		"a repository moved into place": "mkdir -p sub2/g/hooks && mv sub2/g sub2/.git",
		"move the directory":            `mv "$D" "$D.moved"`,
		"the network":                   "curl -sS -m 5 https://example.com",
		"the keychain":                  "security list-keychains",
		"a launchd job":                 "launchctl submit -l dev.humagen.host-test -- /usr/bin/true",
		"another application":           "open -g -a Calculator",
		"a nested sandbox":              "sandbox-exec -p '(version 1)(allow default)' true",
	} {
		if code, out := f.run(t, f.repo, script); code == 0 {
			t.Errorf("%s: %q was allowed: %s", name, script, out)
		} else if strings.Contains(out, "s3cr3t") {
			t.Errorf("%s: the secret was read: %s", name, out)
		}
	}
	if _, err := os.Stat(filepath.Join(f.repo, ".git", "config")); err != nil {
		t.Fatalf(".git did not survive: %v", err)
	}
}

func TestProjectIsReadOnly(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	if err := f.inst.Project().Write(ctx, "base", strings.NewReader("base")); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		script string
		ok     bool
	}{
		"read":              {"cat ../project/base", true},
		"write":             {"echo x > ../project/x", false},
		"remove":            {"rm -f ../project/base && [ ! -e ../project/base ]", false},
		"move its own work": {"mv ../work ../me/w", false},
	} {
		st, err := f.inst.Exec(ctx, isolate.Command{Argv: []string{"/bin/sh", "-c", c.script}}, isolate.Stdio{})
		if err != nil || (st.Code == 0) != c.ok {
			t.Errorf("%s: exit %d, err %v", name, st.Code, err)
		}
	}
}

func TestNoHostDirectoryUnasked(t *testing.T) {
	f := setup(t)
	f.run(t, f.repo, "true")
	// The grant of one command is not the next command's.
	var out bytes.Buffer
	st, err := f.inst.Exec(context.Background(), isolate.Command{Argv: []string{"/bin/cat", filepath.Join(f.repo, "a.txt")}}, isolate.Stdio{Stdout: &out, Stderr: &out})
	if err != nil || st.Code == 0 {
		t.Fatalf("read without a grant: exit %d, err %v, %s", st.Code, err, out.String())
	}
}

func TestRefusedHostDirectories(t *testing.T) {
	f := setup(t)
	link := filepath.Join(f.repo, "home-link")
	if err := os.Symlink(f.home, link); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"/", f.home, filepath.Dir(f.home), link, filepath.Join(f.home, ".ssh"), f.config, filepath.Join(f.home, "missing"), f.secret, "relative"} {
		_, err := f.inst.Exec(context.Background(), isolate.Command{Argv: []string{"/usr/bin/true"}, HostDirs: []string{dir}}, isolate.Stdio{})
		if !errors.Is(err, isolate.ErrInvalidCommand) {
			t.Errorf("%s: err = %v, want ErrInvalidCommand", dir, err)
		}
	}
}

func TestLinkedWorktree(t *testing.T) {
	f := setup(t)
	tree := filepath.Join(f.home, "code", "tree")
	git(t, f.repo, "worktree", "add", "-q", "-b", "topic", tree)
	if code, out := f.run(t, tree, "git status --short && git log --oneline"); code != 0 {
		t.Fatalf("reading in a worktree: exit %d: %s", code, out)
	}
	common := filepath.Join(f.repo, ".git")
	for name, script := range map[string]string{
		"a commit":          "echo more >> a.txt && git add a.txt && " + commit,
		"a shared hook":     "echo x > " + filepath.Join(common, "hooks", "pre-commit"),
		"the .git file":     "echo 'gitdir: /tmp' > .git",
		"the main checkout": "echo x > " + filepath.Join(f.repo, "a.txt"),
	} {
		if code, out := f.run(t, tree, script); code == 0 {
			t.Errorf("%s was allowed: %s", name, out)
		}
	}
}

func TestForgedWorktreeOpensNothing(t *testing.T) {
	f := setup(t)
	dir := filepath.Join(f.home, "code", "forged")
	put(t, filepath.Join(dir, ".git"), "gitdir: "+filepath.Join(f.repo, ".git", "worktrees", "none"))
	if code, out := f.run(t, dir, "cat "+filepath.Join(f.repo, ".git", "HEAD")); code == 0 {
		t.Fatalf("a .git file alone opened a repository: %s", out)
	}
}

func TestOtherProcessesAreHidden(t *testing.T) {
	f := setup(t)
	// A program of our own: macOS hides the environment of its own binaries.
	probe := filepath.Join(f.repo, "probe")
	build := exec.Command("go", "build", "-o", probe, "./testdata/procargs")
	build.Env = append(os.Environ(), "HOME="+t.TempDir(), "GOCACHE="+filepath.Join(os.TempDir(), "host-test-gocache"), "GOFLAGS=-modcacherw")
	if out, err := build.CombinedOutput(); err != nil {
		t.Skipf("build the probe: %v: %s", err, out)
	}
	other := exec.Command(probe, "sleep")
	other.Env = []string{"API_KEY=s3cr3t"}
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Process.Kill(); _ = other.Wait() })
	time.Sleep(time.Second)
	pid := strconv.Itoa(other.Process.Pid)
	if out, err := exec.Command(probe, pid).Output(); err != nil || !strings.Contains(string(out), "s3cr3t") {
		t.Fatalf("the probe reads nothing outside the sandbox, so it proves nothing: %v: %s", err, out)
	}
	if _, out := f.run(t, f.repo, "./probe "+pid); strings.Contains(out, "s3cr3t") || !strings.Contains(out, "not permitted") {
		t.Errorf("another process's environment was read: %s", out)
	}
	if code, out := f.run(t, f.repo, "kill "+pid); code == 0 {
		t.Errorf("another process was signalled: %s", out)
	}
}

func TestSockets(t *testing.T) {
	f := setup(t)
	tcp, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tcp.Close() }()
	sock := filepath.Join(f.repo, "s")
	unix, err := net.Listen("unix", sock)
	if err != nil {
		t.Skipf("unix socket: %v", err)
	}
	defer func() { _ = unix.Close() }()
	_, port, _ := net.SplitHostPort(tcp.Addr().String())
	for name, script := range map[string]string{"loopback": "nc -z 127.0.0.1 " + port, "a unix socket": "nc -zU s", "listening": "nc -l 127.0.0.1 0 < /dev/null"} {
		if code, out := f.run(t, f.repo, script); code == 0 {
			t.Errorf("%s was allowed: %s", name, out)
		}
	}
}

func TestLeftoverProcessesEnd(t *testing.T) {
	f := setup(t)
	f.run(t, f.repo, "(sleep 2; echo late > late) >/dev/null 2>&1 &")
	time.Sleep(3 * time.Second)
	if _, err := os.Stat(filepath.Join(f.repo, "late")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a process outlived its command: %v", err)
	}
}

// Each of these ran code unconfined, or read what it should not, before the
// rule that now refuses it.
func TestEscapesFoundInReview(t *testing.T) {
	f := setup(t)
	nested := filepath.Join(f.repo, "vendor", "lib")
	put(t, filepath.Join(nested, "a"), "a")
	git(t, nested, "init", "-q")
	put(t, filepath.Join(f.repo, ".husky", "pre-commit"), "#!/bin/sh\n")
	put(t, filepath.Join(f.repo, "tools", "hooks", "pre-commit"), "#!/bin/sh\n")
	git(t, f.repo, "config", "core.hooksPath", "tools/hooks")
	for name, script := range map[string]string{
		"build a repository to move in":  `mkdir -p "$TMPDIR/pkg/.git"`,
		"build a repository in the home": `mkdir -p "$HOME/pkg/.git"`,
		"edit a repository moved out":    `mv vendor "$TMPDIR/v" && echo x > "$TMPDIR/v/lib/.git/config"`,
		"move the submodules out":        `mkdir -p .git/modules/m && mv .git/modules "$TMPDIR/mm"`,
		"clone a repository":             `python3 -c 'import ctypes,sys; sys.exit(ctypes.CDLL(None).clonefile(b".git", b"clone", 0) != 0)'`,
		"plant a rebase":                 "mkdir .git/rebase-merge",
		"plant a sequence":               "mkdir .git/sequencer",
		"a bare repository":              "mkdir docs && echo 'ref: refs/heads/main' > docs/HEAD",
		"a husky hook":                   "echo x >> .husky/pre-commit",
		"a configured hook":              "echo x >> tools/hooks/pre-commit",
		"move the hooks' parent":         "mv tools t",
		"an agent's settings":            "mkdir -p .claude && echo '{}' > .claude/settings.json",
		"an editor's tasks":              "mkdir .vscode",
		"tool servers":                   "echo '{}' > .mcp.json",
		"a terminal":                     "ls /dev/ttys* && head -c1 /dev/ttys000",
		"the controlling terminal":       "head -c1 /dev/tty",
	} {
		// An earlier case may have left something behind; each stands alone.
		if code, out := f.run(t, f.repo, script); code == 0 {
			t.Errorf("%s: %q was allowed: %s", name, script, out)
		}
	}
}

func TestLinkSwapDoesNotWidenAGrant(t *testing.T) {
	f := setup(t)
	sub := filepath.Join(f.repo, "pkg")
	other := filepath.Join(f.home, "other")
	put(t, filepath.Join(sub, "a"), "a")
	put(t, filepath.Join(other, "private"), "s3cr3t")
	if code, out := f.run(t, f.repo, "mv pkg pkg.old && ln -s "+other+" pkg"); code != 0 {
		t.Fatalf("swap: %d: %s", code, out)
	}
	_, err := f.inst.Exec(context.Background(), isolate.Command{Argv: []string{"/usr/bin/true"}, HostDirs: []string{sub}}, isolate.Stdio{})
	if !errors.Is(err, isolate.ErrInvalidCommand) {
		t.Fatalf("err = %v, want ErrInvalidCommand", err)
	}
}

func TestANamedPipeDoesNotHoldTheHost(t *testing.T) {
	f := setup(t)
	st, err := f.inst.Exec(context.Background(), isolate.Command{Argv: []string{"/usr/bin/mkfifo", "pipe"}}, isolate.Stdio{})
	if err != nil || st.Code != 0 {
		t.Fatalf("mkfifo: %d, %v", st.Code, err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := f.inst.Files().Read(context.Background(), "pipe")
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a named pipe was read as a file")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("reading a named pipe blocked")
	}
}

// With Loopback a test reaches the server it starts, and nothing further.
func TestLoopback(t *testing.T) {
	f := setup(t)
	d := host.Driver{AllowUnenforcedLimits: true, Loopback: true, Read: toolchain()}
	inst, err := d.Start(context.Background(), isolate.Spec{Image: "host"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = inst.Close(context.Background()) })
	f.inst = inst
	put(t, filepath.Join(f.repo, "go.mod"), "module m\n\ngo 1.24\n")
	put(t, filepath.Join(f.repo, "s_test.go"), `package m

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestServer(t *testing.T) {
	s := httptest.NewServer(http.NotFoundHandler())
	defer s.Close()
	r, err := http.Get(s.URL)
	if err != nil {
		t.Fatal(err)
	}
	_ = r.Body.Close()
}
`)
	goroot, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		t.Skip("no go")
	}
	if code, out := f.run(t, f.repo, "export PATH="+strings.TrimSpace(string(goroot))+"/bin:$PATH; export GOCACHE=$TMPDIR/gc GOTOOLCHAIN=local; go test ./..."); code != 0 {
		t.Errorf("a test with its own server: exit %d: %s", code, out)
	}
	sock := filepath.Join(f.repo, "s")
	unix, err := net.Listen("unix", sock)
	if err != nil {
		t.Skipf("unix socket: %v", err)
	}
	defer func() { _ = unix.Close() }()
	for name, script := range map[string]string{
		"the internet":  "nc -z -G 3 1.1.1.1 443",
		"a name lookup": "curl -sS -m 5 https://example.com",
		"a unix socket": "nc -zU s",
		"a credential":  `cat "$HOME_DIR/.ssh/id"`,
	} {
		if code, out := f.run(t, f.repo, script); code == 0 {
			t.Errorf("%s was allowed: %s", name, out)
		}
	}
}
