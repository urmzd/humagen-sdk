package isolate_test

import (
	"context"
	"io"
	"slices"
	"testing"

	"github.com/urmzd/humagen-sdk/orchestration/isolation"
	poolleaser "github.com/urmzd/humagen-sdk/orchestration/isolation/isolate"
	"github.com/urmzd/humagen-sdk/sandbox/isolate"
	"github.com/urmzd/humagen-sdk/sandbox/isolate/local"
)

type seeing struct {
	isolate.Driver
	dirs *[]string
}

func (s seeing) Start(ctx context.Context, spec isolate.Spec) (isolate.Instance, error) {
	inst, err := s.Driver.Start(ctx, spec)
	if err != nil {
		return nil, err
	}
	return seen{inst, s.dirs}, nil
}

type seen struct {
	isolate.Instance
	dirs *[]string
}

func (s seen) Exec(ctx context.Context, c isolate.Command, io isolate.Stdio) (isolate.ExitStatus, error) {
	*s.dirs = c.HostDirs
	return s.Instance.Exec(ctx, c, io)
}

func TestALeaseForwardsHostDirectories(t *testing.T) {
	ctx := context.Background()
	var got []string
	leaser, err := poolleaser.New(seeing{local.Driver{Dir: t.TempDir(), Log: io.Discard}, &got}, poolleaser.Config{Image: "local"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = leaser.Close(ctx) }()
	inst, err := leaser.Lease(ctx, isolation.Request{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = inst.Close(ctx) }()
	if _, err := inst.Exec(ctx, isolation.Command{Argv: []string{"true"}, HostDirs: []string{"/work"}}, isolation.Stdio{}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []string{"/work"}) {
		t.Fatalf("host directories = %v", got)
	}
}
