package host

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/urmzd/humagen-sdk/sandbox/isolate"
)

// sandboxExec is named by its path: a PATH lookup could find another.
const sandboxExec = "/usr/bin/sandbox-exec"

// systemRead are the paths every command may read. /dev is not one: it holds
// the person's other terminals, so its devices are named one by one in base.
var systemRead = []string{
	"/usr", "/bin", "/sbin", "/System", "/Library", "/opt",
	"/private/etc", "/private/var/db/dyld", "/private/var/db/timezone",
	"/private/var/db/xcode_select_link", "/private/var/select",
	"/Applications/Xcode.app",
}

// base is what every profile starts with. Another process's arguments and
// environment stay closed only with both of these: kernel values allowed by
// name, never all of them, and process-info denied before it is allowed for
// the sandbox's own processes.
const base = `(version 1)
(deny default)
(allow process-exec process-fork)
(deny process-info*)
(allow process-info* (target same-sandbox))
(allow signal (target same-sandbox))
(allow sysctl-read
  (sysctl-name-prefix "hw.")
  (sysctl-name "kern.argmax" "kern.bootargs" "kern.hostname" "kern.iossupportversion"
    "kern.maxfilesperproc" "kern.maxproc" "kern.ngroups" "kern.osproductversion" "kern.osrelease"
    "kern.ostype" "kern.osvariant_status" "kern.osversion" "kern.secure_kernel" "kern.usrstack64"
    "kern.version" "sysctl.proc_cputype" "sysctl.proc_native" "sysctl.proc_translated" "vm.loadavg"))
(allow mach-lookup (global-name "com.apple.system.opendirectoryd.libinfo"))
(allow file-read* (literal "/"))
(allow file-read-metadata (literal "/dev"))
(allow file-read* (literal "/dev/null") (literal "/dev/zero") (literal "/dev/random") (literal "/dev/urandom") (subpath "/dev/fd"))
(allow file-write* (literal "/dev/null") (subpath "/dev/fd"))
`

// protected are the names no command may write, anywhere it can write at
// all: what is written under them later runs as the person, unconfined. They
// cover every writable path, not only the host directories, because a tree
// built where they did not apply could be moved into place: a rename is
// judged by the names it moves, never by what is below them.
//
//   - git hooks, configuration that can name programs, the files that say
//     where a repository keeps them, and the state of a rebase or sequence,
//     whose todo list git executes;
//   - a .git entry itself, which if renamed or replaced escapes the rules
//     above it, and a file named HEAD outside one, which with a config beside
//     it makes a directory a repository;
//   - the files editors and coding agents run from a project.
//
// macOS matches the name the file system holds, so another spelling in
// another case is refused too.
var protected = []string{
	`/\.git/(.*/)?(hooks|rebase-merge|rebase-apply|sequencer)(/|$)`,
	`/\.git/(.*/)?config(\.worktree)?$`,
	`/\.git/(.*/)?commondir$`,
	`/\.git$`,
	`/\.(claude|codex|vscode|idea|husky)(/|$)`,
	`/\.mcp\.json$`,
}

// closed are the rules that hold for every command. Cloning is refused
// because it copies a whole tree under one rule check.
func closed() string {
	var b strings.Builder
	b.WriteString("(deny file-clone)\n")
	for _, re := range protected {
		fmt.Fprintf(&b, "(deny file-write* (regex #\"%s\"))\n", re)
	}
	b.WriteString(`(deny file-write* (require-all (regex #"/HEAD$") (require-not (regex #"/\.git/"))))` + "\n")
	// A submodule's or worktree's record moved aside could be edited there.
	b.WriteString(`(deny file-write-unlink (require-all (vnode-type DIRECTORY) (regex #"/\.git/(.*/)?(modules|worktrees)(/|$)")))` + "\n")
	return b.String()
}

// profile builds one command's rules. Paths reach sandbox-exec as
// parameters, never as text in the profile.
type profile struct {
	rules  strings.Builder
	params []string
	seen   map[string]bool
}

func (p *profile) param(path string) string {
	name := "P" + strconv.Itoa(len(p.params))
	p.params = append(p.params, "-D", name+"="+path)
	return `(param "` + name + `")`
}

// allow adds a rule, and the metadata of the path's ancestors, without which
// the path cannot be reached.
func (p *profile) allow(ops, filter, path string) {
	fmt.Fprintf(&p.rules, "(allow %s (%s %s))\n", ops, filter, p.param(path))
	for dir := filepath.Dir(path); dir != "/" && dir != "." && !p.seen[dir]; dir = filepath.Dir(dir) {
		p.seen[dir] = true
		fmt.Fprintf(&p.rules, "(allow file-read-metadata (literal %s))\n", p.param(dir))
	}
}

func (p *profile) deny(ops, filter, path string) {
	fmt.Fprintf(&p.rules, "(deny %s (%s %s))\n", ops, filter, p.param(path))
}

