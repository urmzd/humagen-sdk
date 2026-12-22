# 0051. Carry an instance's egress over the connection the driver holds

- **Status:** Accepted
- **Date:** 2026-12-22
- **Source:** Humagen's sandboxes had no network in production: the Docker and
  Kubernetes drivers refused every `Network.Proxy`.

## Context

`Network.Proxy` promises that a compartment reaches the egress gate and has no
route anywhere else. A Docker network cannot keep that promise. Containers on
a shared bridge reach each other, and each reaches the daemon's own machine at
the bridge's gateway address. The driver therefore refused the field, and a
command that needs a package registry could not run in a container at all.

The gate also runs in the host process, which in production is not the
daemon's machine. The sandbox machine is kept from opening connections to the
servers that drive it, because what runs on it is not trusted.

## Decision

**A container with a proxy still has no network.** The driver runs a helper in
the container that listens on the container's own loopback, at the proxy's
address. Each connection it accepts becomes a stream of frames on the helper's
standard input and output. Those are a `docker exec`, on the daemon connection
the driver already holds. The driver's side connects each stream to the same
loopback address on its own machine, where the gate listens.

- The one destination is fixed in the host process. Nothing in the container
  can name another.
- No interface, route, name server or firewall rule is involved, so there is
  none to get wrong, and nothing new listens on the daemon's machine.
- `Network.Proxy` must be an IPv4 loopback address for this driver. Any other
  fails with `ErrUnsupported`.

**The helper is ours, not the image's.** Images are arbitrary, so the SDK
holds the helper as static Linux executables for amd64 and arm64
(`isolate/internal/relay/binary`), about 1 MiB each compressed. They are built
from `relay/helper` with a pinned toolchain, and CI builds them again and
fails when the bytes differ. The helper runs as root without capabilities from
a mount only root can enter, so the workload cannot replace or stop it.

**The host's side trusts no frame.** Each stream has a window, stream numbers
only go up, and the number of streams is bounded. A frame that breaks a rule
ends the relay.

**A grant can outlive its gate.** `egress.Config.Key` derives a grant's token
from its ID, so the gate of the process that adopts an instance gives the same
token again, and commands that already run keep their way out.
`isolation/isolate.Leaser.AdoptFor` adopts and grants in one step. The policy
is the one the adopting host names, not the one the instance started with.

## Consequences

- Untrusted code can now reach the hosts its grant allows. The gate still
  denies by default, and a host that sets no `Egress` is unchanged.
- An allowed host is a way to send data out. That is the policy's to weigh.
- The helper shares the container's limits. It uses a few MiB of memory, and
  the PIDs limit is raised by 32 for its threads.
- Connections open while the host process is replaced are cut. New ones work
  once the next process adopts the instance.
- `ProxyEnv` now sets `NO_PROXY` to the instance's own loopback, where it was
  empty. A command can reach a server it started itself, which the gate would
  refuse.
- Only programs that honor the proxy variables get out. Others find no network
  and no name server, as before.
- A stdlib fix that affects the helper needs `go generate` and a release.

## Alternatives

- **An internal Docker network for each instance.** Its gateway address is the
  daemon's machine unless the daemon is recent and told otherwise, and the
  gate, or a relay to it, would have to run on that machine.
- **Letting the sandbox machine call the servers.** It opens the direction the
  firewall exists to close.
- **One `docker exec` for each connection.** Something in the container must
  still accept them and ask for the exec.
- **A relay from the image, such as `socat`.** Most images have none.
- **The same in the Kubernetes driver.** Its exec can carry the relay too. It
  is left for when a deployment needs it.
