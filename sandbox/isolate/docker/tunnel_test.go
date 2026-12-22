package docker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/urmzd/humagen-sdk/sandbox/isolate"
	"github.com/urmzd/humagen-sdk/sandbox/isolate/egress"
)

// site is a server on this machine, which the gate knows as allowed.test,
// and the policy that allows it. No other name for it is one the container
// could have meant for itself.
func site(t *testing.T, body []byte) (*httptest.Server, egress.Policy) {
	t.Helper()
	up := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(body) }))
	t.Cleanup(up.Close)
	return up, egress.Policy{Allow: []egress.Rule{{Host: "allowed.test", Upstream: up.URL}}}
}

const allowed = "http://allowed.test/"

// startGate serves a gate that can reach up on this machine's loopback, on
// addr or on a free port, until stop.
func startGate(t *testing.T, up *httptest.Server, addr string, key []byte) (g *egress.Gate, at string, stop func()) {
	t.Helper()
	g = egress.New(egress.Config{AllowNonPublic: true, Key: key, TLSClientConfig: up.Client().Transport.(*http.Transport).TLSClientConfig})
	var ln net.Listener
	var err error
	for range 50 { // the port of the gate before is free in a moment
		if ln, err = net.Listen("tcp", addr); err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: g, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	stop = func() { _ = srv.Close() }
	t.Cleanup(stop)
	return g, ln.Addr().String(), stop
}

// fetch is Python that prints what it gets from a URL, or why it does not.
const fetch = `import sys, urllib.request, urllib.error
try:
    print(len(urllib.request.urlopen(sys.argv[1], timeout=20).read()))
except urllib.error.HTTPError as e:
    print("refused", e.code)
except Exception as e:
    print("failed", e)`

func execIn(t *testing.T, inst isolate.Instance, in isolate.Compartment, env map[string]string, argv ...string) string {
	t.Helper()
	var out bytes.Buffer
	if _, err := inst.Exec(t.Context(), isolate.Command{Argv: argv, Env: env, In: in, Timeout: time.Minute}, isolate.Stdio{Stdout: &out, Stderr: &out}); err != nil {
		t.Fatalf("%v: %v: %s", argv, err, out.String())
	}
	return strings.TrimSpace(out.String())
}

// Both compartments reach what their grant allows through the gate, and
// nothing by any other way, also after a stopped command restarted them.
func TestEgressThroughTheGate(t *testing.T) {
	const size = 3 << 20
	d, opts := dockerDriver(t, Config{})
	up, policy := site(t, make([]byte, size))
	gate, addr, _ := startGate(t, up, "127.0.0.1:0", nil)

	network := isolate.Network{Proxy: addr}
	inst, err := d.Start(t.Context(), isolate.Spec{Image: opts.Image, Network: network, Connectors: &isolate.ConnectorSpec{Network: network}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = inst.Close(context.Background()) })
	token, err := gate.Grant(inst.ID(), policy)
	if err != nil {
		t.Fatal(err)
	}
	env := egress.ProxyEnv(addr, token)
	check := func(t *testing.T) {
		t.Helper()
		for name, c := range map[string]struct {
			in   isolate.Compartment
			env  map[string]string
			url  string
			want string
		}{
			"an allowed host":            {isolate.Workload, env, allowed, fmt.Sprint(size)},
			"an allowed host, connector": {isolate.Connectors, env, allowed, fmt.Sprint(size)},
			"another host":               {isolate.Workload, env, "http://denied.test/", "refused 403"},
			"no token":                   {isolate.Workload, map[string]string{"http_proxy": "http://" + addr}, allowed, "refused 407"},
			"around the gate":            {isolate.Workload, nil, allowed, "failed"},
			"by address, around it":      {isolate.Connectors, nil, "http://1.1.1.1/", "failed"},
		} {
			if got := execIn(t, inst, c.in, c.env, "python3", "-c", fetch, c.url); !strings.HasPrefix(got, c.want) {
				t.Errorf("%s: %q, want %q", name, got, c.want)
			}
		}
		if got := execIn(t, inst, isolate.Workload, nil, "sh", "-c", "tail -n +3 /proc/net/dev | grep -v ' lo:' ; tail -n +2 /proc/net/route"); got != "" {
			t.Errorf("the container has an interface or a route: %s", got)
		}
		// What carries the connections is out of the workload's reach.
		if got := execIn(t, inst, isolate.Workload, nil, "sh", "-c", `for p in /proc/[0-9]*; do case $(cat $p/cmdline 2>/dev/null | tr '\0' ' ') in `+helperDir+`/*) echo found; kill -9 ${p#/proc/} 2>/dev/null && echo killed;; esac; done; ls `+helperDir+` 2>/dev/null`); got != "found" {
			t.Errorf("the helper, seen by the workload: %q", got)
		}
	}
	check(t)
	for _, in := range []isolate.Compartment{isolate.Workload, isolate.Connectors} {
		if _, err := inst.Exec(t.Context(), isolate.Command{Argv: []string{"sleep", "60"}, In: in, Timeout: 200 * time.Millisecond}, isolate.Stdio{}); !errors.Is(err, isolate.ErrTimeout) {
			t.Fatalf("err = %v", err)
		}
	}
	t.Run("after a restart", check)
}

// A command that runs on while its host process is replaced keeps its way
// out: the next one adopts the instance and serves a gate with the same key
// at the same address.
func TestEgressOutlivesTheHostProcess(t *testing.T) {
	d, opts := dockerDriver(t, Config{})
	up, policy := site(t, []byte("ok"))
	key := bytes.Repeat([]byte("k"), egress.MinKey)

	gate, addr, stopGate := startGate(t, up, "127.0.0.1:0", key)
	first, err := d.Start(t.Context(), isolate.Spec{Image: opts.Image, Network: isolate.Network{Proxy: addr}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = first.Close(context.Background()) })
	token, err := gate.Grant(first.ID(), policy)
	if err != nil {
		t.Fatal(err)
	}
	// It asks until it has had an answer, no answer, and an answer again.
	loop := `import time, urllib.request
want = [True, False, True]
while want:
    try:
        ok = urllib.request.urlopen("` + allowed + `", timeout=5).read() == b"ok"
    except Exception:
        ok = False
    if ok == want[0]:
        want.pop(0)
        print("answered" if ok else "cut off", flush=True)
    time.sleep(0.1)`
	p, err := isolate.Spawn(t.Context(), first, "loop", isolate.Command{Argv: []string{"python3", "-c", loop}, Env: egress.ProxyEnv(addr, token)})
	if err != nil {
		t.Fatal(err)
	}
	said := func(p *isolate.Process, want string) {
		t.Helper()
		for deadline := time.Now().Add(time.Minute); ; {
			o, err := p.Poll(t.Context(), 0, time.Second)
			if err != nil {
				t.Fatal(err)
			}
			if string(o.Data) == want {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("the command said %q, want %q", o.Data, want)
			}
		}
	}
	said(p, "answered\n")

	// The first process ends: its gate and its side of the tunnel go.
	stopGate()
	for _, tun := range first.(*instance).tunnels {
		tun.stop()
	}
	said(p, "answered\ncut off\n")

	next, _, _ := startGate(t, up, addr, key)
	if _, err := next.Grant(first.ID(), policy); err != nil {
		t.Fatal(err)
	}
	second, err := d.Adopt(t.Context(), first.ID())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = second.Close(context.Background()) })
	p, err = isolate.ProcessOf(second, "loop")
	if err != nil {
		t.Fatal(err)
	}
	said(p, "answered\ncut off\nanswered\n")
}
