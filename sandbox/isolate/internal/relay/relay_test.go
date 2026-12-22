package relay

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"io"
	"math/rand/v2"
	"net"
	"sync"
	"testing"
	"time"
)

// pair runs both sides over pipes, as a driver and its helper do, with every
// stream going to upstream. It returns where the helper listens.
func pair(t *testing.T, upstream string) string {
	t.Helper()
	toHost, fromHelper := io.Pipe()
	toHelper, fromHost := io.Pipe()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	ready, host, helper := make(chan struct{}), make(chan error, 1), make(chan error, 1)
	go func() {
		err := Listen(ln, toHelper, fromHelper)
		_ = fromHelper.Close()
		helper <- err
	}()
	go func() {
		host <- Host(ctx, toHost, fromHost, func(ctx context.Context) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", upstream)
		}, func() { close(ready) })
	}()
	select {
	case <-ready:
	case <-time.After(10 * time.Second):
		t.Fatal("the helper never listened")
	}
	t.Cleanup(func() {
		cancel()
		_ = fromHost.Close()
		for name, c := range map[string]chan error{"helper": helper, "host": host} {
			select {
			case err := <-c:
				if err != nil && !errors.Is(err, context.Canceled) {
					t.Errorf("%s: %v", name, err)
				}
			case <-time.After(10 * time.Second):
				t.Errorf("the %s did not end", name)
			}
		}
	})
	return ln.Addr().String()
}

// serve accepts connections and gives each to handle, which owns it.
func serve(t *testing.T, handle func(net.Conn)) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go handle(c)
		}
	}()
	return ln.Addr().String()
}

func echo(c net.Conn) {
	_, _ = io.Copy(c, c)
	_ = c.(*net.TCPConn).CloseWrite()
	_ = c.Close()
}

func dial(t *testing.T, addr string) *net.TCPConn {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	_ = c.SetDeadline(time.Now().Add(30 * time.Second))
	t.Cleanup(func() { _ = c.Close() })
	return c.(*net.TCPConn)
}

// Many connections at once, each larger than a window, come back whole, and
// more than the helper opens at a time wait their turn.
func TestStreamsCarryEveryByte(t *testing.T) {
	addr := pair(t, serve(t, echo))
	var wg sync.WaitGroup
	for i := range 2 * MaxStreams {
		c := dial(t, addr)
		wg.Go(func() {
			sent := make([]byte, 3*window+i)
			r := rand.NewChaCha8([32]byte{byte(i), byte(i >> 8)})
			_, _ = r.Read(sent)
			go func() {
				_, _ = c.Write(sent)
				_ = c.CloseWrite()
			}()
			got, err := io.ReadAll(c)
			_ = c.Close()
			if err != nil || sha256.Sum256(got) != sha256.Sum256(sent) {
				t.Errorf("connection %d: %d of %d bytes, %v", i, len(got), len(sent), err)
			}
		})
	}
	wg.Wait()
}

// A connection nobody reads holds up only itself.
func TestASlowStreamHoldsUpNoOther(t *testing.T) {
	stuck := make(chan struct{})
	t.Cleanup(func() { close(stuck) })
	first := make(chan struct{}, 1)
	first <- struct{}{}
	addr := pair(t, serve(t, func(c net.Conn) {
		select {
		case <-first:
			<-stuck
			_ = c.Close()
		default:
			echo(c)
		}
	}))
	slow := dial(t, addr)
	go func() { _, _ = slow.Write(make([]byte, 64<<20)) }()
	time.Sleep(200 * time.Millisecond)
	c := dial(t, addr)
	_, _ = c.Write([]byte("hello"))
	_ = c.CloseWrite()
	if got, err := io.ReadAll(c); err != nil || string(got) != "hello" {
		t.Fatalf("beside a stuck connection: %q, %v", got, err)
	}
}

