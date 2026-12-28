package host

import (
	"fmt"
	"os"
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
// all: what is written under them later runs as the person, unconfined.
//
// A rule judges the names an operation gives, never what lies below a moved
// directory. So each name here is one that nothing a command writes can
// contain, so that there is never such a tree to move:
//
//   - .git, whole. Too much in it runs something (hooks, configuration, a
//     rebase's todo list, a submodule's record) to open it in part;
//   - a file named HEAD, without which no directory is a repository, so that
//     none can be assembled elsewhere;
//   - the files editors and coding agents run from a project.
//
// Another spelling in another case is refused too.
//
// A repository under another name than .git, and hooks kept in the working
// tree, are found before each command instead (guard).
var protected = []string{
	`/\.git(/|$)`,
	`/HEAD$`,
	`/\.(claude|codex|cursor|gemini|vscode|zed|idea|husky)(/|$)`,
	`/\.mcp\.json$`,
}

// closed are the rules that hold for every command. Cloning is refused
// because it copies a whole tree under one rule check.
func closed() string {
	var b strings.Builder
	b.WriteString("(deny file-clone)\n")
	for _, re := range protected {
		// A rule sees a new name as the command spells it, and the usual
		// macOS file system then finds it under any spelling.
		fmt.Fprintf(&b, "(deny file-write* (regex #\"%s\"))\n", anyCase(re))
	}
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

// guard refuses writes to what g names, and moving a directory on the way to
// one.
func (p *profile) guard(dir string, g guarded) {
	kept := map[string]bool{}
	keep := func(paths ...string) {
		for _, up := range paths {
			if !kept[up] {
				kept[up] = true
				p.deny("file-write-unlink", "literal", up)
			}
		}
	}
	for _, path := range g.whole {
		p.deny("file-write*", "subpath", path)
		keep(above(path, dir)...)
	}
	for _, path := range g.turns {
		p.deny("file-write*", "literal", path)
		keep(above(path, dir)...)
	}
	for _, path := range g.passed {
		keep(append(above(path, dir), path)...)
	}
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
	// Every allow comes before every refusal: the last rule that matches
	// wins, and one directory may be inside another.
	var dirs []string
	for _, raw := range c.HostDirs {
		dir, err := i.hostDir(raw)
		if err != nil {
			return nil, nil, err
		}
		dirs = append(dirs, dir)
		p.allow("file-read* file-write*", "subpath", dir)
		top, paths := readable(dir)
		for _, path := range paths {
			p.allow("file-read*", "subpath", path)
		}
		if top != "" && top != dir {
			// Git enters it, and opens it to learn its path.
			p.allow("file-read*", "literal", top)
		}
	}
	for _, dir := range dirs {
		p.deny("file-write-unlink", "literal", dir)
		g, err := guard(dir)
		if err != nil {
			return nil, nil, err
		}
		p.guard(dir, g)
	}
	p.rules.WriteString(closed())
	if i.loopback {
		// "localhost" is any address of this machine, so a command may
		// listen on all of them; it connects only to this machine.
		p.rules.WriteString(`(allow network-bind network-inbound (local ip "localhost:*"))` + "\n")
		p.rules.WriteString(`(allow network-outbound (remote ip "localhost:*"))` + "\n")
	}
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
