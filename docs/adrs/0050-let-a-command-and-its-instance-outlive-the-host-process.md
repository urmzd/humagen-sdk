# 0050. Let a command and its instance outlive the host process

- **Status:** Accepted
- **Date:** 2026-12-22
- **Source:** Humagen's background commands (urmzd/humagen#983 is the first part).

## Context

A command in an isolated instance is one `Exec`: a stream the host holds from
start to end. When the host process ends, for a release or a crash, the stream
breaks and nothing can find the command or its result again. On Kubernetes the
instance goes too: a peer's `Sweep` deletes the pods of an owner that died.
A build or a test run that takes hours therefore cannot span a release.

Stopping one command is as coarse. A container runtime has no way to end one
`exec`, so the Docker driver restarts the container and the Kubernetes driver
kills every process of the workload.

## Decision

**A process is kept by the instance, not by a stream.** `isolate.Spawn` starts
a command in a session of its own whose output goes to files in the instance.
`Process.Poll` reads from an offset, `Follow` reads to the end, and `Stop` ends
that session alone. They are shell scripts over `Execer`, one method of
`Instance`, so every driver has them without code of its own.

- What is kept is bounded: the last one or two log files of at most 16 MiB.
- `Command.Detached` tells a driver not to end the instance's processes when
  it stops waiting. The scripts set it, so a slow read never kills what it
  reads.
- `Output.CPU` lets a host tell a command that works in silence from one that
  is stuck. The policy is the host's.

**An instance can be handed from one process to the next.** `Keeper.Keep`
holds an instance for a time, and `Adopter.Adopt` opens it in another process
by its ID. Both are optional interfaces found by type assertion; `Driver` and
`Instance` do not change.

- Kubernetes: `Keep` writes a Lease for the instance, which `Sweep` honors
  whoever the pod's owner is. It needs no permission the driver did not have.
- Docker: nothing but `Close` ever removed a container, so `Keep` holds nothing
  off, and `Adopt` finds the containers and volumes by name.

The host decides which process adopts, records the IDs, and closes what it
kept. Two processes that adopt one instance would each believe they own it.

## Consequences

- Output and exit codes come from files the workload's user can write, so a
  command can forge its own. It always could, by printing or exiting.
- The image needs `setsid`, `dd`, `wc`, `tail` and `head` as well; busybox and
  Debian have them. `Spawn` fails with `ErrUnsupported` without `setsid`.
- A pod still ends at `Config.MaxLifetime`, 24 hours by default, which cannot
  be raised once it runs.
- An egress grant lives in the gate of the process that made it, so an adopted
  instance has none. [0051](0051-carry-an-instance-s-egress-over-the-connection-the-driver-holds.md)
  gives it one.
- A driver from before this decision does not know the new Leases and sweeps a
  kept pod whose owner is gone. The first release that keeps instances can lose
  them to an old peer during its own rollout.

## Alternatives

- **A supervisor in the image.** It would report more exactly, but every image
  a workspace brings would need it.
- **Reattaching to the runtime's exec.** Docker and Kubernetes offer none: an
  exec's stream cannot be opened twice.
