//go:build !darwin && !linux

package host

import "io/fs"

// WriteFile is unsupported where there is no host sandbox.
func WriteFile(string, string, []byte, fs.FileMode) error { return available() }

// RemoveFile is unsupported where there is no host sandbox.
func RemoveFile(string, string) error { return available() }
