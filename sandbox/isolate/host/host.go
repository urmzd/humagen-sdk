// Package host is an isolate.Driver that runs commands as processes of this
// machine inside an operating system sandbox: Seatbelt on macOS and
// bubblewrap (bwrap) on Linux. Start fails with isolate.ErrUnsupported
// anywhere else.
//
// A command may write its instance's work, person, temporary and socket
// directories and the host directories the command names
// (isolate.Command.HostDirs). It may read those, the project directory,
// system and toolchain paths and Driver.Read. It has no network unless
// Driver.Loopback opens this machine's own, and it sees no process outside
// its own sandbox. Everything else is refused.
//
// It can read the repository a host directory is in, history included, and
// write nothing git runs from: .git, a file named HEAD, a repository kept
// under another name, and the hooks core.hooksPath names, in the host
// directory's repository and in those below it. Nor may it write the files
// editors and coding agents run from a project, what a link by such a name
// leads to, or clone files. So git add, commit, checkout, init and clone are
// refused: a host that wants them asks a person to run them outside. A command
// does not start where git cannot say which hooks a repository runs.
//
// What stays the person's to read before they run it: a build script, a
// Makefile, and anything else in the directory that a repository's
// configuration names, such as an included file or a filter.
//
// What it cannot do, and so refuses (isolate.ErrUnsupported): a connectors
// compartment, a user of the spec's choosing, a proxy, and detached commands,
// because a later command's sandbox cannot signal them. macOS gives no CPU,
// memory, process or disk limit per instance, so Start also refuses until the
// caller sets Driver.AllowUnenforcedLimits. Timeouts still apply, and every
// process left in a command's process group is killed when it ends. A process
// that starts a session of its own survives, still confined.
//
// Linux differs in one way that matters. Its sandbox can make what exists
// read-only but cannot refuse a name, so a command can create a .git, HEAD or
// editor setting where there was none. The driver renames what it created
// once the command's processes have all ended, puts back a link the command
// removed from such a place, and fails the command. Until then the new entry
// is there, and it stays if this program dies first. So that no command takes
// another's files for the person's own, this program's commands in the same
// directory, or in one inside the other, take turns. A directory on the
// way to a protected path is a mount of its own: it cannot be moved, and a rename
// between it and another directory fails with EXDEV, where mv copies instead.
// A command there has a loopback of its own, so Loopback opens nothing more.
//
// Orthogonality boundary: this package turns paths into a sandbox profile and
// runs commands under it. It decides nothing about who may ask.
package host

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/urmzd/humagen-sdk/sandbox/internal/procgroup"
	"github.com/urmzd/humagen-sdk/sandbox/isolate"
	"github.com/urmzd/humagen-sdk/sandbox/workspace"
)

// killGrace is how long a timed-out command's processes have between
// SIGTERM and SIGKILL.
const killGrace = time.Second

// finish undoes what a command had no right to do, once every process of it
// has ended, and returns a line about each such thing. It is nil where the
// sandbox itself refuses them.
type finish func() ([]string, error)

// defaultPath is the PATH of a command that names none.
const defaultPath = "/usr/bin:/bin:/usr/sbin:/sbin"

// Driver starts confined instances. The zero value refuses every Start: see
// AllowUnenforcedLimits.
type Driver struct {
	// Dir is where instance directories are created; empty means the
	// system temporary directory.
	Dir string
	// Read are further host paths commands may read, such as a toolchain
	// kept in the home directory.
	Read []string
	// Deny are host paths no command may read or write, whatever else
	// allows them: the calling program's own configuration and secrets. The
	// usual credential directories of the home directory are always denied.
	Deny []string
	// Loopback lets commands listen and connect on this machine's loopback
	// addresses, so a test can reach the server it starts. It is off unless
	// set, because every other service on the loopback is then reachable
	// too, including a proxy to the internet if one listens there, and a
	// command that listens on every address is reachable from the network.
	// Set it only where the caller's own loopback services ask who calls.
	Loopback bool
	// AllowUnenforcedLimits accepts that Spec.Resources is not enforced.
	AllowUnenforcedLimits bool
}

var _ isolate.Driver = Driver{}

