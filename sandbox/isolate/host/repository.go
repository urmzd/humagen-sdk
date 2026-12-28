package host

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/urmzd/humagen-sdk/sandbox/isolate"
)

// guarded are the places below a host directory that later run as the person,
// unconfined, and that no protected name covers.
type guarded struct {
	// whole are paths nothing is written in: a repository kept under another
	// name than .git, the hooks a configuration names, and what a link with a
	// protected name leads to.
	whole []string
	// turns are the names on the way to one that are links, or not there
	// yet. Another link in such a place would lead git elsewhere.
	turns []string
	// passed are directories a path to one enters and leaves again by "..".
	// Were another directory or a link in such a place, ".." would lead git
	// elsewhere. Only the name is guarded, not what is inside.
	passed []string
	// seen are the directories already looked in for links, and err what
	// stopped a look: without it nothing would protect what they lead to.
	seen map[string]bool
	err  error
}

// maxLinked bounds one look for links in a directory git runs from.
const maxLinked = 20_000

// links guards what every link below root leads to: git runs a linked hook,
// and reads a linked configuration, like any other.
func (g *guarded) links(dir, root string) {
	if g.seen == nil {
		g.seen = map[string]bool{}
	}
	if g.seen[root] {
		return
	}
	g.seen[root] = true
	entries := 0
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrPermission) {
			if d != nil && d.IsDir() && within(path, dir) {
				g.whole = append(g.whole, path)
			}
			return nil
		}
		if err != nil {
			return err
		}
		if entries++; entries > maxLinked {
			return fmt.Errorf("%s holds more than %d entries", root, maxLinked)
		}
		if d.IsDir() && path != root && (d.Name() == "objects" || d.Name() == "logs" || d.Name() == "lfs") {
			return filepath.SkipDir // contents, which git does not run
		}
		if d.Type()&fs.ModeSymlink != 0 {
			g.add(dir, "/", path)
		}
		return nil
	})
	g.err = errors.Join(g.err, err)
}

// guard finds what git would run from in the repositories in dir, and in
// those dir is in, and what protected links in dir lead to. It fails when git
// cannot say where a repository's hooks are, since nothing would then protect
// them.
//
// It looks below every directory but node_modules, which package managers
// fill without repositories.
func guard(dir string) (guarded, error) {
	g := guarded{}
	_, err := os.Lstat(filepath.Join(dir, ".git"))
	tree := err == nil // whether dir is in a working tree below up
	for at := dir; at != filepath.Dir(at); at = filepath.Dir(at) {
		up := filepath.Dir(at)
		// A working tree may be kept in a bare repository's directory, and
		// is then no part of it.
		if isRepository(up) && (!tree || strings.EqualFold(filepath.Base(at), "hooks")) {
			g.whole = append(g.whole, dir)
		}
		if _, err := os.Lstat(filepath.Join(up, ".git")); err == nil {
			tree = true
			if err := g.checkout(dir, up); err != nil {
				return guarded{}, err
			}
		}
	}
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		// What the person cannot list, or has just removed, no command writes.
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		// A command could open again what one before it closed, with all
		// that is below unseen.
		if errors.Is(err, fs.ErrPermission) {
			if d != nil && d.IsDir() {
				g.whole = append(g.whole, path)
			}
			return nil
		}
		if err != nil {
			return err
		}
		if d.Type()&fs.ModeSymlink != 0 && isProtected(path) {
			g.add(dir, "/", path)
		}
		switch {
		case strings.EqualFold(d.Name(), ".git"):
			if err := g.checkout(dir, filepath.Dir(path)); err != nil {
				return err
			}
			if d.IsDir() {
				return filepath.SkipDir
			}
		case strings.EqualFold(d.Name(), "HEAD") && !d.IsDir() && isRepository(filepath.Dir(path)):
			repo := filepath.Dir(path)
			g.add(dir, "/", repo)
			if err := g.hooks(dir, repo); err != nil {
				return err
			}
			return filepath.SkipDir // the rest of the repository
		case d.IsDir() && d.Name() == "node_modules":
			return filepath.SkipDir
		}
		return nil
	})
	if err = errors.Join(err, g.err); err != nil {
		return guarded{}, fmt.Errorf("%w: host: %w", isolate.ErrUnsupported, err)
	}
	return g, nil
}

