// Package relay carries connections out of an instance that has no network.
//
// A helper process inside the instance (package helper, which package binary
// holds as a static executable) listens on the instance's own loopback. Each connection it
// accepts is a stream of frames on its standard input and output, which the
// driver holds, and the driver's side (Host) connects each stream to one
// address: the egress gate. So the instance needs no interface, no route and
// no name server, and the one place a stream can lead is fixed on the host's
// side, whatever runs in the instance.
//
// # Trust
//
// Host treats everything it reads as hostile. A frame past a stream's
// window, a stream opened twice or an unknown frame ends the relay with
// ErrProtocol. What the instance can make Host do is open at most
// hostStreams connections to the one address and send bytes on them.
//
// Orthogonality boundary: this package moves bytes. It does not know the
// gate, its tokens, or how the driver runs the helper.
package relay

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
)

const (
	// MaxStreams is the most connections open at once. The helper leaves
	// more unaccepted until one ends.
	MaxStreams = 128
	// hostStreams is the most Host holds. A stream can end on the helper's
	// side, which then opens another, before it has ended on the host's.
	hostStreams = 4 * MaxStreams
	// window is the most bytes a side sends on a stream before the other
	// has passed them on, so one slow connection holds up no other.
	window = 128 << 10
	// maxData is the most bytes one data frame carries.
	maxData = 32 << 10

	headerSize = 9 // type, stream, length
)

// Frame types. A stream is opened by the helper alone.
const (
	frameHello  byte = iota + 1 // the helper listens; stream 0
	frameOpen                   // a connection was accepted
	frameData                   // bytes of the stream
	frameEOF                    // the sender sends no more on the stream
	frameReset                  // the stream is over in both directions
	frameCredit                 // the sender passed on this many bytes
)

var (
	// ErrProtocol is a frame the other side may not send.
	ErrProtocol = errors.New("relay: protocol error")
	// ErrNotListening is returned by Host when the helper ended before it
	// listened.
	ErrNotListening = errors.New("relay: the helper did not start")
)

// Host runs the host's side over r and w, the helper's output and input,
// until r ends or ctx does. It calls ready once the helper listens, and dial
// for each stream. It closes every connection before it returns.
func Host(ctx context.Context, r io.Reader, w io.Writer, dial func(context.Context) (net.Conn, error), ready func()) error {
	typ, id, data, err := readFrame(r, make([]byte, maxData))
	if err != nil {
		return fmt.Errorf("%w: %w", ErrNotListening, err)
	}
	if typ != frameHello || id != 0 || len(data) != 0 {
		return fmt.Errorf("%w: no hello", ErrProtocol)
	}
	ready()
	m := newMux(w)
	return m.run(ctx, r, func(ctx context.Context, s *stream) {
		conn, err := dial(ctx)
		if err != nil {
			m.reset(s)
			return
		}
		m.carry(s, conn)
	})
}

// Listen runs the helper's side: it says it listens, then carries each
// connection ln accepts over r and w until r ends. It closes ln.
func Listen(ln net.Listener, r io.Reader, w io.Writer) error {
	m := newMux(w)
	if err := m.send(frameHello, 0, nil); err != nil {
		_ = ln.Close()
		return err
	}
	slots := make(chan struct{}, MaxStreams)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for id := uint32(1); ; id++ {
			slots <- struct{}{}
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			s, err := m.add(id)
			if err != nil {
				_ = conn.Close()
				return
			}
			if m.send(frameOpen, id, nil) != nil {
				_ = conn.Close()
				m.remove(s)
				m.streams.Done()
				return
			}
			go func() {
				defer m.streams.Done()
				m.carry(s, conn)
				<-slots
			}()
		}
	}()
	err := m.run(context.Background(), r, nil)
	_ = ln.Close()
	<-done
	return err
}

