// Package binary holds the relay's helper as built executables. It is a
// package of its own because the helper imports package relay: embedded
// there, each build would hold the one before it.
package binary

import (
	"bytes"
	"compress/gzip"
	_ "embed"
	"fmt"
	"io"
	"sync"
)

//go:generate go run generate.go

//go:embed helper-linux-amd64.gz
var helperAMD64 []byte

//go:embed helper-linux-arm64.gz
var helperARM64 []byte

var (
	binaryAMD64 = sync.OnceValues(func() ([]byte, error) { return unpack(helperAMD64) })
	binaryARM64 = sync.OnceValues(func() ([]byte, error) { return unpack(helperARM64) })
)

// For is the helper as a static Linux executable for a machine, named as
// uname -m does. Do not change what it returns.
func For(machine string) ([]byte, error) {
	switch machine {
	case "x86_64", "amd64":
		return binaryAMD64()
	case "aarch64", "arm64":
		return binaryARM64()
	}
	return nil, fmt.Errorf("relay: no helper for a %q machine", machine)
}

func unpack(z []byte) ([]byte, error) {
	r, err := gzip.NewReader(bytes.NewReader(z))
	if err != nil {
		return nil, err
	}
	return io.ReadAll(r)
}