// Start implements isolate.Driver.
func (d Driver) Start(ctx context.Context, spec isolate.Spec) (isolate.Instance, error) {
	if err := spec.Validate(); err != nil {
		return nil, err
	}
	switch {
	case !d.AllowUnenforcedLimits:
		return nil, fmt.Errorf("%w: host: CPU, memory, process and disk limits cannot be enforced; set AllowUnenforcedLimits", isolate.ErrUnsupported)
	case spec.User != "":
		return nil, fmt.Errorf("%w: host: commands run as this program's user", isolate.ErrUnsupported)
	case spec.Network.Proxy != "":
		return nil, fmt.Errorf("%w: host: there is no network, so no proxy", isolate.ErrUnsupported)
	case spec.Connectors != nil:
		return nil, fmt.Errorf("%w: host: no connectors compartment", isolate.ErrUnsupported)
	}
	if err := available(); err != nil {
		return nil, err
	}
	denied, err := d.denied()
	if err != nil {
		return nil, fmt.Errorf("%w: host: %w", isolate.ErrStart, err)
	}
	id := isolate.NewID()
	made, err := os.MkdirTemp(d.Dir, "sandbox-"+id+"-")
	if err != nil {
		return nil, fmt.Errorf("%w: host: %w", isolate.ErrStart, err)
	}
	inst := &instance{id: id, root: made, denied: denied, loopback: d.Loopback, done: make(chan struct{})}
	if err := inst.layout(d.Read); err != nil {
		_ = inst.Close(ctx)
		return nil, fmt.Errorf("%w: host: %w", isolate.ErrStart, err)
	}
	// Prove the sandbox applies before anyone relies on it: it does not,
	// for one, inside another sandbox.
	st, err := inst.Exec(ctx, isolate.Command{Argv: []string{"/usr/bin/true"}, Timeout: 30 * time.Second}, isolate.Stdio{})
	if err != nil || st.Code != 0 {
		_ = inst.Close(ctx)
		return nil, fmt.Errorf("%w: host: the sandbox cannot be applied: exit %d: %v", isolate.ErrStart, st.Code, err)
	}
	return inst, nil
}

// secretDirs are the home directory's usual credential places.
var secretDirs = []string{
	".ssh", ".gnupg", ".aws", ".azure", ".kube", ".docker", ".netrc", ".npmrc",
	".config/gcloud", ".config/gh", ".config/op", ".config/humagen", ".config/anthropic",
	".claude", ".codex", "Library/Keychains",
	".git-credentials", ".config/git/credentials", ".cargo/credentials", ".cargo/credentials.toml", ".pypirc",
}

// denied are the paths no command reaches, with links resolved.
func (d Driver) denied() ([]string, error) {
	home, err := homeDir()
	if err != nil {
		return nil, err
	}
	paths := []string{"/Library/Keychains"}
	for _, p := range secretDirs {
		paths = append(paths, filepath.Join(home, p))
	}
	for _, p := range d.Deny {
		if !filepath.IsAbs(p) {
			return nil, fmt.Errorf("deny path %q is not absolute", p)
		}
		paths = append(paths, p)
	}
	for i, p := range paths {
		// The path as written is denied too: a link may be made later.
		if r, err := filepath.EvalSymlinks(p); err == nil && r != p {
			paths = append(paths, r)
		}
		paths[i] = filepath.Clean(p)
	}
	return paths, nil
}

func homeDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(home)
}

type instance struct {
	id       string
	root     string
	denied   []string
	loopback bool
	read     []string
	files    *workspace.Local
	project  *workspace.Local
	me       *workspace.Local

	mu      sync.Mutex
	closed  bool
	running sync.WaitGroup
	done    chan struct{} // closed by Close: cancels running commands

	closeMu sync.Mutex
	cleaned bool
}

// writableDirs are the instance's own directories a command may write.
var writableDirs = []string{"work", "me", "tmp", "home", "run"}

func (i *instance) layout(read []string) error {
	root, err := filepath.EvalSymlinks(i.root)
	if err != nil {
		return err
	}
	i.root = root
	for _, dir := range append([]string{"project", filepath.Join("run", "sandbox")}, writableDirs...) {
		if err := os.MkdirAll(filepath.Join(i.root, dir), 0o700); err != nil {
			return err
		}
	}
	for dir, ws := range map[string]**workspace.Local{"work": &i.files, "project": &i.project, "me": &i.me} {
		l, err := workspace.NewLocal(filepath.Join(i.root, dir))
		if err != nil {
			return err
		}
		*ws = l
	}
	for _, p := range read {
		r, err := filepath.EvalSymlinks(p)
		if err != nil || !filepath.IsAbs(r) {
			return fmt.Errorf("read path %q: not an existing absolute path", p)
		}
		i.read = append(i.read, r)
	}
	return nil
}

func (i *instance) ID() string                   { return i.id }
func (i *instance) Files() workspace.Workspace   { return i.files }
func (i *instance) Project() workspace.Workspace { return i.project }
func (i *instance) Me() workspace.Workspace      { return i.me }

