//go:build darwin || linux

package host_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/urmzd/humagen-sdk/sandbox/isolate"
	"github.com/urmzd/humagen-sdk/sandbox/isolate/host"
	"github.com/urmzd/humagen-sdk/sandbox/isolate/isolatetest"
)

// The boundary checks of isolatetest describe a container: a read-only root,
// another user, resource limits. This driver offers none of those, so its
// boundary is tested here, one rule at a time.
// needSandbox skips where this machine cannot confine, unless the run says it
// must: a job that exists to test the sandbox never passes by skipping it.
func needSandbox(t *testing.T) {
	t.Helper()
	inst, err := host.Driver{AllowUnenforcedLimits: true}.Start(context.Background(), isolate.Spec{Image: "host"})
	if err == nil {
		_ = inst.Close(context.Background())
		return
	}
	if os.Getenv("HUMAGEN_SDK_TEST_HOST") != "" {
		t.Fatal(err)
	}
	t.Skip(err)
}

func TestConformance(t *testing.T) {
	needSandbox(t)
	isolatetest.Run(t, host.Driver{AllowUnenforcedLimits: true}, isolatetest.Options{
		Image:             "host",
		RefusesConnectors: true,
		RefusesSpawn:      true,
	})
}

func TestRefuses(t *testing.T) {
	ctx := context.Background()
	for name, c := range map[string]struct {
		d    host.Driver
		spec isolate.Spec
	}{
		"limits not accepted": {host.Driver{}, isolate.Spec{Image: "host"}},
		"a user":              {host.Driver{AllowUnenforcedLimits: true}, isolate.Spec{Image: "host", User: "1000"}},
		"a proxy":             {host.Driver{AllowUnenforcedLimits: true}, isolate.Spec{Image: "host", Network: isolate.Network{Proxy: "127.0.0.1:3128"}}},
	} {
		if inst, err := c.d.Start(ctx, c.spec); !errors.Is(err, isolate.ErrUnsupported) {
			if inst != nil {
				_ = inst.Close(ctx)
			}
			t.Errorf("%s: err = %v, want ErrUnsupported", name, err)
		}
	}
}

// fixture is a person's machine in a temporary home: a repository to work
// in, and things around it a command must not reach.
type fixture struct {
	home, repo, secret, config string
	inst                       isolate.Instance
}

func canonical(t *testing.T, p string) string {
	t.Helper()
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func put(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func git(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "-c", "core.hooksPath=.git/hooks"}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v: %s", args, err, out)
	}
}

const commit = "git -c user.name=t -c user.email=t@example.com -c commit.gpgsign=false commit -qm x"

// toolchain is where Go is on this machine, which may be below a home
// directory and so closed to a command unless it is named.
func toolchain() []string {
	goroot, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		return nil
	}
	return []string{strings.TrimSpace(string(goroot))}
}

func setup(t *testing.T) *fixture {
	t.Helper()
	needSandbox(t)
	f := &fixture{home: canonical(t, t.TempDir())}
	t.Setenv("HOME", f.home)
	f.repo = filepath.Join(f.home, "code", "repo")
	f.secret = filepath.Join(f.home, ".ssh", "id")
	f.config = filepath.Join(f.home, "app")
	put(t, f.secret, "s3cr3t")
	put(t, filepath.Join(f.config, "token"), "s3cr3t")
	put(t, filepath.Join(f.home, "notes"), "s3cr3t")
	put(t, filepath.Join(f.repo, "a.txt"), "a")
	git(t, f.repo, "init", "-q", "-b", "main")
	git(t, f.repo, "add", "a.txt")
	git(t, f.repo, "commit", "-qm", "a")
	d := host.Driver{AllowUnenforcedLimits: true, Deny: []string{f.config}, Read: toolchain()}
	inst, err := d.Start(context.Background(), isolate.Spec{Image: "host"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = inst.Close(context.Background()) })
	f.inst = inst
	return f
}

// run runs script in dir, opened to the command as a host directory.
func (f *fixture) run(t *testing.T, dir, script string) (int, string) {
	t.Helper()
	var out bytes.Buffer
	st, err := f.inst.Exec(context.Background(), isolate.Command{
		Argv:     []string{"/bin/sh", "-c", `cd "$D" || exit 99; ` + script},
		Env:      map[string]string{"D": dir, "HOME_DIR": f.home},
		HostDirs: []string{dir},
		Timeout:  time.Minute,
	}, isolate.Stdio{Stdout: &out, Stderr: &out})
	if err != nil {
		t.Fatalf("%q: %v", script, err)
	}
	if st.Code == 99 {
		t.Fatalf("%q: could not enter %s: %s", script, dir, out.String())
	}
	return st.Code, out.String()
}
