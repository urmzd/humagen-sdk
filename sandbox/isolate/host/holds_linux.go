package host

import (
	"context"
	"path/filepath"
	"slices"
	"sync"

	"github.com/urmzd/humagen-sdk/sandbox/isolate"
)

// holds gives out directories to one holder at a time, a directory inside a
// held one among them. It covers this process only.
type holds struct {
	mu    sync.Mutex
	held  [][]string
	freed chan struct{} // closed, and replaced, at each release
}

var commandDirs = &holds{}

// acquire waits until no held directory is, holds, or is inside one of dirs,
// and takes them all at once. It returns what releases them.
func (h *holds) acquire(ctx context.Context, closed <-chan struct{}, dirs []string) (func(), error) {
	if len(dirs) == 0 {
		return func() {}, nil
	}
	mine := make([]string, len(dirs))
	for n, dir := range dirs {
		mine[n] = filepath.Clean(dir)
	}
	for {
		h.mu.Lock()
		if h.freed == nil {
			h.freed = make(chan struct{})
		}
		if !h.overlaps(mine) {
			h.held = append(h.held, mine)
			h.mu.Unlock()
			return sync.OnceFunc(func() { h.release(mine) }), nil
		}
		freed := h.freed
		h.mu.Unlock()
		select {
		case <-freed:
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-closed:
			return nil, isolate.ErrClosed
		}
	}
}

func (h *holds) overlaps(dirs []string) bool {
	for _, held := range h.held {
		for _, a := range held {
			for _, b := range dirs {
				if within(a, b) || within(b, a) {
					return true
				}
			}
		}
	}
	return false
}

func (h *holds) release(dirs []string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.held = slices.DeleteFunc(h.held, func(held []string) bool { return &held[0] == &dirs[0] })
	close(h.freed)
	h.freed = make(chan struct{})
}
