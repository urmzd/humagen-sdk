package bus

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/urmzd/humagen-sdk/orchestration/event"
)

// scriptedLeases always grants the lease. Its reader delivers the positions
// 1, 2, 3 and so on, and calls taken once it has taken an event off the
// stream and before it returns it: the moment at which a caller's deadline
// can pass, or the lease go, with an event in hand.
type scriptedLeases struct {
	leases // nil: a method the test does not script panics
	pos    uint64
	taken  func(pos uint64)
}

func (l *scriptedLeases) claim(context.Context, string, string, string, string, time.Duration) (uint64, bool, error) {
	return 0, true, nil
}

func (l *scriptedLeases) release(context.Context, string, string, string) error { return nil }

func (l *scriptedLeases) read(context.Context, Subscription, uint64) (positioned, error) {
	return l, nil
}

func (l *scriptedLeases) next(ctx context.Context) (Delivery, error) {
	if err := ctx.Err(); err != nil {
		return Delivery{}, err
	}
	l.pos++
	l.taken(l.pos)
	return Delivery{Event: event.Envelope{Tenant: "acme"}, Pos: l.pos}, nil
}

func (l *scriptedLeases) Close() error { return nil }

func scriptedGroup(t *testing.T, l *scriptedLeases) *groupStream {
	t.Helper()
	g := newGroupStream(t.Context(), l, "observer", Subscription{Tenant: "acme"}, time.Minute)
	t.Cleanup(func() { _ = g.Close() })
	return g
}

// The reader has moved past an event it took, so an event dropped because
// the caller's context ended would never be read again, and the caller's
// next commit would move the cursor past it for good.
func TestGroupRecvKeepsAnEventTakenAsItsContextEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	g := scriptedGroup(t, &scriptedLeases{taken: func(pos uint64) {
		if pos == 1 {
			cancel()
		}
	}})

	d, err := g.Recv(ctx)
	if err != nil || d.Pos != 1 {
		t.Fatalf("Recv whose context ended with event 1 taken = %d, %v; want event 1", d.Pos, err)
	}
	if _, err := g.Recv(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Recv on an ended context = %v, want context.Canceled", err)
	}
	if d, err := g.Recv(t.Context()); err != nil || d.Pos != 2 {
		t.Fatalf("the next Recv = %d, %v; want event 2, right after the last one", d.Pos, err)
	}
}

// An event taken as the stream ends belongs to the lease's next owner, which
// reads it again from the committed cursor. That holds whether or not the
// caller's context ended too.
func TestGroupRecvDropsAnEventTakenAsTheStreamEnds(t *testing.T) {
	for _, c := range []struct {
		name string
		end  func(g *groupStream)
		want error
	}{
		{"lease lost", func(g *groupStream) {
			g.mu.Lock()
			g.lost = true
			g.mu.Unlock()
		}, ErrLeaseLost},
		{"closed", func(g *groupStream) { _ = g.Close() }, ErrClosed},
	} {
		for _, expired := range []bool{false, true} {
			name := c.name
			if expired {
				name += " as the context ends"
			}
			t.Run(name, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				var g *groupStream
				g = scriptedGroup(t, &scriptedLeases{taken: func(uint64) {
					c.end(g)
					if expired {
						cancel()
					}
				}})
				if d, err := g.Recv(ctx); !errors.Is(err, c.want) || d.Pos != 0 {
					t.Fatalf("Recv = %d, %v; want no event and %v", d.Pos, err, c.want)
				}
			})
		}
	}
}
