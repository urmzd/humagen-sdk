//go:build linux || darwin

package extractor

import (
	"bytes"
	"fmt"
	"os"
	"strconv"
	"syscall"
)

// constrainPDFWorker bounds what the worker may map and compute from here on.
// The address space limit counts what the process has mapped already, and a Go
// process reserves more than pdfWorkerMemoryBytes before main: a plain limit of
// that size would refuse every later mapping, so the budget starts at what is
// mapped now.
func constrainPDFWorker() error {
	memory := mappedBytes() + pdfWorkerMemoryBytes
	if err := setPDFWorkerLimit(syscall.RLIMIT_AS, memory, memory); err != nil {
		return fmt.Errorf("address space: %w", err)
	}
	if err := setPDFWorkerLimit(syscall.RLIMIT_CPU, pdfWorkerCPUSeconds, pdfWorkerCPUSeconds+1); err != nil {
		return fmt.Errorf("cpu: %w", err)
	}
	return nil
}

// mappedBytes is the size of this process's address space, or 0 where there is
// no /proc to say so, as on macOS.
func mappedBytes() uint64 {
	statm, err := os.ReadFile("/proc/self/statm")
	if err != nil {
		return 0
	}
	size, _, _ := bytes.Cut(statm, []byte(" "))
	pages, err := strconv.ParseUint(string(size), 10, 64)
	if err != nil {
		return 0
	}
	return pages * uint64(os.Getpagesize()) //nolint:gosec // a page size is positive
}

func setPDFWorkerLimit(resource int, soft, hard uint64) error {
	var current syscall.Rlimit
	if err := syscall.Getrlimit(resource, &current); err != nil {
		return err
	}
	if current.Max < hard {
		hard = current.Max
	}
	if current.Cur < soft {
		soft = current.Cur
	}
	if soft > hard {
		soft = hard
	}
	return syscall.Setrlimit(resource, &syscall.Rlimit{Cur: soft, Max: hard})
}
