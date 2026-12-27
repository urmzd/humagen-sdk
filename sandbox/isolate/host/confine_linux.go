package host

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"syscall"

	"github.com/urmzd/humagen-sdk/sandbox/isolate"
)

// bwrap is named by its path: a PATH lookup could find another.
const bwrap = "/usr/bin/bwrap"

// readOnly is bubblewrap's flag for a mount nothing writes.
const readOnly = "--ro-bind"

// maxEntries bounds the walk of a host directory, before and after each
// command. A larger one is refused rather than left partly looked at.
const maxEntries = 500_000

// refusedSuffix makes a protected name one that nothing runs.
const refusedSuffix = ".sandbox-refused"

func available() error {
	if _, err := os.Stat(bwrap); err != nil {
		return fmt.Errorf("%w: host: %s is missing; install bubblewrap", isolate.ErrUnsupported, bwrap)
	}
	return nil
}

// systemRead are the paths every command may read.
var systemRead = []string{"/usr", "/bin", "/sbin", "/lib", "/lib32", "/lib64", "/opt", "/etc"}

// inode names an entry whatever it is called.
type inode struct{ dev, ino uint64 }

func inodeOf(info fs.FileInfo) inode {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return inode{}
	}
	return inode{uint64(st.Dev), st.Ino} //nolint:unconvert // Dev's type differs by architecture
}

// before is what was protected in a command's host directories when it
// started. Linux cannot refuse a name, so what is there afterwards is
// compared with it.
type before struct {
	dirs []string
	// entries are read-only mounts while the command runs, so it can neither
	// change nor remove one, and no other file takes over its inode.
	entries map[inode]bool
	// links are where each link led. A link cannot be a mount point, so one
	// may be removed, and its inode is then another file's to have: only the
	// same path leading to the same place is the same link.
	links map[string]string
}

// note records the entry at path, and reports whether it is to be mounted.
func (b *before) note(path string, info fs.FileInfo) (bool, error) {
	if info.Mode()&fs.ModeSymlink == 0 {
		b.entries[inodeOf(info)] = true
		return true, nil
	}
	to, err := os.Readlink(path)
	b.links[path] = to
	return false, err
}

// had reports whether the entry at path was there before.
func (b *before) had(path string, info fs.FileInfo) bool {
	if info.Mode()&fs.ModeSymlink == 0 {
		return b.entries[inodeOf(info)]
	}
	was, ok := b.links[path]
	to, err := os.Readlink(path)
	return ok && err == nil && to == was
}

// add takes in what is protected in dir and returns the paths to mount
// read-only.
func (b *before) add(dir string) ([]string, error) {
	b.dirs = append(b.dirs, dir)
	var mounts []string
	note := func(path string, info fs.FileInfo) error {
		mount, err := b.note(path, info)
		if mount {
			mounts = append(mounts, path)
		}
		return err
	}
	err := walk(dir, func(path string, info fs.FileInfo) (bool, error) { return true, note(path, info) })
	if err != nil {
		return nil, err
	}
	g, err := guard(dir, true)
	if err != nil {
		return nil, err
	}
	for _, path := range append(g.turns, g.whole...) {
		if info, err := os.Lstat(path); err == nil {
			if err := note(path, info); err != nil {
				return nil, err
			}
		}
	}
	return mounts, nil
}

// walk calls found for each entry under dir with a protected name, and does
// not enter one it says to skip. It stops at the first thing it cannot look
// at, since no command may start over one.
func walk(dir string, found func(path string, info fs.FileInfo) (skip bool, err error)) error {
	seen := 0
	return filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		// A directory the person cannot list is guarded whole (guard).
		if errors.Is(err, fs.ErrPermission) {
			return nil
		}
		if err != nil {
			return err
		}
		if seen++; seen > maxEntries {
			return fmt.Errorf("%s holds more than %d entries", dir, maxEntries)
		}
		if path == dir || !isProtected(path) {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		skip, err := found(path, info)
		if err == nil && skip && d.IsDir() {
			return filepath.SkipDir
		}
		return err
	})
}