// isRepository reports whether git takes dir for a repository.
func isRepository(dir string) bool {
	if _, err := os.Stat(filepath.Join(dir, "HEAD")); err != nil {
		return false
	}
	if _, err := os.Stat(filepath.Join(dir, "commondir")); err == nil {
		return true
	}
	for _, name := range []string{"objects", "refs"} {
		if info, err := os.Stat(filepath.Join(dir, name)); err != nil || !info.IsDir() {
			return false
		}
	}
	return true
}

// checkout adds the repository of the working tree at top, and its hooks.
func (g *guarded) checkout(dir, top string) error {
	dotgit := filepath.Join(top, ".git")
	g.add(dir, "/", dotgit)
	if info, err := os.Stat(dotgit); err == nil && info.IsDir() {
		end, _, _ := follow("/", dotgit)
		g.links(dir, end)
	}
	if named, ok := pointer(dotgit, "gitdir: "); ok {
		g.add(dir, top, named)
		record, err := filepath.EvalSymlinks(from(top, named))
		if err != nil {
			return nil // it leads nowhere, so git runs nothing here
		}
		g.links(dir, record)
		if named, ok := pointer(filepath.Join(record, "commondir"), ""); ok {
			g.add(dir, record, named)
			if common, err := filepath.EvalSymlinks(from(record, named)); err == nil {
				g.links(dir, common)
			}
		}
	}
	return g.hooks(dir, top)
}

// hooks adds the hooks the configuration read in top names, if any.
func (g *guarded) hooks(dir, top string) error {
	path, err := configuredHooks(top)
	if err != nil || path == "" {
		return err
	}
	switch end, _, _ := follow(top, path); {
	case within(dir, end):
		g.whole = append(g.whole, dir) // dir is in the hooks
	case !within(end, dir):
		g.links(dir, end) // hooks elsewhere may link into dir
	}
	g.add(dir, top, path)
	return nil
}

// add guards path, read from base, where it is in dir. What a protected name
// covers already stays with that name's rule.
func (g *guarded) add(dir, base, path string) {
	end, turns, passed := follow(base, path)
	if within(end, dir) && !isProtected(end) {
		g.whole = append(g.whole, end)
	}
	// What is guarded in dir may link further. One that is all of dir is
	// guarded whole already.
	if info, err := os.Stat(end); err == nil && info.IsDir() && within(end, dir) && !within(dir, end) {
		g.links(dir, end)
	}
	for _, turn := range turns {
		if within(turn, dir) && !isProtected(turn) {
			g.turns = append(g.turns, turn)
		}
	}
	for _, at := range passed {
		if within(at, dir) && !within(dir, at) && !isProtected(at) {
			g.passed = append(g.passed, at)
		}
	}
}

// above are the directories between path and dir. None may be moved aside,
// edited where no rule names it, and moved back.
func above(path, dir string) []string {
	var out []string
	for up := filepath.Dir(path); up != dir && within(up, dir); up = filepath.Dir(up) {
		out = append(out, up)
	}
	return out
}

// configuredHooks is where the configuration of the repository at top says
// its hooks are, as written and so relative to top, or empty. Git only reads
// configuration to answer this.
func configuredHooks(top string) (string, error) {
	cmd := exec.Command("git", "-C", top, "config", "--path", "--get", "core.hooksPath") //nolint:gosec // top is in the caller's own directory, or holds it
	// Some would name another repository, and a trace would look like an error.
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if name != "GIT_DIR" && name != "GIT_WORK_TREE" && name != "GIT_COMMON_DIR" && !strings.HasPrefix(name, "GIT_TRACE") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	out, err := cmd.Output()
	// Git says "not set" with this code and no message. The git macOS has
	// before its developer tools are installed uses the code with one.
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 && len(exit.Stderr) == 0 {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("%w: host: git cannot say where the hooks of %s are: %w", isolate.ErrUnsupported, top, err)
	}
	return strings.TrimRight(string(out), "\n"), nil
}

// from is path as read in base. It is not cleaned: ".." goes up from where the
// names before it lead, so taking it out of the text would name another path
// than the system's.
func from(base, path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	return base + "/" + path
}

// maxLinks is how many links follow takes before it stops, as a system does.
const maxLinks = 40

