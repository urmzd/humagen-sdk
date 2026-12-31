package isolate

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// A Process is a command that runs in an instance on its own, held by no
// stream: Spawn starts it, and the host reads its output and its end from
// files the instance keeps, whenever it asks. So a host can stop following
// one and take it up again, and with a driver that is an Adopter, so can
// another process of the host after this one ended.
//
// What the instance keeps is written by the workload's own user. A command
// can rewrite its own record and that of any other in the same instance, so
// a Process's output and exit code are the workload's word, as an exit code
// always is. Nothing the host decides about the instance may rest on it.
type Process struct {
	in Execer
	id string
}

// Execer runs commands in an instance. Every Instance is one.
type Execer interface {
	Exec(ctx context.Context, cmd Command, stdio Stdio) (ExitStatus, error)
}

var (
	// ErrNoProcess is returned for a process the instance has no record of.
	ErrNoProcess = errors.New("isolate: no such process")
	// ErrProcessLost is returned by Follow for a process that is gone
	// without an exit code and that Stop did not end: something in the
	// instance killed it, for example the memory limit.
	ErrProcessLost = errors.New("isolate: the process ended without an exit code")
	// ErrProcessStopped is returned by Follow for a process Stop ended.
	ErrProcessStopped = errors.New("isolate: the process was stopped")
)

// ProcessState is where a process is.
type ProcessState string

const (
	// ProcessRunning is a process that has not ended.
	ProcessRunning ProcessState = "running"
	// ProcessExited is one that ended with an exit code.
	ProcessExited ProcessState = "exited"
	// ProcessStopped is one that Stop ended.
	ProcessStopped ProcessState = "stopped"
	// ProcessLost is one that is gone and left no exit code.
	ProcessLost ProcessState = "lost"
)

// Bounds on one Poll.
const (
	// MaxPoll is the most output one Poll returns. Each Poll is a command
	// in the instance, which can take a second on a distant or slow host, so
	// everything an instance keeps is read in a few of them.
	MaxPoll = 4 << 20
	// MaxPollWait is the longest one Poll waits for something new.
	MaxPollWait = 20 * time.Second

	spawnTimeout = time.Minute
	// lingering is how long after a process's end Follow reads on while
	// there is more, and maxAfter how much it reads in all: what the
	// instance keeps of it.
	lingering = 2 * time.Second
	maxAfter  = 32 << 20
	// pollGrace is what a Poll may take beyond its wait.
	pollGrace = 30 * time.Second
)

// Output is what one Poll read.
type Output struct {
	State ProcessState
	// Code is the exit code, when State is ProcessExited.
	Code int
	// Data is standard output and standard error, as one stream, from
	// Offset on. It is at most MaxPoll bytes: Poll again from Next.
	Data []byte
	// Offset is where Data starts. It is past the offset asked for when
	// the instance no longer keeps what was there.
	Offset int64
	// CPU counts the processor time the process and its children have
	// used, in clock ticks, or 0 where the instance does not say. Compare
	// two readings to tell work from waiting; it can fall when a child
	// that was counted escapes or ends.
	CPU int64
}

// Next is the offset to Poll from after o.
func (o Output) Next() int64 { return o.Offset + int64(len(o.Data)) }

// Ended reports whether the process has ended.
func (o Output) Ended() bool { return o.State != ProcessRunning }

var processID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// NewProcessID returns a random process ID.
func NewProcessID() string {
	var b [8]byte
	_, _ = rand.Read(b[:]) // never fails (crypto/rand)
	return "p-" + hex.EncodeToString(b[:])
}