// sweep is walk for after a command: it has no bound and stops at nothing,
// because what it does not reach stays where the person will run it. A
// directory the command closed is opened again to be looked at.
func (b *before) sweep(dir string, found func(path string)) error {
	var errs []error
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			errs = append(errs, err)
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil // gone since it was listed
		}
		if d.IsDir() && info.Mode().Perm()&0o500 != 0o500 && !b.had(path, info) {
			//nolint:gosec // every process of the command has ended
			if err := os.Chmod(path, info.Mode().Perm()|0o700); err != nil {
				errs = append(errs, err)
			}
		}
		if path == dir || !isProtected(path) {
			return nil
		}
		if b.had(path, info) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		found(path)
		return nil
	})
	return errors.Join(errs...)
}

// pinned mounts each path read-only, and every directory between it and dir
// onto itself: a mount point cannot be moved aside, edited elsewhere and
// replaced. Parents come first, since a later mount covers an earlier one.
func pinned(dir string, mounts []string) []string {
	kind := map[string]string{}
	for _, path := range mounts {
		for _, up := range above(path, dir) {
			if kind[up] == "" {
				kind[up] = "--bind"
			}
		}
		kind[path] = readOnly
	}
	// Nothing below a read-only directory is opened again.
	for path := range kind {
		for _, up := range above(path, dir) {
			if kind[up] == readOnly {
				kind[path] = readOnly
			}
		}
	}
	var argv []string
	// In order of name, a directory comes before what is in it.
	for _, path := range slices.Sorted(maps.Keys(kind)) {
		argv = append(argv, kind[path], path, path)
	}
	return argv
}

// confine is the argv that runs c under bubblewrap, its environment, and what
// to do once it has ended.
func (i *instance) confine(c isolate.Command) ([]string, []string, finish, error) {
	argv := []string{bwrap, "--die-with-parent", "--new-session", "--unshare-all", "--unshare-user", "--disable-userns", "--cap-drop", "ALL"}
	add := func(a ...string) { argv = append(argv, a...) }
	read := func(path string) {
		// Where /bin and the like are links into /usr, they stay links.
		if to, err := os.Readlink(path); err == nil {
			add("--symlink", to, path)
			return
		}
		add("--ro-bind-try", path, path)
	}
	for _, path := range systemRead {
		read(path)
	}
	add("--proc", "/proc", "--dev", "/dev", "--tmpfs", "/tmp")
	for _, path := range i.read {
		add(readOnly, path, path)
	}
	// What a readable path holds of the denied ones is covered.
	for _, path := range i.denied {
		info, err := os.Stat(path)
		if err != nil {
			continue
		}
		for _, open := range append(append([]string{}, systemRead...), i.read...) {
			if !within(path, open) {
				continue
			}
			if info.IsDir() {
				add("--tmpfs", path)
			} else {
				add("--ro-bind", "/dev/null", path)
			}
			break
		}
	}
	project := filepath.Join(i.root, "project")
	add(readOnly, project, project)
	for _, dir := range writableDirs {
		path := filepath.Join(i.root, dir)
		add("--bind", path, path)
	}

	was := &before{entries: map[inode]bool{}, links: map[string]string{}}
	inRepo := false // whether git finds a repository above a directory
	// Every directory is opened before anything in one is closed: a later
	// mount covers an earlier one, and one directory may be inside another.
	var opened []string
	for _, raw := range c.HostDirs {
		dir, err := i.hostDir(raw)
		if err != nil {
			return nil, nil, nil, err
		}
		_, paths := readable(dir)
		for _, path := range paths {
			add(readOnly, path, path)
			inRepo = true
		}
		add("--bind", dir, dir)
		opened = append(opened, dir)
	}
	for _, dir := range opened {
		mounts, err := was.add(dir)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("%w: host: %w", isolate.ErrUnsupported, err)
		}
		argv = append(argv, pinned(dir, mounts)...)
	}

	work := filepath.Join(i.root, "work", filepath.FromSlash(c.Dir))
	env := i.environment(c)
	if err := lookup(c.Argv[0], work, pathOf(env)); err != nil {
		return nil, nil, nil, err
	}
	// The directory is a mount of its own, where git would stop looking.
	const across = "GIT_DISCOVERY_ACROSS_FILESYSTEM"
	if _, set := c.Env[across]; inRepo && !set {
		env = append(env, across+"=1")
	}
	add("--chdir", work, "--")
	return append(argv, c.Argv...), env, was.refuse, nil
}