// follow is where path leads when read from base, and what on the way decides
// that: turns are the names that are links or not there yet, and passed the
// directories it enters and leaves again by "..". The directory a path or a
// link is read from is not one of those: moved, it takes both along.
func follow(base, path string) (end string, turns, passed []string) {
	split := func(p string) []string { return strings.Split(p, "/") } // not cleaned, as in from
	at, rest := "/", split(path)
	if !filepath.IsAbs(path) && base != "/" {
		at, turns, _ = follow("/", base)
	}
	start := at // where the text now followed is read from
	for links := 0; len(rest) > 0; {
		name := rest[0]
		rest = rest[1:]
		if name == "" || name == "." {
			continue
		}
		if name == ".." {
			if !within(start, at) {
				passed = append(passed, at)
			}
			at = filepath.Dir(at)
			continue
		}
		next := filepath.Join(at, name)
		info, err := os.Lstat(next)
		if err == nil && info.Mode()&fs.ModeSymlink != 0 && links < maxLinks {
			if to, err := os.Readlink(next); err == nil {
				links++
				turns = append(turns, next)
				if filepath.IsAbs(to) {
					at = "/"
				}
				start = at
				rest = append(split(to), rest...)
				continue
			}
		}
		if err != nil {
			turns = append(turns, next)
		}
		at = next
	}
	return at, turns, passed
}

// readable are the paths outside dir that git needs to read the repository
// dir is in: all of a linked worktree's, or of the working tree dir is below.
// top is that working tree, whose files beside dir are not among them.
func readable(dir string) (top string, paths []string) {
	home, err := homeDir()
	if err != nil {
		return "", nil
	}
	top = dir
	for {
		if _, err := os.Lstat(filepath.Join(top, ".git")); err == nil {
			break
		}
		if top == filepath.Dir(top) {
			return "", nil
		}
		top = filepath.Dir(top)
	}
	// A repository of the home directory is not the session's to read.
	if within(home, top) {
		return "", nil
	}
	dotgit := filepath.Join(top, ".git")
	var out []string
	switch info, err := os.Lstat(dotgit); {
	case err != nil:
		return "", nil
	case info.IsDir():
		out = append(out, dotgit)
	default:
		repo := linkedRepository(top)
		if record, ok := gitPath(dotgit, "gitdir: ", top); repo == "" && ok && within(record, top) {
			repo = record
		}
		if repo == "" {
			return "", nil
		}
		out = append(out, dotgit, repo)
	}
	// Without these, git would call an ignored file new.
	for up := dir; up != top; {
		up = filepath.Dir(up)
		for _, name := range []string{".gitignore", ".gitattributes"} {
			if info, err := os.Lstat(filepath.Join(up, name)); err == nil && info.Mode().IsRegular() {
				out = append(out, filepath.Join(up, name))
			}
		}
	}
	outside := out[:0]
	for _, path := range out {
		if !within(path, dir) {
			outside = append(outside, path)
		}
	}
	return top, outside
}

// linkedRepository is the repository of the linked worktree at top, or empty.
// The repository must name top back, so a .git file alone opens nothing.
func linkedRepository(top string) string {
	dotgit := filepath.Join(top, ".git")
	record, ok := gitPath(dotgit, "gitdir: ", top)
	if !ok {
		return ""
	}
	common, ok := gitPath(filepath.Join(record, "commondir"), "", record)
	if !ok || filepath.Dir(record) != filepath.Join(common, "worktrees") {
		return ""
	}
	if back, ok := gitPath(filepath.Join(record, "gitdir"), "", record); !ok || !strings.EqualFold(back, dotgit) {
		return ""
	}
	return common
}

// gitPath is where the path a git pointer file holds leads, if anywhere.
func gitPath(file, prefix, base string) (string, bool) {
	path, ok := pointer(file, prefix)
	if !ok {
		return "", false
	}
	resolved, err := filepath.EvalSymlinks(from(base, path))
	return resolved, err == nil
}

// pointer reads the path a git pointer file holds, as written.
func pointer(file, prefix string) (string, bool) {
	if info, err := os.Lstat(file); err != nil || !info.Mode().IsRegular() || info.Size() > 4096 {
		return "", false
	}
	raw, err := os.ReadFile(file) //nolint:gosec // a repository file of a directory the caller named
	if err != nil {
		return "", false
	}
	path, ok := strings.CutPrefix(strings.TrimSpace(string(raw)), prefix)
	return path, ok && path != ""
}