// The scripts. They need sh, setsid, mkdir, mv, rm, dd, wc, tail, head and
// sleep, which busybox and every distribution's base image have.
//
// A process has a directory of its own beside the work directory, in the
// instance's scratch space: pid, code and stopped, the end of its output in
// at most two log files, each named log.INDEX.OFFSET, and eof once its
// output has ended. dd copies each write as it comes, so a log holds output
// at once; a log ends after logWrites writes of at most 4 KiB, so what is
// kept is bounded by 2 * logWrites * 4 KiB.
const (
	shell = "/bin/sh"
	// scriptName is $0 in every script, which its errors start with.
	scriptName = "sandbox"
	spawnRoot  = "../tmp/.spawn"

	runScript = `d=$1 dir=$2
shift 2
echo $$ >"$d/pid.new" && mv "$d/pid.new" "$d/pid" || exit 126
{
	(cd -- "$dir" && exec "$@") 2>&1
	echo $? >"$d/code.new" && mv "$d/code.new" "$d/code"
	# A child the command left behind can hold its output open: a second
	# after the command, its output counts as ended all the same.
	exec >/dev/null
	sleep 1
	: >"$d/eof"
} | {
	# Darwin dd buffers short reads until a full block or EOF.
	copy_log() { dd bs=4096 count=4096 of="$1"; }
	if [ "$(uname -s)" = Darwin ]; then
		copy_log() {
			/usr/bin/perl -e '
				$| = 1;
				for (1..4096) {
					my $n = sysread(STDIN, my $buf, 4096);
					defined $n or die $!;
					last unless $n;
					print $buf or die $!;
				}
			' >"$1"
		}
	fi
	n=0 at=0
	while :; do
		f=$d/log.$n.$at
		copy_log "$f" 2>/dev/null || {
			cat >/dev/null # the scratch space is full: the command runs on
			break
		}
		[ -s "$f" ] || break
		at=$((at + $(wc -c <"$f")))
		n=$((n + 1))
		for old in "$d/log.$((n - 2))".*; do rm -f -- "$old"; done
	done
	: >"$d/eof"
}`

	// Arguments: the ID, the command's directory, runScript, the argv.
	spawnScript = `umask 077
# macOS ships POSIX::setsid in Perl but has no setsid utility.
if ! command -v setsid >/dev/null 2>&1; then
	[ "$(uname -s)" = Darwin ] && [ -x /usr/bin/perl ] || exit 4
	setsid() { exec /usr/bin/perl -MPOSIX -e 'defined POSIX::setsid() or die $!; exec @ARGV or die $!' -- "$@"; }
fi
id=$1 dir=$2 run=$3
shift 3
mkdir -p ` + spawnRoot + ` && root=$(cd ` + spawnRoot + ` && pwd -P) || exit 5
d=$root/$id
mkdir "$d" 2>/dev/null || exit 6
umask 022
setsid sh -c "$run" sandbox "$d" "$dir" "$@" </dev/null >/dev/null 2>&1 &
i=0
while [ ! -s "$d/pid" ]; do
	i=$((i + 1))
	[ "$i" -lt 200 ] || exit 5
	sleep 0.05 2>/dev/null || sleep 1
done`

	// Arguments: the ID, the offset, the most bytes, the seconds to wait.
	// It writes one line, "state code offset cpu", then the output. A log
	// can be deleted once it is chosen, so nothing is written until it is
	// open; one that is gone means looking again.
	pollScript = `d=` + spawnRoot + `/$1 o=$2 most=$3 left=$(($4 * 5))
[ -d "$d" ] || exit 3
p=
[ -s "$d/pid" ] && read -r p <"$d/pid"
alive() {
	[ -n "$p" ] && kill -0 "$p" 2>/dev/null || return 1
	[ -r "/proc/$p/stat" ] || return 0
	read -r l <"/proc/$p/stat" || return 1
	case ${l##*) } in Z* | X*) return 1 ;; esac
}
answer() {
	cpu=0
	for l in /proc/[0-9]*/stat; do
		[ -r "$l" ] || continue
		[ -n "$p" ] && read -r s <"$l" || continue
		set -- ${s##*) }
		[ "$4" = "$p" ] && cpu=$((cpu + ${12} + ${13} + ${14} + ${15}))
	done 2>/dev/null
	printf '%s %s %s %s\n' "$st" "$code" "$o" "$cpu"
}
while :; do
	st=running code=0 f= at=0
	if [ -f "$d/stopped" ]; then
		st=stopped
	elif [ -f "$d/code" ]; then
		if [ -f "$d/eof" ]; then
			st=exited
			read -r code <"$d/code"
		elif ! alive; then
			st=exited # killed between its end and its record's
			read -r code <"$d/code"
		fi
	elif ! alive; then
		[ -f "$d/code" ] && continue
		st=lost
	fi
	for l in "$d"/log.*; do
		[ -f "$l" ] || continue
		s=${l##*.}
		z=$(wc -c <"$l") || continue
		[ $((s + z)) -gt "$o" ] || continue
		if [ -z "$f" ] || [ "$s" -lt "$at" ]; then f=$l at=$s; fi
	done
	if [ -n "$f" ]; then
		{
			[ "$o" -ge "$at" ] || o=$at
			answer
			tail -c "+$((o - at + 1))" 2>/dev/null | head -c "$most"
			exit 0
		} 2>/dev/null <"$f"
		continue
	fi
	[ "$st" = running ] || break
	[ "$left" -gt 0 ] || break
	left=$((left - 1))
	sleep 0.2 2>/dev/null || sleep 1
done
answer
exit 0`

	// setsid made the process its own session and group, which its children
	// share unless they leave it.
	stopScript = `d=` + spawnRoot + `/$1
[ -d "$d" ] || exit 3
[ -f "$d/code" ] || : >"$d/stopped"
[ -s "$d/pid" ] && read -r p <"$d/pid" && kill -s KILL -- "-$p" 2>/dev/null
exit 0`
)