// maxRounds bounds how often refuse looks again. Each round sets aside at
// least one entry that a command made on the way to another.
const maxRounds = 100

// refuse sets aside what the command had no right to create, so that it runs
// nothing, and puts back the links it had no right to remove. It returns a
// line about each. Nothing is deleted.
func (b *before) refuse() ([]string, error) {
	var notes []string
	var errs []error
	for _, dir := range b.dirs {
		failed := map[string]bool{}
		for round := 0; ; round++ {
			if round == maxRounds {
				errs = append(errs, fmt.Errorf("a command left more in %s than could be set aside", dir))
				break
			}
			notes = append(notes, b.restore(dir)...)
			// What could be found is set aside even when not all could.
			found, err := b.strangers(dir)
			found = slices.DeleteFunc(found, func(path string) bool { return failed[path] })
			if len(found) == 0 {
				errs = append(errs, err)
				break
			}
			// Deepest first, so that each path still leads where it did.
			sort.Sort(sort.Reverse(sort.StringSlice(found)))
			for _, path := range found {
				to := path + refusedSuffix
				if _, err := os.Lstat(to); err == nil {
					to += "-" + isolate.NewID()
				}
				if err := setAside(path, to); err != nil {
					failed[path] = true
					errs = append(errs, fmt.Errorf("a command created %s, which cannot be renamed: %w", path, err))
					continue
				}
				notes = append(notes, fmt.Sprintf("a command may not create %s; it was renamed to %s", path, to))
			}
		}
	}
	return notes, errors.Join(errs...)
}

// setAside renames path, opening its directory when the command closed it.
func setAside(path, to string) error {
	err := os.Rename(path, to)
	if !errors.Is(err, fs.ErrPermission) {
		return err
	}
	parent := filepath.Dir(path)
	info, serr := os.Stat(parent)
	if serr != nil || os.Chmod(parent, info.Mode().Perm()|0o700) != nil {
		return err
	}
	return os.Rename(path, to)
}

// restore puts back each link that is gone from a directory still there. What
// it leads to is looked at afterwards, as for any other.
func (b *before) restore(dir string) []string {
	var notes []string
	for path, to := range b.links {
		if _, err := os.Lstat(path); !within(path, dir) || !errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if os.Symlink(to, path) == nil {
			notes = append(notes, fmt.Sprintf("a command may not remove %s; it was put back", path))
		}
	}
	sort.Strings(notes)
	return notes
}

// strangers are the entries in dir that were not there before and are now
// where something would run them: under a protected name or in a link's place,
// else on the way to a guarded place, else in one. A link on the way is set
// aside before what it leads to is judged, since that may be a directory of
// the person's own.
func (b *before) strangers(dir string) ([]string, error) {
	var found []string
	// What is inside a new one is new: a HEAD left in a renamed .git would
	// still make it a repository.
	swept := b.sweep(dir, func(path string) { found = append(found, path) })
	for path := range b.links {
		info, err := os.Lstat(path)
		if err == nil && within(path, dir) && !isProtected(path) && !b.had(path, info) {
			found = append(found, path)
		}
	}
	if len(found) > 0 {
		return found, swept
	}
	g, err := guard(dir, true)
	if err != nil {
		return nil, errors.Join(swept, err)
	}
	for _, paths := range [][]string{g.turns, g.whole} {
		seen := map[string]bool{}
		for _, path := range paths {
			info, err := os.Lstat(path)
			if err == nil && path != dir && !seen[path] && !b.had(path, info) {
				seen[path] = true
				found = append(found, path)
			}
		}
		if len(found) > 0 {
			return found, swept
		}
	}
	return nil, swept
}
