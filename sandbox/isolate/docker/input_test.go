package docker

import (
	"bytes"
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/urmzd/humagen-sdk/sandbox/isolate"
)

// An input with nothing in it is not sent: the daemon now and then misses
// its end, and the command waited for that until its timeout.
func TestAnEmptyInputIsNotSent(t *testing.T) {
	exec := func(i *instance, in io.Reader) error {
		_, err := i.Exec(context.Background(), isolate.Command{Argv: []string{"cat"}}, isolate.Stdio{Stdin: in})
		return err
	}
	write := func(i *instance, in io.Reader) error {
		return execFiles{i: i, dir: isolate.WorkDir}.Write(context.Background(), "f", in)
	}
	for name, tc := range map[string]struct {
		run  func(*instance, io.Reader) error
		in   io.Reader
		sent bool
	}{
		"a command, empty string":             {exec, strings.NewReader(""), false},
		"a command, empty bytes":              {exec, bytes.NewReader(nil), false},
		"a command, text":                     {exec, strings.NewReader("x"), true},
		"a command, an input of unknown size": {exec, io.MultiReader(), true},
		"a file, none":                        {write, nil, false},
		"a file, empty string":                {write, strings.NewReader(""), false},
		"a file, empty and of unknown size":   {write, io.MultiReader(), false},
		"a file, text":                        {write, strings.NewReader("x"), true},
	} {
		t.Run(name, func(t *testing.T) {
			i, bin := fakeCLI(t)
			if err := tc.run(i, tc.in); err != nil {
				t.Fatal(err)
			}
			if args := readLines(t, bin+".args"); slices.Contains(args, "--interactive") != tc.sent {
				t.Errorf("args %q: want an input sent: %v", args, tc.sent)
			}
		})
	}
}

// A file whose contents cannot be read is left as it was.
func TestAWriteWithoutItsContentsChangesNothing(t *testing.T) {
	i, bin := fakeCLI(t)
	broken := errors.New("broken")
	err := execFiles{i: i, dir: isolate.WorkDir}.Write(context.Background(), "f", iotest.ErrReader(broken))
	if !errors.Is(err, broken) {
		t.Errorf("err = %v, want the reader's", err)
	}
	if args := readLines(t, bin+".args"); args != nil {
		t.Errorf("the CLI was run: %q", args)
	}
}
