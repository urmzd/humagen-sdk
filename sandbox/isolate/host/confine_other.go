//go:build !darwin && !linux

package host

import (
	"fmt"
	"runtime"

	"github.com/urmzd/humagen-sdk/sandbox/isolate"
)

func available() error {
	return fmt.Errorf("%w: host: no sandbox for %s yet", isolate.ErrUnsupported, runtime.GOOS)
}

func (i *instance) confine(isolate.Command) ([]string, []string, finish, error) {
	return nil, nil, nil, available()
}
