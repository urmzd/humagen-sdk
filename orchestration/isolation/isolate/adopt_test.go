package isolate_test

import (
	"bytes"
	"context"
	"io"
	"os"
	"testing"
	"time"

	"github.com/urmzd/humagen-sdk/orchestration/isolation"
	"github.com/urmzd/humagen-sdk/orchestration/isolation/isolate"
	sandbox "github.com/urmzd/humagen-sdk/sandbox/isolate"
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
