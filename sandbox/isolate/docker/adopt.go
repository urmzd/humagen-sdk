package docker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/urmzd/humagen-sdk/sandbox/isolate"
	"github.com/urmzd/humagen-sdk/sandbox/workspace"
)

var (
	_ isolate.Adopter = (*Driver)(nil)
	_ isolate.Keeper  = (*instance)(nil)
)

// Keep implements isolate.Keeper. Nothing removes a container but Close, so
// there is nothing to hold off.
func (i *instance) Keep(context.Context, time.Duration) error {
	if i.isClosed() {
		return isolate.ErrClosed
	}
	return nil
}

// Adopt implements isolate.Adopter: it finds the instance's containers and
// volumes by the names Start gave them. A local instance is adopted on the
// machine that started it, with the same Config.WorkRoot.
func (d *Driver) Adopt(ctx context.Context, id string) (isolate.Instance, error) {
	if !isolate.ValidID(id) {
		return nil, fmt.Errorf("%w: instance ID %q", isolate.ErrInvalidSpec, id)
	}
	inst := &instance{
		d: d, id: id, workload: namePrefix + id, storagePin: namePrefix + id + "-storage", remote: d.remote,
		volumes: []string{namePrefix + id + "-work", namePrefix + id + "-me"}, pids: map[string]int64{},
	}
	limit, proxy, err := d.adoptable(ctx, id, inst.workload)
	if err != nil {
		return nil, err
	}
	inst.pids[inst.workload] = limit
	proxies := map[string]string{inst.workload: proxy}
	connectors := inst.workload + "-connectors"
	switch limit, proxy, err := d.adoptable(ctx, id, connectors); {
	case err == nil:
		inst.connectors, inst.volume = connectors, namePrefix+id+"-sockets"
		inst.pids[connectors] = limit
		proxies[connectors] = proxy
	case !errors.Is(err, isolate.ErrInstanceDied):
		return nil, err
	}
	inst.files = execFiles{i: inst, dir: isolate.WorkDir}
	inst.meWS = execFiles{i: inst, dir: isolate.MeDir}
	if d.remote {
		inst.volumes = append(inst.volumes, namePrefix+id+"-project")
		inst.projectWS = execFiles{i: inst, dir: isolate.ProjectDir, root: true}
		inst.reconnect(proxies)
		return inst, nil
	}
	inst.root = filepath.Join(d.workRoot, namePrefix+id)
	inst.project = filepath.Join(inst.root, "project")
	if _, err := os.Stat(inst.project); err != nil {
		return nil, fmt.Errorf("isolate: docker: adopt %s: %w", id, err)
	}
	l, err := workspace.NewLocal(inst.project)
	if err != nil {
		return nil, fmt.Errorf("isolate: docker: adopt %s: %w", id, err)
	}
	inst.projectWS, inst.locals = l, []*workspace.Local{l}
	inst.reconnect(proxies)
	return inst, nil
}

// reconnect opens the containers' ways to their proxies again. It does not
// wait: while the process that had the instance still holds a way open, the
// container's address is taken, and this one opens when that one ends.
func (i *instance) reconnect(proxies map[string]string) {
	for name, proxy := range proxies {
		if proxyAddress(proxy) == nil {
			i.connect(name, proxy)
		}
	}
}

// adoptable checks that the container name runs and is the instance id's,
// and returns its PIDs limit, as start set it, and its proxy.
func (d *Driver) adoptable(ctx context.Context, id, name string) (pids int64, proxy string, err error) {
	out, err := d.cli(ctx, nil, "inspect", "--type", "container", "--format",
		`{"running":{{json .State.Running}},"labels":{{json .Config.Labels}},"pids":{{json .HostConfig.PidsLimit}}}`, name)
	if err != nil {
		if strings.Contains(err.Error(), "No such container") {
			return 0, "", fmt.Errorf("%w: docker: the container is gone", isolate.ErrInstanceDied)
		}
		return 0, "", fmt.Errorf("isolate: docker: adopt %s: %w", id, err)
	}
	var got struct {
		Running bool
		Labels  map[string]string
		PIDs    int64
	}
	if err := json.Unmarshal(out, &got); err != nil {
		return 0, "", fmt.Errorf("isolate: docker: adopt %s: %w", id, err)
	}
	if !got.Running || got.Labels[InstanceLabel] != id {
		return 0, "", fmt.Errorf("%w: docker: container %s does not run as this instance", isolate.ErrInstanceDied, name)
	}
	if d.runtime == RuntimeGVisor {
		return (got.PIDs - gvisorThreadsBase) / gvisorThreadsPerTask, got.Labels[ProxyLabel], nil
	}
	return got.PIDs, got.Labels[ProxyLabel], nil
}
