// Command procargs prints another process's arguments and environment, for
// the host driver's test that a sandbox cannot.
package main

import (
	"fmt"
	"os"
	"strconv"
	"time"

	"golang.org/x/sys/unix"
)

func main() {
	if os.Args[1] == "sleep" {
		time.Sleep(30 * time.Second)
		return
	}
	pid, err := strconv.Atoi(os.Args[1])
	if err != nil {
		panic(err)
	}
	raw, err := unix.SysctlRaw("kern.procargs2", pid)
	fmt.Println(string(raw), err)
}
