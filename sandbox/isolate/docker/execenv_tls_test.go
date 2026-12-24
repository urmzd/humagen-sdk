package docker

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/urmzd/humagen-sdk/sandbox/isolate"
	"github.com/urmzd/humagen-sdk/sandbox/isolate/egress"
)

// The ordinary dockerDriver probes the default daemon. Here even the probe
// must use the TLS endpoint, and opting in must never silently fall back.
func tlsTestDriver(t *testing.T) *Driver {
	t.Helper()
	host := os.Getenv("SANDBOX_DOCKER_TEST_TLS_HOST")
	dir := os.Getenv("SANDBOX_DOCKER_TEST_TLS_DIR")
	if testing.Short() {
		t.Skip("remote TLS test disabled in short mode")
	}
	if host == "" && dir == "" {
		t.Skip("set SANDBOX_DOCKER_TEST_TLS_HOST and SANDBOX_DOCKER_TEST_TLS_DIR")
	}
	addr, tcp := strings.CutPrefix(host, "tcp://")
	name, port, err := net.SplitHostPort(addr)
	if !tcp || err != nil || name == "" || port == "" || dir == "" {
		t.Fatal("set SANDBOX_DOCKER_TEST_TLS_HOST=tcp://host:port and SANDBOX_DOCKER_TEST_TLS_DIR")
	}
	if strings.EqualFold(name, "localhost") || net.ParseIP(name).IsLoopback() {
		t.Fatal("use a non-loopback daemon address so the CLI can exercise HTTPS_PROXY")
	}
	// Keep the user's Docker contexts, credentials and automatic proxy
	// injection out of both the control and the sandbox.
	t.Setenv("DOCKER_CONFIG", t.TempDir())
	runtime := os.Getenv("SANDBOX_DOCKER_TEST_RUNTIME")
	if runtime == "" {
		runtime = RuntimeRunc
	}
	d, err := New(Config{
		Host:                       host,
		TLSDir:                     dir,
		Runtime:                    runtime,
		InsecureDevelopmentRuntime: runtime == RuntimeRunc,
	})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// TestRemoteTLSExecEnv reproduces #308. A CLI using the workload's proxy
// exits 1 before the workload starts, which Exec can report as (1, nil).
func TestRemoteTLSExecEnv(t *testing.T) {
	d := tlsTestDriver(t)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()

	const format = "{{.Client.Version}} / {{.Server.Version}}"
	version, err := d.cli(ctx, nil, "version", "--format", format)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("Docker client / server: %s", bytes.TrimSpace(version))

	var hits atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusForbidden)
	}))
	t.Cleanup(proxy.Close)
	env := egress.ProxyEnv(proxy.Listener.Addr().String(), "test-only")
	// Negative control. An endpoint or CLI that bypasses the proxy would
	// also pass the regression on the broken driver.
	var leaked []string
	for k, v := range env {
		leaked = append(leaked, k+"="+v)
	}
	if _, err := d.cli(ctx, leaked, "version", "--format", format); err == nil || hits.Swap(0) == 0 {
		t.Fatal("control: putting the proxy in the CLI environment must hit the rejecting proxy and fail")
	}
	t.Cleanup(func() {
		if n := hits.Load(); n != 0 {
			t.Errorf("the workload proxy received %d requests from the CLI", n)
		}
	})

	image := os.Getenv("SANDBOX_DOCKER_TEST_IMAGE")
	if image == "" {
		image = testImage
	}
	inst, err := d.Start(ctx, isolate.Spec{Image: image})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		closeCtx, stop := context.WithTimeout(context.Background(), cleanupTimeout)
		defer stop()
		if err := inst.Close(closeCtx); err != nil {
			t.Error(err)
		}
	})

	checkRemoteEnv(t, ctx, inst, env)
	env["EMPTY"] = ""
	env["LITERAL"] = "  #雪=a=b '$HOME'\t "
	env["MULTILINE"] = "first\r\nsecond\n"
	env["#COMMENT"] = "literal key"
	env["HOME"] = "/work/command-home"
	env["XDG_LIMIT"] = strings.Repeat("x", maxEnvLine-len("XDG_LIMIT="))
	env["OVER"] = strings.Repeat("y", maxEnvLine+1-len("OVER="))
	checkRemoteEnv(t, ctx, inst, env)

	// Cancel only after the command has started with its proxy. A restart
	// clears /tmp but preserves /work. Check for leaked variables as well.
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	cmd := isolate.Command{
		Argv:    []string{"/bin/sh", "-ec", `test -n "$HTTPS_PROXY"; touch /tmp/running saved; echo ready; exec sleep 60`},
		Env:     env,
		Timeout: 30 * time.Second,
	}
	_, err = inst.Exec(runCtx, cmd, isolate.Stdio{Stdout: cancelOnOutput(stop)})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel after startup: got %v, want context.Canceled", err)
	}
	const after = `test -f saved; test ! -e /tmp/running; test -z "${HTTPS_PROXY+x}${MULTILINE+x}"`
	cmd = isolate.Command{Argv: []string{"/bin/sh", "-ec", after}}
	if st, err := inst.Exec(ctx, cmd, isolate.Stdio{}); err != nil || st.Code != 0 {
		t.Fatalf("exec after cancellation: code=%d err=%v", st.Code, err)
	}
}

// Check bytes, including the distinction between empty and missing.
// Stdin must stay independent of the env file on descriptor 3.
func checkRemoteEnv(t *testing.T, ctx context.Context, inst isolate.Instance, env map[string]string) {
	t.Helper()
	const probe = `import os, sys
for key in sys.argv[1:]:
    sys.stdout.buffer.write(os.environb[key.encode()] + b"\0")
sys.stdout.buffer.write(sys.stdin.buffer.read())`
	const stdin = "input\x00on stdin\n"
	keys := sortedKeys(env)
	cmd := isolate.Command{Argv: append([]string{"python3", "-c", probe}, keys...), Env: env}
	var got bytes.Buffer
	st, err := inst.Exec(ctx, cmd, isolate.Stdio{Stdin: strings.NewReader(stdin), Stdout: &got})
	if err != nil || st.Code != 0 {
		t.Fatalf("exec: code=%d err=%v", st.Code, err)
	}
	for _, key := range keys {
		value, err := got.ReadString(0)
		if err != nil || value != env[key]+"\x00" {
			t.Fatalf("missing or changed environment variable %q", key)
		}
	}
	if got.String() != stdin {
		t.Fatal("stdin changed during exec")
	}
}
