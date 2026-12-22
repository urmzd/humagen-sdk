package docker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/urmzd/humagen-sdk/sandbox/isolate"
	"github.com/urmzd/humagen-sdk/sandbox/isolate/internal/relay"
	"github.com/urmzd/humagen-sdk/sandbox/isolate/internal/relay/binary"
)

// ProxyLabel is set on a container that has a way out, to its Network.Proxy,
// so a process that adopts the instance opens the same one.
const ProxyLabel = isolate.LabelPrefix + "proxy"

const (
	// helperPIDs is added to the PIDs limit of a compartment with a proxy,
	// for the helper's threads.
	helperPIDs = 32
	// helperDir is where the helper is stored: a mount of its own, which
	// only root can enter and which, unlike /tmp, can hold a program.
	helperDir   = "/run/sandbox-proxy"
	helperMount = helperDir + ":rw,exec,nosuid,nodev,mode=0700,size=16m"
	// tunnelTimeout bounds waiting for a tunnel to open.
	tunnelTimeout = 30 * time.Second
	tunnelRetry   = 100 * time.Millisecond
	tunnelRetries = 15 * time.Second // the longest wait between two tries
)

// helperScript stores the helper it reads from standard input and becomes
// it. It runs as root, which holds no capability in the container but whose
// files and processes the workload's user cannot touch. The helper deletes
// its file once it runs. Arguments: the helper's size and the address.
const helperScript = `umask 077
d=$(mktemp -d ` + helperDir + `/h.XXXXXX) || exit 1
head -c "$1" >"$d/helper" && chmod 500 "$d/helper" && exec "$d/helper" "$2"
rm -rf "$d"
exit 1`

// proxyAddress checks that a container with no network can have proxy. The
// address is a loopback one in the container and on this machine alike: the
// helper listens on it there, and the driver connects to it here.
func proxyAddress(proxy string) error {
	if proxy == "" {
		return nil
	}
	a, err := netip.ParseAddrPort(proxy)
	if err != nil || !a.Addr().Is4() || !a.Addr().IsLoopback() || a.Port() == 0 {
		return fmt.Errorf("%w: docker: proxy %q: want an IPv4 loopback address and port, such as 127.0.0.1:3128, where the gate listens on this machine", isolate.ErrUnsupported, proxy)
	}
	return nil
}

// tunnel carries a container's connections to its proxy (package relay). It
// is opened again whenever it ends, as it does when the container restarts,
// until stop.
type tunnel struct {
	d           *Driver
	name, proxy string
	stop        func()        // ends it and waits
	wake        chan struct{} // ends the wait between two tries

	mu    sync.Mutex
	up    chan struct{} // closed while it is open
	end   context.CancelFunc
	fails error // why the last try failed
}

// open starts a tunnel for the container name. It lives until stop, not
// until a context of the caller's ends.
func (d *Driver) openTunnel(name, proxy string) *tunnel {
	ctx, cancel := context.WithCancel(context.Background())
	t := &tunnel{d: d, name: name, proxy: proxy, up: make(chan struct{}), wake: make(chan struct{}, 1), end: func() {}}
	done := make(chan struct{})
	t.stop = func() { cancel(); <-done }
	go func() {
		defer close(done)
		wait := tunnelRetry
		for ctx.Err() == nil {
			opened := t.run(ctx)
			if opened {
				wait = tunnelRetry
			}
			select {
			case <-ctx.Done():
			case <-t.wake:
				wait = tunnelRetry
				continue
			case <-time.After(wait):
			}
			wait = min(2*wait, tunnelRetries)
		}
	}()
	return t
}

// run opens the tunnel once and carries until it ends. It reports whether it
// opened.
func (t *tunnel) run(ctx context.Context) bool {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	t.mu.Lock()
	t.end = cancel
	t.mu.Unlock()
	opened := false
	err := t.carry(ctx, func() {
		opened = true
		t.mu.Lock()
		defer t.mu.Unlock()
		if ctx.Err() == nil {
			close(t.up)
		}
	})
	t.mu.Lock()
	defer t.mu.Unlock()
	t.fails = err
	t.down()
	return opened
}

// down marks the tunnel closed. The caller holds mu.
func (t *tunnel) down() {
	select {
	case <-t.up:
		t.up = make(chan struct{})
	default:
	}
}

func (t *tunnel) carry(ctx context.Context, ready func()) error {
	machine, err := t.d.cli(ctx, nil, "exec", t.name, "uname", "-m")
	if err != nil {
		return err
	}
	helper, err := binary.For(strings.TrimSpace(string(machine)))
	if err != nil {
		return err
	}
	cmd := t.d.command(ctx, "exec", "--interactive", "--user", "0", t.name,
		"/bin/sh", "-c", helperScript, "sh", strconv.Itoa(len(helper)), t.proxy)
	cmd.Env = t.d.env
	stderr := &tailBuffer{max: 4096}
	cmd.Stderr = stderr
	cmd.WaitDelay = 2 * time.Second
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	// The helper says nothing before it listens, and the driver nothing
	// more until then, so whatever stores it cannot read past its end.
	_, err = in.Write(helper)
	if err == nil {
		err = relay.Host(ctx, out, in, func(ctx context.Context) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "tcp", t.proxy)
		}, ready)
	}
	_ = in.Close()
	if errors.Is(err, relay.ErrProtocol) {
		_ = cmd.Process.Kill()
	}
	_, _ = io.Copy(io.Discard, out)
	werr := cmd.Wait()
	if msg := strings.TrimSpace(stderr.String()); msg != "" {
		return fmt.Errorf("%w: %s", errors.Join(err, werr), msg)
	}
	return errors.Join(err, werr)
}

// wait returns once the tunnel is open, or says why it is not.
func (t *tunnel) wait(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, tunnelTimeout)
	defer cancel()
	t.mu.Lock()
	up := t.up
	t.mu.Unlock()
	select {
	case <-up:
		return nil
	case <-ctx.Done():
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return fmt.Errorf("the way to the proxy did not open: %w", errors.Join(context.Cause(ctx), t.fails))
}

// renew ends what a restart of the container broke and waits for the next.
func (t *tunnel) renew(ctx context.Context) error {
	t.mu.Lock()
	t.down()
	t.end()
	t.mu.Unlock()
	select {
	case t.wake <- struct{}{}:
	default:
	}
	return t.wait(ctx)
}
