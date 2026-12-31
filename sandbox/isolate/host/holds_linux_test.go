package host

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestOneHolderOfADirectoryAtATime(t *testing.T) {
	h := &holds{}
	ctx := context.Background()
	first, err := h.acquire(ctx, nil, []string{"/a/repo"})
	if err != nil {
		t.Fatal(err)
	}
	other, err := h.acquire(ctx, nil, []string{"/a/other"})
	if err != nil {
		t.Fatal(err)
	}
	other()
	for _, dir := range []string{"/a/repo", "/a/repo/sub", "/a"} {
		short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
		if _, err := h.acquire(short, nil, []string{dir}); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%s was given out while /a/repo is held: %v", dir, err)
		}
		cancel()
	}
	done := make(chan struct{})
	go func() {
		release, err := h.acquire(ctx, nil, []string{"/a/repo/sub"})
		if err == nil {
			release()
		}
		close(done)
	}()
	first()
	first() // once only
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a release woke nobody")
	}
}
