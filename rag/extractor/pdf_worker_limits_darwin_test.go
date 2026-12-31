package extractor

import (
	"errors"
	"syscall"
	"testing"
)

// The worker's budget starts at the size macOS compares a limit with: macOS
// refuses the size mappedBytes finds, and takes one the budget above it. The
// search leaves the limit as it was.
func TestMappedBytesIsWhatMacOSCompares(t *testing.T) {
	var before, after syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_AS, &before); err != nil {
		t.Fatal(err)
	}
	mapped, err := mappedBytes()
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Getrlimit(syscall.RLIMIT_AS, &after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("the search left the limit at %+v, want %+v", after, before)
	}

	limit := syscall.Rlimit{Cur: mapped, Max: before.Max}
	if err := syscall.Setrlimit(syscall.RLIMIT_AS, &limit); !errors.Is(err, syscall.EINVAL) {
		t.Fatalf("a limit of the %d bytes found: %v, want EINVAL", mapped, err)
	}
	limit.Cur = mapped + pdfWorkerMemoryBytes
	if err := syscall.Setrlimit(syscall.RLIMIT_AS, &limit); err != nil {
		t.Fatalf("a limit the budget above the %d bytes found: %v", mapped, err)
	}
	if err := syscall.Setrlimit(syscall.RLIMIT_AS, &before); err != nil {
		t.Fatal(err)
	}
}