// Each side's end reaches the other: a half-close, a reset, and an upstream
// that is not there.
func TestTheEndOfAConnectionReachesTheOtherSide(t *testing.T) {
	closed := make(chan error, 1)
	addr := pair(t, serve(t, func(c net.Conn) {
		_, err := io.Copy(io.Discard, c)
		closed <- err
		_, _ = c.Write([]byte("after your end"))
		_ = c.Close()
	}))
	c := dial(t, addr)
	_ = c.CloseWrite()
	if got, _ := io.ReadAll(c); string(got) != "after your end" {
		t.Fatalf("after a half-close: %q", got)
	}
	<-closed
	c = dial(t, addr)
	_, _ = c.Write([]byte("x"))
	time.Sleep(50 * time.Millisecond)
	_ = c.SetLinger(0)
	_ = c.Close()
	select {
	case <-closed:
	case <-time.After(10 * time.Second):
		t.Fatal("a reset did not reach the upstream")
	}

	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	gone := ln.Addr().String()
	_ = ln.Close()
	c = dial(t, pair(t, gone))
	if n, err := c.Read(make([]byte, 1)); err == nil {
		t.Fatalf("read %d bytes from an upstream that is not there", n)
	}
}

func frame(typ byte, id uint32, data []byte) []byte {
	b := []byte{typ}
	b = binary.BigEndian.AppendUint32(b, id)
	b = binary.BigEndian.AppendUint32(b, uint32(len(data)))
	return append(b, data...)
}

// Host ends at a frame the helper may not send, whatever came before.
func TestHostRefusesAHostileHelper(t *testing.T) {
	hello, open := frame(frameHello, 0, nil), frame(frameOpen, 1, nil)
	full := bytes.Repeat(frame(frameData, 1, make([]byte, maxData)), window/maxData)
	var many []byte
	for id := range uint32(hostStreams + 1) {
		many = append(many, frame(frameOpen, id+1, nil)...)
	}
	for name, in := range map[string][]byte{
		"no hello":                  open,
		"a hello with data":         frame(frameHello, 0, []byte("x")),
		"an unknown frame":          bytes.Join([][]byte{hello, open, frame(99, 1, nil)}, nil),
		"a frame too large":         bytes.Join([][]byte{hello, {frameData, 0, 0, 0, 1, 0xff, 0xff, 0xff, 0xff}}, nil),
		"data for no stream":        bytes.Join([][]byte{hello, frame(frameData, 7, []byte("x"))}, nil),
		"a stream opened twice":     bytes.Join([][]byte{hello, open, open}, nil),
		"more than the window":      bytes.Join([][]byte{hello, open, full, frame(frameData, 1, []byte("x"))}, nil),
		"data after its end":        bytes.Join([][]byte{hello, open, frame(frameEOF, 1, nil), frame(frameData, 1, []byte("x"))}, nil),
		"credit that was not spent": bytes.Join([][]byte{hello, open, frame(frameCredit, 1, []byte{0, 0, 0, 1})}, nil),
		"credit past any number":    bytes.Join([][]byte{hello, open, frame(frameCredit, 1, []byte{0xff, 0xff, 0xff, 0xff})}, nil),
		"too many streams":          append(bytes.Clone(hello), many...),
	} {
		t.Run(name, func(t *testing.T) {
			// The upstream never answers, so nothing is passed on.
			err := Host(t.Context(), bytes.NewReader(in), io.Discard, func(ctx context.Context) (net.Conn, error) {
				<-ctx.Done()
				return nil, ctx.Err()
			}, func() {})
			if !errors.Is(err, ErrProtocol) {
				t.Fatalf("err = %v", err)
			}
		})
	}
	if err := Host(t.Context(), bytes.NewReader(nil), io.Discard, nil, nil); !errors.Is(err, ErrNotListening) {
		t.Fatalf("a helper that ended at once: %v", err)
	}
}

// What a helper sends cannot crash the host or keep it from ending.
func FuzzHost(f *testing.F) {
	f.Add(bytes.Join([][]byte{frame(frameHello, 0, nil), frame(frameOpen, 1, nil), frame(frameData, 1, []byte("hi")), frame(frameEOF, 1, nil)}, nil))
	f.Fuzz(func(t *testing.T, in []byte) {
		_ = Host(t.Context(), bytes.NewReader(in), io.Discard, func(context.Context) (net.Conn, error) {
			a, b := net.Pipe()
			go func() { _, _ = io.Copy(io.Discard, b) }()
			return a, nil
		}, func() {})
	})
}
