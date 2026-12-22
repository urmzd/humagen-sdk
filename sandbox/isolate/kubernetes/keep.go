package kubernetes

import (
	"context"
	"fmt"
	"math"
	"time"

	"github.com/urmzd/humagen-sdk/sandbox/isolate"
)

// keptPrefix starts the name of each kept instance's Lease; its ID follows.
const keptPrefix = "sandbox-kept-"

var (
	_ isolate.Adopter = (*Driver)(nil)
	_ isolate.Keeper  = (*instance)(nil)
)

// Keep implements isolate.Keeper: it writes the instance's own Lease, which
// Sweep, in this process and its peers, reads. The pod still ends after
// Config.MaxLifetime.
func (i *instance) Keep(ctx context.Context, d time.Duration) error {
	if d < time.Second || d/time.Second > math.MaxInt32 {
		return fmt.Errorf("isolate: kubernetes: keep %s for %s: want a second or more", i.id, d)
	}
	ctx, release, err := i.enter(ctx)
	if err != nil {
		return err
	}
	defer release()
	holder := "kept." + i.id
	seconds := int32(d / time.Second) //nolint:gosec // bounded above
	at := time.Now().UTC().Format(microTime)
	spec := leaseSpec{HolderIdentity: &holder, LeaseDurationSeconds: &seconds, RenewTime: &at}
	name := keptPrefix + i.id
	err = i.d.api.patchLease(ctx, name, spec)
	if isNotFound(err) {
		err = i.d.api.createLease(ctx, &lease{
			APIVersion: "coordination.k8s.io/v1", Kind: "Lease",
			Metadata: objectMeta{Name: name, Labels: map[string]string{DriverLabel: driverValue, InstanceLabel: i.id}},
			Spec:     spec,
		})
	}
	if err != nil {
		return fmt.Errorf("isolate: kubernetes: keep %s: %w", i.id, err)
	}
	return nil
}

// keeps reports whether l, a kept instance's Lease or the zero Lease, still
// covers its pod. LeaseDuration of slack covers clocks that differ.
func (d *Driver) keeps(l lease, now time.Time) bool {
	if l.Spec.RenewTime == nil || l.Spec.LeaseDurationSeconds == nil {
		return false
	}
	at, err := time.Parse(time.RFC3339Nano, *l.Spec.RenewTime)
	if err != nil {
		return false
	}
	return now.Before(at.Add(time.Duration(*l.Spec.LeaseDurationSeconds)*time.Second + d.cfg.LeaseDuration))
}

// Adopt implements isolate.Adopter. Keep the instance before the process
// that holds it ends, and go on renewing that after Adopt: its pod carries
// the first owner's name, so without it a peer's Sweep removes the pod.
func (d *Driver) Adopt(ctx context.Context, id string) (isolate.Instance, error) {
	if !isolate.ValidID(id) {
		return nil, fmt.Errorf("%w: instance ID %q", isolate.ErrInvalidSpec, id)
	}
	inst := d.instance(id)
	p, err := d.api.getPod(ctx, inst.pod)
	switch {
	case isNotFound(err):
		return nil, fmt.Errorf("%w: kubernetes: the pod is gone", isolate.ErrInstanceDied)
	case err != nil:
		return nil, fmt.Errorf("isolate: kubernetes: adopt %s: %w", id, err)
	case p.Metadata.Labels[DriverLabel] != driverValue || p.Metadata.Labels[InstanceLabel] != id:
		return nil, fmt.Errorf("%w: kubernetes: pod %s is not this driver's", isolate.ErrInstanceDied, inst.pod)
	}
	if why, dead := deadPod(p); dead {
		return nil, fmt.Errorf("%w: kubernetes: %s", isolate.ErrInstanceDied, why)
	}
	d.live.Store(inst.pod, struct{}{})
	return inst, nil
}
