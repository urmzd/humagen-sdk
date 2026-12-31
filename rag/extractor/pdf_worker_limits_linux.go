package extractor

import (
	"bytes"
	"os"
	"strconv"
)

// mappedBytes is the size of this process's address space, or 0 where there is
// no /proc to say so.
func mappedBytes() (uint64, error) {
	statm, err := os.ReadFile("/proc/self/statm")
	if err != nil {
		return 0, nil
	}
	size, _, _ := bytes.Cut(statm, []byte(" "))
	pages, err := strconv.ParseUint(string(size), 10, 64)
	if err != nil {
		return 0, nil
	}
	return pages * uint64(os.Getpagesize()), nil //nolint:gosec // a page size is positive
}