// confine is the argv that runs c under its profile, and its environment.
func (i *instance) confine(c isolate.Command) ([]string, []string, error) {
	p := &profile{seen: map[string]bool{}}
	p.rules.WriteString(base)
	// /etc, /tmp and /var are links into /private.
	p.rules.WriteString(`(allow file-read-metadata (literal "/etc") (literal "/tmp") (literal "/var") (literal "/private") (literal "/private/var") (literal "/private/var/db"))` + "\n")
	for _, path := range append(append([]string{}, systemRead...), i.read...) {
		p.allow("file-read*", "subpath", path)
	}
	p.allow("file-read*", "subpath", filepath.Join(i.root, "project"))
	for _, dir := range writableDirs {
		path := filepath.Join(i.root, dir)
		p.allow("file-read* file-write*", "subpath", path)
		p.deny("file-write-unlink", "literal", path)
	}
	for _, raw := range c.HostDirs {
		dir, err := i.hostDir(raw)
		if err != nil {
			return nil, nil, err
		}
		p.allow("file-read* file-write*", "subpath", dir)
		p.deny("file-write-unlink", "literal", dir)
		p.worktree(dir)
		p.hooksPath(dir)
	}
	p.rules.WriteString(closed())
	// Last, so that no rule above reopens one.
	for _, path := range i.denied {
		p.deny("file-read* file-write*", "subpath", path)
	}
	env := i.environment(c)
	if err := lookup(c.Argv[0], filepath.Join(i.root, "work", filepath.FromSlash(c.Dir)), pathOf(env)); err != nil {
		return nil, nil, err
	}
	argv := append([]string{sandboxExec}, p.params...)
	argv = append(argv, "-p", p.rules.String(), "--")
	return append(argv, c.Argv...), env, nil
}

func pathOf(env []string) string {
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "PATH="); ok {
			return v
		}
	}
	return ""
}

// hostDir resolves a host directory a command names, or refuses one that
// would open the home directory or a denied path.
func (i *instance) hostDir(raw string) (string, error) {
	dir, err := filepath.EvalSymlinks(raw)
	if err != nil {
		return "", fmt.Errorf("%w: host directory %q cannot be resolved", isolate.ErrInvalidCommand, raw)
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return "", fmt.Errorf("%w: host directory %q is not a directory", isolate.ErrInvalidCommand, raw)
	}
	// The caller names the directory itself. Following a link here would
	// let an earlier command swap one in and widen the next command's reach.
	if !strings.EqualFold(dir, filepath.Clean(raw)) {
		return "", fmt.Errorf("%w: host directory %q is reached through a link; name %q", isolate.ErrInvalidCommand, raw, dir)
	}
	home, err := homeDir()
	if err != nil {
		return "", fmt.Errorf("%w: host: %w", isolate.ErrStart, err)
	}
	if dir == "/" || within(home, dir) {
		return "", fmt.Errorf("%w: host directory %q holds the home directory", isolate.ErrInvalidCommand, raw)
	}
	for _, d := range append([]string{i.root}, i.denied...) {
		if within(dir, d) || within(d, dir) {
			return "", fmt.Errorf("%w: host directory %q overlaps %q, which is not for commands", isolate.ErrInvalidCommand, raw, d)
		}
	}
	return dir, nil
}

// within reports whether path is dir or below it. It ignores case, as the
// usual macOS file system does, which errs towards refusing.
func within(path, dir string) bool {
	path, dir = strings.ToLower(path), strings.ToLower(dir)
	return path == dir || strings.HasPrefix(path, strings.TrimSuffix(dir, "/")+"/")
}

// worktree lets git work in a linked worktree, whose repository is outside
// dir: it reads the repository and writes its objects, refs, logs and the
// worktree's own record, never its hooks or configuration. The repository
// must name dir back, so a .git file alone opens nothing.
func (p *profile) worktree(dir string) {
	dotgit := filepath.Join(dir, ".git")
	record, ok := gitPath(dotgit, "gitdir: ", dir)
	if !ok {
		return
	}
	common, ok := gitPath(filepath.Join(record, "commondir"), "", record)
	if !ok || filepath.Dir(record) != filepath.Join(common, "worktrees") {
		return
	}
	if back, ok := gitPath(filepath.Join(record, "gitdir"), "", record); !ok || !strings.EqualFold(back, dotgit) {
		return
	}
	p.allow("file-read*", "subpath", common)
	for _, sub := range []string{"objects", "refs", "logs"} {
		p.allow("file-write*", "subpath", filepath.Join(common, sub))
	}
	for _, file := range []string{"packed-refs", "packed-refs.lock"} {
		p.allow("file-write*", "literal", filepath.Join(common, file))
	}
	p.allow("file-write*", "subpath", record)
	for _, file := range []string{"commondir", "gitdir", "config.worktree"} {
		p.deny("file-write*", "literal", filepath.Join(record, file))
	}
}

// hooksPath refuses writes where the repository's configuration says its
// hooks are, when that is in the working tree. Git only reads configuration
// to answer this.
func (p *profile) hooksPath(dir string) {
	cmd := exec.Command("git", "-C", dir, "config", "--path", "--get", "core.hooksPath") //nolint:gosec // dir is the caller's own directory
	out, err := cmd.Output()
	path := strings.TrimRight(string(out), "\n")
	if err != nil || path == "" {
		return
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(dir, path)
	}
	if r, err := filepath.EvalSymlinks(path); err == nil {
		path = r
	}
	p.deny("file-write*", "subpath", path)
	// Nor may a directory above it be moved aside, edited and moved back.
	for up := filepath.Dir(path); up != dir && within(up, dir); up = filepath.Dir(up) {
		p.deny("file-write-unlink", "literal", up)
	}
}

// gitPath reads the path a git pointer file holds, relative to base.
func gitPath(file, prefix, base string) (string, bool) {
	if info, err := os.Lstat(file); err != nil || !info.Mode().IsRegular() || info.Size() > 4096 {
		return "", false
	}
	raw, err := os.ReadFile(file) //nolint:gosec // a repository file of a directory the caller named
	if err != nil {
		return "", false
	}
	path, ok := strings.CutPrefix(strings.TrimSpace(string(raw)), prefix)
	if !ok || path == "" {
		return "", false
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(base, path)
	}
	// The last element may be a file; resolve what exists.
	resolved, err := filepath.EvalSymlinks(path)
	return resolved, err == nil
}
