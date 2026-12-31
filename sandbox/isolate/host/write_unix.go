//go:build darwin || linux

package host

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/urmzd/humagen-sdk/sandbox/isolate"
)

// WriteFile replaces the file rel, under the host directory dir, for a host
// that writes into a command's directory itself. It refuses what Protected
// refuses and follows no link: a process a command left behind could swap one
// in between the check and the write. perm is a new file's; one that is there
// keeps its own.
func WriteFile(dir, rel string, data []byte, perm fs.FileMode) error {
	parent, name, err := openParent(dir, rel, true)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(parent) }()
	var st unix.Stat_t
	switch err := unix.Fstatat(parent, name, &st, unix.AT_SYMLINK_NOFOLLOW); {
	case errors.Is(err, unix.ENOENT):
	case err != nil:
		return &fs.PathError{Op: "stat", Path: rel, Err: err}
	case st.Mode&unix.S_IFMT != unix.S_IFREG:
		return fmt.Errorf("%w: host: %q is not a regular file", isolate.ErrUnsupported, rel)
	default:
		perm = fs.FileMode(st.Mode & 0o777)
	}
	// A new file renamed into place also leaves any other name of the old
	// one, such as a hard link, as it was.
	temp := ".write-" + isolate.NewID()
	fd, err := unix.Openat(parent, temp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, uint32(perm.Perm()))
	if err != nil {
		return &fs.PathError{Op: "create", Path: rel, Err: err}
	}
	file := os.NewFile(uintptr(fd), temp) //nolint:gosec // an open file descriptor is not negative
	_, werr := file.Write(data)
	err = errors.Join(werr, file.Chmod(perm.Perm()), file.Close())
	if err == nil {
		err = unix.Renameat(parent, temp, parent, name)
	}
	if err != nil {
		_ = unix.Unlinkat(parent, temp, 0)
		return &fs.PathError{Op: "write", Path: rel, Err: err}
	}
	return nil
}

// RemoveFile removes the file rel under dir, on WriteFile's terms.
func RemoveFile(dir, rel string) error {
	parent, name, err := openParent(dir, rel, false)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(parent) }()
	if err := unix.Unlinkat(parent, name, 0); err != nil {
		return &fs.PathError{Op: "remove", Path: rel, Err: err}
	}
	return nil
}

// openParent opens the directory that holds rel, one name at a time and
// through no link, so that what it returns is where rel says it is.
func openParent(dir, rel string, create bool) (int, string, error) {
	if rel == "" || path.IsAbs(rel) || path.Clean(rel) != rel || rel == "." || rel == ".." || strings.HasPrefix(rel, "../") {
		return -1, "", fmt.Errorf("%w: host: %q is not a clean relative path", isolate.ErrInvalidCommand, rel)
	}
	if Protected(dir, rel) {
		return -1, "", fmt.Errorf("%w: host: %q is protected", isolate.ErrUnsupported, rel)
	}
	const open = unix.O_RDONLY | unix.O_DIRECTORY | unix.O_NOFOLLOW | unix.O_CLOEXEC
	at, err := unix.Open(dir, open, 0)
	if err != nil {
		return -1, "", &fs.PathError{Op: "open", Path: dir, Err: err}
	}
	names := strings.Split(rel, "/")
	for _, name := range names[:len(names)-1] {
		if create {
			if err := unix.Mkdirat(at, name, 0o700); err != nil && !errors.Is(err, unix.EEXIST) {
				_ = unix.Close(at)
				return -1, "", &fs.PathError{Op: "mkdir", Path: rel, Err: err}
			}
		}
		next, err := unix.Openat(at, name, open, 0)
		_ = unix.Close(at)
		if err != nil {
			return -1, "", &fs.PathError{Op: "open", Path: rel, Err: err}
		}
		at = next
	}
	return at, names[len(names)-1], nil
}
