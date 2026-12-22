//go:build ignore

// This program builds the helper for each platform instances run on and
// writes it compressed beside this file. The toolchain is pinned, so the
// same source gives the same bytes on any machine: CI builds them again and
// fails when they differ from what is committed.
package main

import (
	"bytes"
	"compress/gzip"
	"log"
	"os"
	"os/exec"
	"path/filepath"
)

const toolchain = "go1.27.5"

func main() {
	if os.Getenv("GOTOOLCHAIN") != toolchain {
		// The compressor's output depends on the toolchain too.
		cmd := exec.Command("go", "run", "generate.go")
		cmd.Env = append(os.Environ(), "GOTOOLCHAIN="+toolchain)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			log.Fatal(err)
		}
		return
	}
	dir, err := os.MkdirTemp("", "relay-")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(dir)
	for _, arch := range []string{"amd64", "arm64"} {
		out := filepath.Join(dir, arch)
		cmd := exec.Command("go", "build", "-trimpath", "-buildvcs=false", "-ldflags=-s -w -buildid=", "-o", out, "../helper")
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+arch, "GOAMD64=v1", "GOARM64=v8.0", "GOFLAGS=", "GOWORK=off", "GOEXPERIMENT=")
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			log.Fatal(err)
		}
		raw, err := os.ReadFile(out)
		if err != nil {
			log.Fatal(err)
		}
		var z bytes.Buffer
		w, _ := gzip.NewWriterLevel(&z, gzip.BestCompression)
		if _, err := w.Write(raw); err != nil {
			log.Fatal(err)
		}
		if err := w.Close(); err != nil {
			log.Fatal(err)
		}
		if err := os.WriteFile("helper-linux-"+arch+".gz", z.Bytes(), 0o644); err != nil {
			log.Fatal(err)
		}
		log.Printf("linux/%s: %d bytes, %d compressed", arch, len(raw), z.Len())
	}
}
