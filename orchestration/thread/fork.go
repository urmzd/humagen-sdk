package thread

import (
	"context"
	"fmt"
	"reflect"
)

// Fork starts one thread's journal as a copy of another's, up to a point.
//
// It appends the entries of from at or below through to to, unchanged, with the
// times they were first written. A run in to therefore replays the same messages, byte for byte, as a run in from pinned
// at through would, so a provider that keeps a request's prefix reuses the
// one it already holds. Nothing links the two journals afterwards: a later
// entry in either is never seen by the other.
//
// to must hold nothing, or a beginning of the same copy. That makes Fork safe
// to call again after a failure, and it finishes what an earlier call began.
// A journal that already went its own way within the copied range is refused
// with ErrInvalid, never spliced. A journal that holds the whole copy and
// more is left as it is.
//
// A long journal is copied in more than one Append, so a fork that failed
// partway holds a shorter history than was asked for. Accept no run in to, and
// append nothing else to it, until Fork has returned nil.
//
// Fork checks no one's access: the host decides who may start a thread from
// what another one holds.
func Fork(ctx context.Context, store Store, from, to Key, through uint64) error {
	if store == nil {
		return fmt.Errorf("%w: fork needs a store", ErrInvalid)
	}
	if err := from.Validate(); err != nil {
		return err
	}
	if err := to.Validate(); err != nil {
		return err
	}
	switch {
	case from == to:
		return fmt.Errorf("%w: fork %s into itself", ErrInvalid, from)
	case from.Tenant != to.Tenant:
		return fmt.Errorf("%w: fork %s into another tenant's thread", ErrInvalid, from)
	case through == 0:
		return nil
	}
	entries, err := store.History(ctx, from, through)
	if err != nil {
		return fmt.Errorf("thread: fork %s up to %d: %w", from, through, err)
	}
	head, err := store.Head(ctx, to)
	if err != nil {
		return fmt.Errorf("thread: fork into %s: %w", to, err)
	}
	held, err := store.History(ctx, to, min(head, through))
	if err != nil {
		return fmt.Errorf("thread: fork into %s: %w", to, err)
	}
	if err := sameEntries(to, held, entries); err != nil {
		return err
	}
	for rest := entries[len(held):]; len(rest) > 0; {
		batch := rest[:min(len(rest), MaxWindow)]
		rest = rest[len(batch):]
		got, err := store.Append(ctx, to, batch...)
		if err != nil {
			return fmt.Errorf("thread: fork into %s: %w", to, err)
		}
		// Another writer that got in between moves the copy off the
		// sequence it was read at.
		if err := sameEntries(to, got, batch); err != nil {
			return err
		}
	}
	return nil
}

// sameEntries refuses entries of a thread that are not the ones being copied
// to it, at the same place.
func sameEntries(to Key, got, want []Entry) error {
	for i := range got {
		g, w := got[i], want[i]
		if g.Seq != w.Seq || g.Role != w.Role || g.Text != w.Text || g.RunID != w.RunID ||
			g.SurfaceID != w.SurfaceID || g.Actor != w.Actor || !sameFiles(g, w) {
			return fmt.Errorf("%w: thread %s already holds something else at %d", ErrInvalid, to, w.Seq)
		}
	}
	return nil
}

func sameFiles(a, b Entry) bool {
	return len(a.Attachments) == 0 && len(b.Attachments) == 0 || reflect.DeepEqual(a.Attachments, b.Attachments)
}