// Spawn starts cmd in the instance under id, which must be new to it, and
// returns once it runs. The command is not stopped when ctx ends, and
// cmd.Timeout must be zero: the host that spawned it decides when to Stop
// it. An argv that cannot start exits 126 or 127, as in a shell.
//
// Every process of an instance ends with it, and drivers end all of them
// when a command that is not Detached times out or is cancelled. Run such
// commands in another instance.
func Spawn(ctx context.Context, in Execer, id string, cmd Command) (*Process, error) {
	p, err := ProcessOf(in, id)
	if err != nil {
		return nil, err
	}
	if err := cmd.Validate(); err != nil {
		return nil, err
	}
	if cmd.Timeout != 0 || cmd.In != Workload {
		return nil, fmt.Errorf("%w: a spawned command has no timeout and runs in the workload", ErrInvalidCommand)
	}
	argv := append([]string{shell, "-c", spawnScript, scriptName, id, path.Join(".", cmd.Dir), runScript}, cmd.Argv...)
	var stderr limited
	st, err := in.Exec(ctx, Command{Argv: argv, Env: cmd.Env, Timeout: spawnTimeout, Detached: true, HostDirs: cmd.HostDirs}, Stdio{Stderr: &stderr})
	switch {
	case err != nil:
		return nil, err
	case st.Code == 0:
		return p, nil
	case st.Code == 4:
		return nil, fmt.Errorf("%w: the image has no setsid", ErrUnsupported)
	case st.Code == 6:
		return nil, fmt.Errorf("%w: process %s was already spawned", ErrInvalidCommand, id)
	}
	return nil, fmt.Errorf("%w: spawn: exit %d: %s", ErrStart, st.Code, strings.TrimSpace(stderr.String()))
}

// ProcessOf returns the process Spawn started under id in the instance. It
// does not ask the instance: Poll says ErrNoProcess when there is none.
func ProcessOf(in Execer, id string) (*Process, error) {
	if !processID.MatchString(id) {
		return nil, fmt.Errorf("%w: process ID %q", ErrInvalidCommand, id)
	}
	return &Process{in: in, id: id}, nil
}

// ID is the process's ID in its instance.
func (p *Process) ID() string { return p.id }

// Poll reads the process's output from offset and where it is. When there is
// nothing new and it still runs, Poll waits for up to wait, bounded by
// MaxPollWait. Only what is left at the end is read once it has ended: an
// ended State comes with Data that may not be all of it, so read on until
// Data is empty.
func (p *Process) Poll(ctx context.Context, offset int64, wait time.Duration) (Output, error) {
	wait = min(max(wait, 0), MaxPollWait)
	var stdout limited
	stdout.max = MaxPoll + 256
	st, err := p.in.Exec(ctx, Command{
		Argv: []string{shell, "-c", pollScript, scriptName, p.id, strconv.FormatInt(max(offset, 0), 10),
			strconv.Itoa(MaxPoll), strconv.Itoa(int((wait + time.Second - 1) / time.Second))},
		Timeout: wait + pollGrace, Detached: true,
	}, Stdio{Stdout: &stdout})
	switch {
	case err != nil:
		return Output{}, err
	case st.Code == 3:
		return Output{}, fmt.Errorf("%w: %s", ErrNoProcess, p.id)
	case st.Code != 0:
		return Output{}, fmt.Errorf("%w: reading process %s: exit %d", ErrStart, p.id, st.Code)
	}
	line, data, ok := bytes.Cut(stdout.Bytes(), []byte("\n"))
	var o Output
	if ok {
		_, err = fmt.Sscanf(string(line), "%s %d %d %d", &o.State, &o.Code, &o.Offset, &o.CPU)
	}
	if !ok || err != nil || o.Offset < 0 {
		return Output{}, fmt.Errorf("%w: reading process %s: unexpected answer %q", ErrStart, p.id, line)
	}
	switch o.State {
	case ProcessRunning, ProcessExited, ProcessStopped, ProcessLost:
	default:
		return Output{}, fmt.Errorf("%w: reading process %s: state %q", ErrStart, p.id, o.State)
	}
	o.Data = data
	return o, nil
}