// mux is one side's streams over one writer.
type mux struct {
	wmu sync.Mutex
	w   io.Writer
	buf [headerSize + maxData]byte // guarded by wmu

	mu      sync.Mutex
	open    map[uint32]*stream
	last    uint32 // the highest stream opened
	over    bool
	streams sync.WaitGroup
}

func newMux(w io.Writer) *mux { return &mux{w: w, open: map[uint32]*stream{}} }

// stream is one connection's two directions. Its fields are guarded by mu,
// and changed announces each change.
type stream struct {
	id      uint32
	mu      sync.Mutex
	changed *sync.Cond
	in      []byte // received and not passed on yet
	inEOF   bool
	credit  int // what may still be sent
	over    bool
	conn    net.Conn
}

func (s *stream) end() {
	s.mu.Lock()
	s.over = true
	if s.conn != nil {
		_ = s.conn.Close()
	}
	s.changed.Broadcast()
	s.mu.Unlock()
}

var errOver = errors.New("relay: over")

// add records a new stream, which the caller counts out of m.streams when it
// is done with it. IDs only go up, so one is never used twice.
func (m *mux) add(id uint32) (*stream, error) {
	s := &stream{id: id, credit: window}
	s.changed = sync.NewCond(&s.mu)
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case m.over:
		return nil, errOver
	case id <= m.last:
		return nil, fmt.Errorf("%w: stream %d opened again", ErrProtocol, id)
	}
	m.last = id
	m.open[id] = s
	m.streams.Add(1)
	return s, nil
}

func (m *mux) remove(s *stream) {
	m.mu.Lock()
	delete(m.open, s.id)
	m.mu.Unlock()
	s.end()
}

// reset ends a stream on both sides.
func (m *mux) reset(s *stream) {
	_ = m.send(frameReset, s.id, nil)
	m.remove(s)
}

func (m *mux) send(typ byte, id uint32, data []byte) error {
	m.wmu.Lock()
	defer m.wmu.Unlock()
	m.buf[0] = typ
	binary.BigEndian.PutUint32(m.buf[1:], id)
	binary.BigEndian.PutUint32(m.buf[5:], uint32(len(data))) //nolint:gosec // at most maxData
	n := copy(m.buf[headerSize:], data)
	_, err := m.w.Write(m.buf[:headerSize+n])
	return err
}

// readFrame reads one frame into buf, which data aliases.
func readFrame(r io.Reader, buf []byte) (typ byte, id uint32, data []byte, err error) {
	var h [headerSize]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return 0, 0, nil, err
	}
	n := binary.BigEndian.Uint32(h[5:])
	if n > uint32(len(buf)) { //nolint:gosec // buf is maxData
		return 0, 0, nil, fmt.Errorf("%w: a frame of %d bytes", ErrProtocol, n)
	}
	if _, err := io.ReadFull(r, buf[:n]); err != nil {
		return 0, 0, nil, err
	}
	return h[0], binary.BigEndian.Uint32(h[1:]), buf[:n], nil
}

