package extractor

import (
	"errors"
	"syscall"
)

// mappedBytesStep is how closely mappedBytes finds the size.
const mappedBytesStep = 16 << 20

// mappedBytes is the size of this process's address space, rounded down to a
// step, so a budget added to it is never more than its name says.
//
// macOS has no /proc. It refuses an address space limit below what the process
// has mapped (EINVAL), and that is several hundred GiB on Apple silicon before
// main. So the size is the largest limit it refuses. The size proc_info
// reports is not used: for an Intel build under Rosetta it leaves out regions
// that the limit counts.
//
// Every limit the search sets is lifted at once, so that a mapping made by
// another thread meanwhile is not refused.
func mappedBytes() (uint64, error) {
	var current syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_AS, &current); err != nil {
		return 0, err
	}
	refused, accepted := uint64(0), current.Cur/mappedBytesStep+1
	for accepted-refused > 1 {
		middle := refused + (accepted-refused)/2
		err := syscall.Setrlimit(syscall.RLIMIT_AS, &syscall.Rlimit{Cur: middle * mappedBytesStep, Max: current.Max})
		if errors.Is(err, syscall.EINVAL) {
			refused = middle
			continue
		}
		if err != nil {
			return 0, err
		}
		if err := syscall.Setrlimit(syscall.RLIMIT_AS, &current); err != nil {
			return 0, err
		}
		accepted = middle
	}
	if refused == 0 {
		// macOS before 12 takes any limit and enforces none.
		return 0, errors.New("this system does not enforce the limit")
	}
	return refused * mappedBytesStep, nil
}
