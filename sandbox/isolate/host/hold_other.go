//go:build !linux

package host

import "context"

// hold does nothing where the sandbox itself refuses a name: two commands in
// one directory have nothing of each other's to set aside.
func (i *instance) hold(context.Context, []string) (func(), error) { return func() {}, nil }
