//go:build linux || darwin

package extractor

import (
	"fmt"
	"syscall"
)

// constrainPDFWorker bounds what the worker may map and compute from here on.
// The address space limit counts what the process has mapped already, and a Go
// process reserves more than pdfWorkerMemoryBytes before main: a plain limit of
// that size would refuse every later mapping, so the budget starts at what is
// mapped now.
func constrainPDFWorker() error {
	mapped, err := mappedBytes()
	if err != nil {
		return fmt.Errorf("address space: %w", err)
	}
	memory := mapped + pdfWorkerMemoryBytes
	if err := setPDFWorkerLimit(syscall.RLIMIT_AS, memory, memory); err != nil {
		return fmt.Errorf("address space: %w", err)
	}
	if err := setPDFWorkerLimit(syscall.RLIMIT_CPU, pdfWorkerCPUSeconds, pdfWorkerCPUSeconds+1); err != nil {
		return fmt.Errorf("cpu: %w", err)
	}
	return nil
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
