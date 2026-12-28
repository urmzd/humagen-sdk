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
	"strconv"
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

// maxPath bounds the paths looked at, in bytes. The system takes none longer
// than 4,095: this leaves room for one more name and for refusedSuffix. No
// command starts where there is a longer one, so any found after a command is
// its own.
const maxPath = 3500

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
	// turns and whole are what guard found, there or not. They hold after
	// the command whatever a second look finds.
	turns, whole []string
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
// read-only, and the directories to hold in place.
func (b *before) add(dir string) (mounts, held []string, err error) {
	// What is moved up here must then be short enough to look at.
	if len(dir) > maxPath/2 {
		return nil, nil, fmt.Errorf("the path of %s is too long", dir)
	}
	b.dirs = append(b.dirs, dir)
	note := func(path string, info fs.FileInfo) error {
		mount, err := b.note(path, info)
		if mount {
			mounts = append(mounts, path)
		}
		return err
	}
	err = walk(dir, func(path string, info fs.FileInfo) (bool, error) { return true, note(path, info) })
	if err != nil {
		return nil, nil, err
	}
	g, err := guard(dir, true)
	if err != nil {
		return nil, nil, err
	}
	b.turns, b.whole = append(b.turns, g.turns...), append(b.whole, g.whole...)
	for _, path := range slices.Concat(g.turns, g.whole) {
		if info, err := os.Lstat(path); err == nil {
			if err := note(path, info); err != nil {
				return nil, nil, err
			}
		}
	}
	for _, path := range g.passed {
		if _, err := os.Lstat(path); err == nil {
			held = append(held, path)
		}
	}
	return mounts, held, nil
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
		if len(path) > maxPath {
			return fmt.Errorf("%s holds a path of more than %d bytes", dir, maxPath)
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
// directory the command closed is opened again to be looked at, and one whose
// path is too long is moved up first. It returns where to, if anywhere.
func (b *before) sweep(dir string, found func(path string)) (string, error) {
	var errs []error
	up, moved := "", 0
	for todo := []string{dir}; len(todo) > 0; todo = todo[1:] {
		deep, err := b.look(todo[0], found)
		errs = append(errs, err)
		for _, path := range deep {
			if up == "" {
				up = filepath.Join(dir, "too-deep"+refusedSuffix+"-"+isolate.NewID())
				errs = append(errs, opening(func() error { return os.Mkdir(up, 0o700) }, dir))
			}
			to := filepath.Join(up, strconv.Itoa(moved))
			// A directory that goes to another has its ".." written.
			if err := opening(func() error { return os.Rename(path, to) }, filepath.Dir(path), path); err != nil {
				errs = append(errs, fmt.Errorf("a command made a path too long to look at, which cannot be moved: %w", err))
				continue
			}
			moved++
			todo = append(todo, to)
		}
	}
	return up, errors.Join(errs...)
}

// look calls found for each new entry under dir with a protected name, and
// returns what it did not enter because its path is too long.
func (b *before) look(dir string, found func(path string)) (deep []string, err error) {
	var errs []error
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			errs = append(errs, err)
			return nil
		}
		if len(path) > maxPath && path != dir {
			if d.IsDir() {
				deep = append(deep, path)
				return filepath.SkipDir
			}
			if isProtected(path) {
				deep = append(deep, path)
			}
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
	return deep, errors.Join(errs...)
}

// pinned mounts each path read-only, and every directory between it and dir
// onto itself, as it does those in held: a mount point cannot be moved aside,
// edited elsewhere and replaced. Parents come first, since a later mount
// covers an earlier one.
func pinned(dir string, mounts, held []string) []string {
	kind := map[string]string{}
	hold := func(paths ...string) {
		for _, path := range paths {
			if kind[path] == "" {
				kind[path] = "--bind"
			}
		}
	}
	for _, path := range mounts {
		hold(above(path, dir)...)
		kind[path] = readOnly
	}
	for _, path := range held {
		hold(append(above(path, dir), path)...)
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
		mounts, held, err := was.add(dir)
		if err != nil {
			return nil, nil, nil, fmt.Errorf("%w: host: %w", isolate.ErrUnsupported, err)
		}
		argv = append(argv, pinned(dir, mounts, held)...)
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
			found, moved, err := b.strangers(dir)
			if moved != "" {
				notes = append(notes, fmt.Sprintf("a command made a path too long to look at in %s; what lies below it was moved to %s", dir, moved))
			}
			found = slices.DeleteFunc(found, func(path string) bool { return failed[path] })
			if len(found) == 0 {
				errs = append(errs, err)
				break
			}
			// Deepest first, so that each path still leads where it did.
			sort.Sort(sort.Reverse(sort.StringSlice(found)))
			for _, path := range found {
				to := aside(path)
				if err := opening(func() error { return os.Rename(path, to) }, filepath.Dir(path)); err != nil {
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

// maxName is the longest name a file system takes, in bytes.
const maxName = 255

// aside is a free name beside path that nothing runs.
func aside(path string) string {
	dir, name := filepath.Split(path)
	to := path + refusedSuffix
	if _, err := os.Lstat(to); err == nil || len(name)+len(refusedSuffix) > maxName {
		end := refusedSuffix + "-" + isolate.NewID()
		to = filepath.Join(dir, name[:min(len(name), maxName-len(end))]+end)
	}
	return to
}

// opening does what do does, and again once the directories among paths are
// open to the person, when the command closed one.
func opening(do func() error, paths ...string) error {
	err := do()
	if !errors.Is(err, fs.ErrPermission) {
		return err
	}
	for _, path := range paths {
		info, serr := os.Lstat(path)
		if serr != nil || info.IsDir() && os.Chmod(path, info.Mode().Perm()|0o700) != nil {
			return err
		}
	}
	return do()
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
// the person's own. It also returns where sweep moved anything to.
func (b *before) strangers(dir string) (found []string, moved string, err error) {
	// What is inside a new one is new: a HEAD left in a renamed .git would
	// still make it a repository.
	moved, swept := b.sweep(dir, func(path string) { found = append(found, path) })
	for path := range b.links {
		info, err := os.Lstat(path)
		if err == nil && within(path, dir) && !isProtected(path) && !b.had(path, info) {
			found = append(found, path)
		}
	}
	if len(found) > 0 {
		return found, moved, swept
	}
	// An error is no reason to leave what was found, here or before.
	g, err := guard(dir, true)
	err = errors.Join(swept, err)
	for _, paths := range [][]string{slices.Concat(g.turns, b.turns), slices.Concat(g.whole, b.whole)} {
		seen := map[string]bool{}
		for _, path := range paths {
			info, err := os.Lstat(path)
			if err == nil && path != dir && within(path, dir) && !seen[path] && !b.had(path, info) {
				seen[path] = true
				found = append(found, path)
			}
		}
		if len(found) > 0 {
			return found, moved, err
		}
	}
	return nil, moved, err
}
