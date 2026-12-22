package isolate_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"testing"
	"time"

	"github.com/urmzd/humagen-sdk/orchestration/isolation"
	"github.com/urmzd/humagen-sdk/orchestration/isolation/isolate"
	sandbox "github.com/urmzd/humagen-sdk/sandbox/isolate"
	"github.com/urmzd/humagen-sdk/sandbox/isolate/egress"
	"github.com/urmzd/humagen-sdk/sandbox/isolate/local"
)

// A second leaser, as the next process of the host has, takes up what the
// first left running, and the slot it takes is its own.
func TestALeaserAdoptsWhatAnotherLeft(t *testing.T) {
	ctx := context.Background()
	d := local.Driver{Dir: t.TempDir(), Log: io.Discard}
	leaser := func() *isolate.Leaser {
		l, err := isolate.New(d, isolate.Config{Image: "host", Pool: sandbox.PoolConfig{Max: 1}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = l.Close(ctx) })
		return l
	}
	first, next := leaser(), leaser()
	inst, err := first.Lease(ctx, isolation.Request{})
	if err != nil {
		t.Fatal(err)
	}
	if err := inst.(isolate.Keeper).Keep(ctx, time.Minute); err != nil {
		t.Fatal(err)
	}
	p, err := sandbox.Spawn(ctx, isolate.Execer(inst), "build", sandbox.Command{
		Argv: []string{"sh", "-c", "echo $WHO; sleep 1; echo done"},
		Env:  map[string]string{"PATH": os.Getenv("PATH"), "WHO": "me"},
	})
	if err != nil {
		t.Fatal(err)
	}

	again, err := next.Adopt(ctx, inst.ID())
	if err != nil {
		t.Fatal(err)
	}
	if s := next.Stats(); s.Leased != 1 {
		t.Fatalf("stats %+v, want the adopted instance leased", s)
	}
	q, err := sandbox.ProcessOf(isolate.Execer(again), p.ID())
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if st, _, err := q.Follow(ctx, 0, &out); err != nil || st.Code != 0 || out.String() != "me\ndone\n" {
		t.Fatalf("out %q, exit %d, err %v", out.String(), st.Code, err)
	}
	if err := again.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if s := next.Stats(); s.Leased != 0 {
		t.Fatalf("stats %+v after the close", s)
	}
	if _, err := next.Adopt(ctx, inst.ID()); err == nil || next.Stats().Leased != 0 {
		t.Fatalf("adopting a closed instance: %v, stats %+v", err, next.Stats())
	}
}

// The next process grants an instance it adopts what it names, with the token
// the commands that already run there have.
func TestALeaserAdoptsWithAGrant(t *testing.T) {
	ctx := context.Background()
	d := local.Driver{Dir: t.TempDir(), Log: io.Discard}
	leaser := func() (*isolate.Leaser, *egress.Gate) {
		g := egress.New(egress.Config{Key: bytes.Repeat([]byte("k"), egress.MinKey)})
		l, err := isolate.New(d, isolate.Config{Image: "host", Egress: &isolate.Egress{Gate: g, Address: "127.0.0.1:3128"}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = l.Close(ctx) })
		return l, g
	}
	proxy := func(inst isolation.Instance) string {
		t.Helper()
		var out bytes.Buffer
		if _, err := inst.Exec(ctx, isolation.Command{Argv: []string{"sh", "-c", "echo $HTTPS_PROXY"}}, isolation.Stdio{Stdout: &out}); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	first, _ := leaser()
	next, gate := leaser()
	inst, err := first.Lease(ctx, isolation.Request{Run: "r1", Egress: []string{"a.test", "b.test"}})
	if err != nil {
		t.Fatal(err)
	}
	id := inst.ID()
	again, err := next.AdoptFor(ctx, id, isolation.Request{Run: "r1", Egress: []string{"a.test"}})
	if err != nil {
		t.Fatal(err)
	}
	if was, now := proxy(inst), proxy(again); was != now || len(now) < 64 {
		t.Fatalf("the commands' proxy was %q and is %q", was, now)
	}
	if req, ok := next.Granted(id); !ok || req.Run != "r1" || len(req.Egress) != 1 {
		t.Fatalf("granted %+v, %v; want what the adopter named", req, ok)
	}
	if _, err := next.AdoptFor(ctx, id, isolation.Request{}); !errors.Is(err, egress.ErrDuplicateGrant) || next.Stats().Leased != 1 {
		t.Fatalf("adopted twice: %v, stats %+v", err, next.Stats())
	}
	if err := again.Close(ctx); err != nil {
		t.Fatal(err)
	}
	// Neither the close nor a failed adoption leaves a grant behind.
	if _, err := next.AdoptFor(ctx, id, isolation.Request{}); !errors.Is(err, sandbox.ErrInstanceDied) {
		t.Fatalf("adopting a closed instance: %v", err)
	}
	if _, ok := next.Granted(id); ok {
		t.Fatal("a grant is left")
	}
	if _, err := gate.Grant(id, egress.Policy{}); err != nil {
		t.Fatalf("the gate still holds the grant: %v", err)
	}
}
