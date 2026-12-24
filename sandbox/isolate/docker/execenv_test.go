package docker

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/urmzd/humagen-sdk/sandbox/isolate"
)

// fakeCLI is a docker CLI that records its arguments, its environment and
// the env file it was given, then succeeds.
func fakeCLI(t *testing.T) (*instance, string) {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "docker")
	script := `#!/bin/sh
printf '%s\n' "$@" > "$0.args"
env > "$0.env"
for a in "$@"; do
	if [ "$a" = /dev/fd/3 ]; then cat /dev/fd/3 > "$0.file"; fi
done
`
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return &instance{d: &Driver{bin: bin, remote: true, env: cliEnv(true)}, workload: "w"}, bin
}

func readLines(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
}

// The egress gate's proxy variables reach the command, never the docker
// CLI's own environment: with them, the CLI sent its requests to a remote
// daemon through the gate, which refused them, and every command of a lease
// with a way out failed with exit 1 before it started.
func TestExecKeepsCommandVariablesFromTheCLI(t *testing.T) {
	t.Setenv("HTTPS_PROXY", "http://host.invalid:3128")
	t.Setenv("no_proxy", "*")
	i, bin := fakeCLI(t)
	env := map[string]string{
		"HTTPS_PROXY": "http://gate-token@127.0.0.1:3128",
		"HTTP_PROXY":  "http://gate-token@127.0.0.1:3128",
		"NO_PROXY":    "localhost,127.0.0.1,::1",
		"PATH":        "/workload/bin",
		"WITH_EQUALS": "a=b",
	}
	st, err := i.Exec(context.Background(), isolate.Command{Argv: []string{"find", "."}, Env: env}, isolate.Stdio{})
	if err != nil || st.Code != 0 {
		t.Fatalf("exec: %v, %v", st, err)
	}
	for _, kv := range readLines(t, bin+".env") {
		k, v, _ := strings.Cut(kv, "=")
		if want, ok := env[k]; (ok && v == want) || k == "HTTPS_PROXY" || k == "no_proxy" {
			t.Errorf("the CLI inherited %s", k)
		}
	}
	args := readLines(t, bin+".args")
	if !slices.Contains(args, "--env-file") || !slices.Contains(args, envFileFD) || slices.Contains(args, "--env") {
		t.Errorf("args %q: want the variables in the env file alone", args)
	}
	for _, a := range args {
		if strings.Contains(a, "gate-token") {
			t.Errorf("a value is on the CLI's command line: %q", a)
		}
	}
	got := readLines(t, bin+".file")
	want := []string{
		"HTTPS_PROXY=http://gate-token@127.0.0.1:3128",
		"HTTP_PROXY=http://gate-token@127.0.0.1:3128",
		"NO_PROXY=localhost,127.0.0.1,::1",
		"PATH=/workload/bin",
		"WITH_EQUALS=a=b",
	}
	if !slices.Equal(got, want) {
		t.Errorf("env file %q, want %q", got, want)
	}
}

// A command with no variables gets no env file.
func TestExecWithoutVariables(t *testing.T) {
	i, bin := fakeCLI(t)
	if _, err := i.Exec(context.Background(), isolate.Command{Argv: []string{"true"}}, isolate.Stdio{}); err != nil {
		t.Fatal(err)
	}
	if slices.Contains(readLines(t, bin+".args"), "--env-file") {
		t.Error("an env file for no variables")
	}
}

// A value the env file cannot carry still reaches the command by name, as
// before, unless the CLI reads that name.
func TestExecVariablesTheFileCannotCarry(t *testing.T) {
	i, bin := fakeCLI(t)
	cert := "-----BEGIN-----\nabc\n-----END-----"
	if _, err := i.Exec(context.Background(), isolate.Command{Argv: []string{"true"}, Env: map[string]string{"CERT": cert, "A": "1"}}, isolate.Stdio{}); err != nil {
		t.Fatal(err)
	}
	args := readLines(t, bin+".args")
	if j := slices.Index(args, "--env"); j < 0 || j+1 == len(args) || args[j+1] != "CERT" {
		t.Errorf("args %q: want --env CERT", args)
	}
	if got := readLines(t, bin+".file"); !slices.Equal(got, []string{"A=1"}) {
		t.Errorf("env file %q", got)
	}
	for _, k := range []string{"HTTPS_PROXY", "https_proxy", "PATH", "LD_PRELOAD", "SSL_CERT_FILE"} {
		_, err := i.Exec(context.Background(), isolate.Command{Argv: []string{"true"}, Env: map[string]string{k: "x\ny"}}, isolate.Stdio{})
		if !errors.Is(err, isolate.ErrInvalidCommand) {
			t.Errorf("%s over two lines: err = %v, want ErrInvalidCommand", k, err)
		}
	}
}