// Follow writes the process's output from offset to out until it ends, and
// returns its exit status and the offset it read to. When ctx ends, Follow
// does and the process runs on: call it again with the offset to go on.
//
// A child the command left running can go on writing: Follow then ends with
// what was written soon after the command did.
func (p *Process) Follow(ctx context.Context, offset int64, out io.Writer) (ExitStatus, int64, error) {
	var ended time.Time
	var after int64
	for {
		o, err := p.Poll(ctx, offset, MaxPollWait)
		if err != nil {
			return ExitStatus{}, offset, err
		}
		offset = o.Next()
		if len(o.Data) > 0 {
			if out != nil {
				if _, err := out.Write(o.Data); err != nil {
					return ExitStatus{}, offset, err
				}
			}
		}
		if o.Ended() {
			if ended.IsZero() {
				ended = time.Now()
			}
			after += int64(len(o.Data))
		}
		if len(o.Data) == MaxPoll && after < maxAfter || len(o.Data) > 0 && (ended.IsZero() || time.Since(ended) < lingering) {
			continue
		}
		switch o.State {
		case ProcessExited:
			return ExitStatus{Code: o.Code}, offset, nil
		case ProcessStopped:
			return ExitStatus{}, offset, ErrProcessStopped
		case ProcessLost:
			return ExitStatus{}, offset, ErrProcessLost
		}
	}
}

// Stop ends the process and every child that stayed in its session, and
// nothing else in the instance. Stopping one that has ended ends what it
// left behind and changes nothing else.
func (p *Process) Stop(ctx context.Context) error {
	st, err := p.in.Exec(ctx, Command{Argv: []string{shell, "-c", stopScript, scriptName, p.id}, Timeout: pollGrace, Detached: true}, Stdio{})
	switch {
	case err != nil:
		return err
	case st.Code == 3:
		return fmt.Errorf("%w: %s", ErrNoProcess, p.id)
	case st.Code != 0:
		return fmt.Errorf("%w: stopping process %s: exit %d", ErrStart, p.id, st.Code)
	}
	return nil
}

// Keeper is an Instance that can outlive the process that holds it. Drivers
// that remove what a dead process left leave a kept instance alone until its
// time is up. Find it with a type assertion.
type Keeper interface {
	// Keep keeps the instance for d from now, whoever holds it. Call it
	// again to extend it. Close still destroys the instance at once.
	Keep(ctx context.Context, d time.Duration) error
}

// Adopter is a Driver that can take up an instance another process of the
// host started and left without closing it. Find it with a type assertion.
//
// Whoever adopts an instance owns it as if it had started it, so two
// processes must not adopt the same one at once: the host decides which
// does. An instance's own bounds stay as they were started, its lifetime
// included. Its egress grant is the host's to make again (egress.Config.Key).
type Adopter interface {
	// Adopt returns the running instance id. It fails with ErrInstanceDied
	// when there is none.
	Adopt(ctx context.Context, id string) (Instance, error)
}

var instanceID = regexp.MustCompile(`^i-[0-9a-f]{16}$`)

// ValidID reports whether id has the form NewID gives. Drivers check it
// before they build a name from an ID a host stored.
func ValidID(id string) bool { return instanceID.MatchString(id) }

// limited keeps the first max bytes written to it, 4 KiB when max is zero.
type limited struct {
	bytes.Buffer
	max int
}

func (l *limited) Write(b []byte) (int, error) {
	limit := l.max
	if limit == 0 {
		limit = 4096
	}
	if room := limit - l.Len(); room > 0 {
		l.Buffer.Write(b[:min(len(b), room)])
	}
	return len(b), nil
}
