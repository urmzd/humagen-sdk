package host

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"syscall"

	"github.com/urmzd/humagen-sdk/sandbox/isolate"
)

// bwrap is named by its path: a PATH lookup could find another.
const bwrap = "/usr/bin/bwrap"

// maxEntries bounds the walk of a host directory, before and after each
// command. A larger one is refused rather than left partly looked at.
const maxEntries = 500_000

func available() error {
	if _, err := os.Stat(bwrap); err != nil {
		return fmt.Errorf("%w: host: %s is missing; install bubblewrap", isolate.ErrUnsupported, bwrap)
	}
	return nil
}

// systemRead are the paths every command may read.
var systemRead = []string{"/usr", "/bin", "/sbin", "/lib", "/lib32", "/lib64", "/opt", "/etc"}

var protectedNames = func() []*regexp.Regexp {
	out := make([]*regexp.Regexp, len(protected))
	for i, re := range protected {
		out[i] = regexp.MustCompile(re)
	}
	return out
}()

// guarded is one host directory's protected entries.
type guarded struct{ dir, hooks string }

func (g guarded) protects(path string) bool {
	if g.hooks != "" && within(path, g.hooks) {
		return true
	}
	for _, re := range protectedNames {
		if re.MatchString(path) {
			return true
		}
	}
	return false
}

// inode names an entry whatever it is called.
type inode struct{ dev, ino uint64 }

func inodeOf(info fs.FileInfo) inode {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return inode{}
	}
	return inode{uint64(st.Dev), st.Ino} //nolint:unconvert // Dev's type differs by architecture
}

// walk calls found for each protected entry under g.dir, without entering one
// it says to skip.
func (g guarded) walk(found func(path string, info fs.FileInfo) (skip bool)) error {
	seen := 0
	return filepath.WalkDir(g.dir, func(path string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return err
		}
		if seen++; seen > maxEntries {
			return fmt.Errorf("%s holds more than %d entries", g.dir, maxEntries)
		}
		if path == g.dir || !g.protects(path) {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if found(path, info) && d.IsDir() {
			return filepath.SkipDir
		}
		return nil
	})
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
		add("--ro-bind", path, path)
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
	add("--ro-bind", project, project)
	for _, dir := range writableDirs {
		path := filepath.Join(i.root, dir)
		add("--bind", path, path)
	}

	var dirs []guarded
	known := map[inode]bool{}
	for _, raw := range c.HostDirs {
		dir, err := i.hostDir(raw)
		if err != nil {
			return nil, nil, nil, err
		}
		if common := linkedRepository(dir); common != "" {
			add("--ro-bind", common, common)
		}
		add("--bind", dir, dir)
		g := guarded{dir: dir, hooks: configuredHooks(dir)}
		err = g.walk(func(path string, info fs.FileInfo) bool {
			known[inodeOf(info)] = true
			// A link cannot be a mount point; what it leads to can.
			target := path
			if info.Mode()&fs.ModeSymlink != 0 {
				target = resolved(path)
				if !within(target, dir) {
					return true
				}
			}
			add("--ro-bind-try", target, target)
			return true
		})
		if err != nil {
			return nil, nil, nil, fmt.Errorf("%w: host: %w", isolate.ErrUnsupported, err)
		}
		dirs = append(dirs, g)
	}

	work := filepath.Join(i.root, "work", filepath.FromSlash(c.Dir))
	env := i.environment(c)
	if err := lookup(c.Argv[0], work, pathOf(env)); err != nil {
		return nil, nil, nil, err
	}
	add("--chdir", work, "--")
	return append(argv, c.Argv...), env, func() ([]string, error) { return refuse(dirs, known) }, nil
}

// refuse renames every protected entry that was not there before the command,
// so that it runs nothing. Nothing is removed.
func refuse(dirs []guarded, known map[inode]bool) ([]string, error) {
	var created []string
	for _, g := range dirs {
		var found []string
		err := g.walk(func(path string, info fs.FileInfo) bool {
			if known[inodeOf(info)] {
				return true
			}
			found = append(found, path)
			// What is inside a new one is new: a HEAD left in a renamed
			// .git would still make it a repository.
			return false
		})
		if err != nil {
			return nil, err
		}
		// Deepest first, so that each path still leads where it did.
		sort.Sort(sort.Reverse(sort.StringSlice(found)))
		for _, path := range found {
			to := path + refusedSuffix
			if _, err := os.Lstat(to); err == nil {
				to += "-" + isolate.NewID()
			}
			if err := os.Rename(path, to); err != nil {
				return nil, fmt.Errorf("a command created %s, which cannot be renamed: %w", path, err)
			}
			created = append(created, path)
		}
	}
	return created, nil
}
