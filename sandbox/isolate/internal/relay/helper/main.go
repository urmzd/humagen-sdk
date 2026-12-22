// Command helper is the relay's side inside an instance: it listens on the
// address it is given and carries each connection over its standard input
// and output (package relay). It ends when its input does.
//
// It is built into the binaries relay embeds by ../binary/generate.go. Run
// "go generate ./sandbox/isolate/internal/relay/..." after a change here or in
// package relay.
package main

import (
	"net"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"time"

	"github.com/urmzd/humagen-sdk/sandbox/isolate/internal/relay"
)

func main() {
	// It lives inside the instance's own limits, so it stays small.
	runtime.GOMAXPROCS(1)
	debug.SetMemoryLimit(32 << 20)
	if len(os.Args) != 2 {
		fail("usage: helper ADDRESS")
	}
	// The driver stored this file in a directory of its own. Deleted, it
	// takes the instance's memory only while it runs.
	_ = os.Remove(os.Args[0])               //nolint:gosec // its own path, from the driver
	_ = os.Remove(filepath.Dir(os.Args[0])) //nolint:gosec // as above
	// A helper whose host went away can hold the address for a moment.
	var ln net.Listener
	var err error
	for range 20 {
		if ln, err = net.Listen("tcp", os.Args[1]); err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		fail(err.Error())
	}
	if err := relay.Listen(ln, os.Stdin, os.Stdout); err != nil {
		fail(err.Error())
	}
}

func fail(msg string) {
	_, _ = os.Stderr.WriteString("relay: " + msg + "\n")
	os.Exit(1)
}