// Exec implements isolate.Instance.
func (i *instance) Exec(ctx context.Context, c isolate.Command, stdio isolate.Stdio) (isolate.ExitStatus, error) {
	if err := c.Validate(); err != nil {
		return isolate.ExitStatus{}, err
	}
	if c.In == isolate.Connectors {
		return isolate.ExitStatus{}, fmt.Errorf("%w: the instance has no connectors compartment", isolate.ErrInvalidCommand)
	}
	if c.Detached {
		return isolate.ExitStatus{}, fmt.Errorf("%w: host: no detached commands", isolate.ErrUnsupported)
	}
	i.mu.Lock()
	if i.closed {
		i.mu.Unlock()
		return isolate.ExitStatus{}, isolate.ErrClosed
	}
	i.running.Add(1)
	i.mu.Unlock()
	defer i.running.Done()

	// Held until what the command left has been looked at.
	release, err := i.hold(ctx, c.HostDirs)
	if err != nil {
		return isolate.ExitStatus{}, err
	}
	defer release()
	argv, env, done, err := i.confine(c)
	if err != nil {
		return isolate.ExitStatus{}, err
	}
	timeout := c.TimeoutOrDefault()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	go func() { // Close ends the command too
		select {
		case <-i.done:
			cancel()
		case <-ctx.Done():
		}
	}()

	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) //nolint:gosec // running the caller's command, confined, is this driver's job
	cmd.Dir = filepath.Join(i.root, "work", filepath.FromSlash(c.Dir))
	cmd.Env = env
	cmd.Stdin = stdio.Stdin
	cmd.Stdout, cmd.Stderr = streams(stdio)
	cmd.WaitDelay = 2 * time.Second
	procgroup.Configure(cmd, killGrace)

	runErr := cmd.Run()
	if cmd.Process != nil {
		_ = procgroup.Kill(cmd.Process.Pid)
	}
	var refused []string
	if done != nil {
		// Whatever ended the command, what it left is looked at.
		if refused, err = done(); err != nil {
			return isolate.ExitStatus{}, fmt.Errorf("%w: host: %w", isolate.ErrStart, err)
		}
	}
	if ctx.Err() != nil {
		select {
		case <-i.done:
			return isolate.ExitStatus{}, isolate.ErrClosed
		default:
		}
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return isolate.ExitStatus{}, fmt.Errorf("%w: after %s", isolate.ErrTimeout, timeout)
		}
		return isolate.ExitStatus{}, fmt.Errorf("isolate: host: %w", ctx.Err())
	}
	var exitErr *exec.ExitError
	if runErr != nil && !errors.As(runErr, &exitErr) && !errors.Is(runErr, exec.ErrWaitDelay) {
		return isolate.ExitStatus{}, fmt.Errorf("%w: %w", isolate.ErrStart, runErr)
	}
	code := cmd.ProcessState.ExitCode()
	if len(refused) > 0 {
		_, errw := streams(stdio)
		for _, r := range refused {
			fmt.Fprintf(errw, "sandbox: %s\n", r)
		}
		code = max(code, 1)
	}
	return isolate.ExitStatus{Code: code}, nil
}

// environment is the command's variables, with PATH, HOME and TMPDIR filled
// in when it names none. Nothing of this program's environment is passed.
func (i *instance) environment(c isolate.Command) []string {
	env := map[string]string{"PATH": defaultPath, "HOME": filepath.Join(i.root, "home"), "TMPDIR": filepath.Join(i.root, "tmp")}
	for k, v := range c.Env {
		env[k] = v
	}
	out := make([]string, 0, len(env))
	for k, v := range env {
		out = append(out, k+"="+v)
	}
	return out
}

// lookup finds argv0 as the command would, so a missing program is
// isolate.ErrStart and not an exit code of the sandbox's launcher.
func lookup(argv0, dir, path string) error {
	try := []string{argv0}
	if !strings.Contains(argv0, "/") {
		try = nil
		for _, p := range filepath.SplitList(path) {
			try = append(try, filepath.Join(p, argv0))
		}
	}
	for _, p := range try {
		if !filepath.IsAbs(p) {
			p = filepath.Join(dir, p)
		}
		if info, err := os.Stat(p); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return nil
		}
	}
	return fmt.Errorf("%w: %q: no such program", isolate.ErrStart, argv0)
}

// streams returns the command's stdout and stderr, discarding nil ones.
func streams(s isolate.Stdio) (io.Writer, io.Writer) {
	out, errw := s.Stdout, s.Stderr
	if out == nil {
		out = io.Discard
	}
	if errw == nil {
		errw = io.Discard
	}
	return out, errw
}

// Close implements isolate.Instance. A Close that failed to remove the
// instance's directory tries again when it is called again.
func (i *instance) Close(context.Context) error {
	i.closeMu.Lock()
	defer i.closeMu.Unlock()
	if i.cleaned {
		return nil
	}
	i.mu.Lock()
	first := !i.closed
	i.closed = true
	i.mu.Unlock()
	var err error
	if first {
		close(i.done)
		i.running.Wait()
		err = i.closeFiles()
	}
	if err = errors.Join(err, os.RemoveAll(i.root)); err != nil {
		return fmt.Errorf("isolate: host: close %s: %w", i.id, err)
	}
	i.cleaned = true
	return nil
}

func (i *instance) closeFiles() error {
	var errs []error
	for _, w := range []*workspace.Local{i.files, i.project, i.me} {
		if w != nil {
			errs = append(errs, w.Close())
		}
	}
	return errors.Join(errs...)
}
