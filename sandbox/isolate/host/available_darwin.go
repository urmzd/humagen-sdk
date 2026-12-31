package host

import (
	"fmt"
	"os"

	"github.com/urmzd/humagen-sdk/sandbox/isolate"
)

func available() error {
	if _, err := os.Stat(sandboxExec); err != nil {
		return fmt.Errorf("%w: host: %s is missing", isolate.ErrUnsupported, sandboxExec)
	}
	return nil
}