func TestFileSafe(t *testing.T) {
	for _, c := range []struct {
		k, v string
		want bool
	}{
		{"A", "plain value", true},
		{"A", " leading space", true},
		{"A", "", true},
		{"A", "a=b=c", true},
		{"A", "two\nlines", false},
		{"A", "cr\r", false},
		{"A", "\xff", false},
		{"#A", "x", false},
		{"A B", "x", false},
		{"A", strings.Repeat("x", maxEnvLine), false},
		{"A", strings.Repeat("x", maxEnvLine-2), true},
	} {
		if got := fileSafe(c.k, c.v); got != c.want {
			t.Errorf("fileSafe(%q, %.20q) = %v", c.k, c.v, got)
		}
	}
}

// The scanner counts bytes, including NAME= and the newline. The first
// line over its limit must fall back or fail before invoking the CLI.
func TestCommandEnvBoundary(t *testing.T) {
	for _, k := range []string{"PLAIN", "XDG_LIMIT"} {
		v := "雪" + strings.Repeat("x", 65535-len(k+"=雪"))
		file, env, err := commandEnv(map[string]string{k: v})
		if err != nil || len(env) != 0 || string(file) != k+"="+v+"\n" {
			t.Fatalf("%s at the limit: want one intact line, got %d bytes, err=%v", k, len(file), err)
		}
		v += "x"
		file, env, err = commandEnv(map[string]string{k: v})
		if k == "PLAIN" {
			if err != nil || file != nil || !slices.Equal(env, []string{k + "=" + v}) {
				t.Errorf("ordinary value over the limit: want only a by-name fallback, err=%v", err)
			}
		} else if !errors.Is(err, isolate.ErrInvalidCommand) || file != nil || env != nil {
			t.Errorf("CLI variable over the limit: want ErrInvalidCommand and no output, err=%v", err)
		}
	}
}

// These bytes can reach the CLI by name. Docker's JSON API cannot
// represent arbitrary non-UTF-8 bytes, so check this at the CLI boundary.
func TestCommandEnvFallbackOnly(t *testing.T) {
	file, env, err := commandEnv(map[string]string{"RAW": "\xff", "CR": "end\r", "A B": "space"})
	if err != nil || file != nil || !slices.Equal(env, []string{"A B=space", "CR=end\r", "RAW=\xff"}) {
		t.Fatalf("fallback only: file=%q env=%q err=%v", file, env, err)
	}
}

func TestExecRejectsUnsafeEnvBeforeCLI(t *testing.T) {
	i, bin := fakeCLI(t)
	for k, v := range map[string]string{
		"https_proxy": "a\rb", "NO_PROXY": "a\xff", "GODEBUG": "a\nb",
		"DOCKER_HOST": "tcp://other:2376", "A=B": "x", "NUL": "a\x00b",
	} {
		cmd := isolate.Command{Argv: []string{"true"}, Env: map[string]string{k: v}}
		if _, err := i.Exec(t.Context(), cmd, isolate.Stdio{}); !errors.Is(err, isolate.ErrInvalidCommand) {
			t.Errorf("%s: got %v, want ErrInvalidCommand", k, err)
		}
	}
	if _, err := os.Stat(bin + ".args"); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("expected no CLI invocation, stat: %v", err)
	}
}

type cancelOnOutput context.CancelFunc

func (cancel cancelOnOutput) Write(p []byte) (int, error) {
	if len(p) != 0 {
		cancel()
	}
	return len(p), nil
}

// A CLI that reads just one byte and stalls must not strand the caller
// behind a full env pipe. Wait for that byte instead of racing a sleep.
func TestCancelWithFullEnvPipe(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/sh", "-ec", "dd bs=1 count=1 <&3 2>/dev/null; exec sleep 30")
	cmd.Stdout = cancelOnOutput(cancel)
	done := make(chan error, 1)
	go func() { done <- runWithEnvFile(cmd, []byte(strings.Repeat("A=x\n", 1<<20))) }()
	select {
	case err := <-done:
		if err == nil || !errors.Is(ctx.Err(), context.Canceled) {
			t.Fatalf("cancel with unread env: run=%v context=%v", err, ctx.Err())
		}
	case <-time.After(10 * time.Second):
		t.Fatal("env pipe blocked cancellation")
	}
}