// run reads frames until r or ctx ends, or a frame breaks the protocol, and
// then ends every stream. It never writes, so two sides that both have much
// to send cannot wait on each other. accept, when not nil, takes the streams
// the other side opens.
func (m *mux) run(ctx context.Context, r io.Reader, accept func(context.Context, *stream)) error {
	ctx, cancel := context.WithCancel(ctx)
	defer func() {
		cancel()
		m.mu.Lock()
		m.over = true
		left := m.open
		m.open = map[uint32]*stream{}
		m.mu.Unlock()
		for _, s := range left {
			s.end()
		}
		m.streams.Wait()
	}()
	br, buf := bufio.NewReaderSize(r, maxData), make([]byte, maxData)
	for {
		typ, id, data, err := readFrame(br, buf)
		if err != nil {
			if errors.Is(err, io.EOF) || ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
		if typ == frameOpen && accept != nil && len(data) == 0 {
			s, err := m.add(id)
			if err != nil {
				return err
			}
			m.mu.Lock()
			many := len(m.open) > hostStreams
			m.mu.Unlock()
			if many {
				m.streams.Done()
				return fmt.Errorf("%w: more than %d streams", ErrProtocol, hostStreams)
			}
			go func() {
				defer m.streams.Done()
				accept(ctx, s)
			}()
			continue
		}
		m.mu.Lock()
		s, known := m.open[id], id != 0 && id <= m.last
		m.mu.Unlock()
		if !known {
			return fmt.Errorf("%w: frame %d for stream %d", ErrProtocol, typ, id)
		}
		if s == nil {
			continue // it ended here while the frame was on its way
		}
		if err := s.receive(typ, data); err != nil {
			return err
		}
	}
}

// receive takes one frame for s.
func (s *stream) receive(typ byte, data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	defer s.changed.Broadcast()
	switch {
	case typ == frameData && !s.inEOF && len(s.in)+len(data) <= window:
		s.in = append(s.in, data...)
	case typ == frameEOF && len(data) == 0:
		s.inEOF = true
	case typ == frameReset && len(data) == 0:
		s.over = true
		if s.conn != nil {
			_ = s.conn.Close()
		}
	case typ == frameCredit && len(data) == 4:
		n := binary.BigEndian.Uint32(data)
		if n > window || s.credit+int(n) > window {
			return fmt.Errorf("%w: too much credit", ErrProtocol)
		}
		s.credit += int(n)
	default:
		return fmt.Errorf("%w: frame %d of %d bytes", ErrProtocol, typ, len(data))
	}
	return nil
}

// carry moves bytes between s and conn until both directions end or either
// side fails, then ends both.
func (m *mux) carry(s *stream, conn net.Conn) {
	s.mu.Lock()
	s.conn = conn
	over := s.over
	s.mu.Unlock()
	if over {
		_ = conn.Close()
		m.remove(s)
		return
	}
	var both sync.WaitGroup
	var once sync.Once
	fail := func() { once.Do(func() { m.reset(s) }) }
	both.Go(func() {
		if m.outward(s, conn) != nil {
			fail()
		}
	})
	both.Go(func() {
		if m.inward(s, conn) != nil {
			fail()
		}
	})
	both.Wait()
	m.remove(s)
}

// outward sends what conn says.
func (m *mux) outward(s *stream, conn net.Conn) error {
	buf := make([]byte, maxData)
	for {
		s.mu.Lock()
		for s.credit == 0 && !s.over {
			s.changed.Wait()
		}
		room, over := s.credit, s.over
		s.mu.Unlock()
		if over {
			return errOver
		}
		n, err := conn.Read(buf[:min(room, len(buf))])
		if n > 0 {
			s.mu.Lock()
			s.credit -= n
			s.mu.Unlock()
			if err := m.send(frameData, s.id, buf[:n]); err != nil {
				return err
			}
		}
		if errors.Is(err, io.EOF) {
			return m.send(frameEOF, s.id, nil)
		}
		if err != nil {
			return err
		}
	}
}

// inward gives conn what was received, and tells the other side.
func (m *mux) inward(s *stream, conn net.Conn) error {
	var spare []byte
	for {
		s.mu.Lock()
		for len(s.in) == 0 && !s.inEOF && !s.over {
			s.changed.Wait()
		}
		data, over := s.in, s.over
		s.in = spare[:0]
		s.mu.Unlock()
		if over {
			return errOver
		}
		if len(data) == 0 {
			if c, ok := conn.(interface{ CloseWrite() error }); ok {
				return c.CloseWrite()
			}
			return nil
		}
		if _, err := conn.Write(data); err != nil {
			return err
		}
		var n [4]byte
		binary.BigEndian.PutUint32(n[:], uint32(len(data))) //nolint:gosec // at most window
		if err := m.send(frameCredit, s.id, n[:]); err != nil {
			return err
		}
		spare = data
	}
}
