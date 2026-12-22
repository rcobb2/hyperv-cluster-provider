package provider

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/rcobb2/hyperv-cluster-provider/api"
)

// Safe delete (see "Safe delete" in docs/DESIGN.md): a VM is turned off for
// real and is gone from its host before its disks are touched, and a disk is
// never removed while any VM still has it attached.

// safeDeleteSleep is the wait between polls (replaced in tests).
var safeDeleteSleep = func(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}

// turnOffer is implemented by the single-host client (ClientConfig.TurnOffVm);
// it is the fallback when the graceful stop did not reach Off. In cluster mode
// Ext.StopVM already does graceful-then-turn-off.
type turnOffer interface {
	TurnOffVm(ctx context.Context, name string) error
}

// safeDeleteVm removes the VM: cluster role (cluster mode), power off (graceful
// first, then Stop-VM -TurnOff after the wait_for_state timeout), Remove-VM,
// then waits, bounded by the same timeout, until the VM is no longer found.
func safeDeleteVm(ctx context.Context, meta interface{}, name string, timeout, poll uint32) error {
	client := meta.(api.Client)
	ext, isCluster := clusterExt(meta)

	if isCluster {
		// Remove the cluster role first (the VM is untouched by this), so the
		// cluster does not fight the shutdown and delete below.
		if err := ext.RemoveRole(ctx, name); err != nil {
			return fmt.Errorf("removing the cluster role of %s: %w", name, err)
		}
		state, found, err := ext.PowerState(ctx, name)
		if err != nil {
			return err
		}
		if !found {
			return nil // already gone
		}
		if state != "Off" {
			if err := ext.StopVM(ctx, name, int(timeout)); err != nil {
				return err
			}
			if state, found, err = ext.PowerState(ctx, name); err != nil {
				return err
			} else if found && state != "Off" {
				return fmt.Errorf("VM %s is %s after being stopped; not deleting it", name, state)
			}
		}
	} else if err := turnOffSingleHost(ctx, client, name, timeout, poll); err != nil {
		return err
	}

	if err := client.DeleteVm(ctx, name); err != nil {
		return err
	}
	return waitVmGone(ctx, client, name, timeout, poll)
}

// turnOffSingleHost keeps upstream's UpdateVmStatus(Off) and adds the
// turn-off fallback: if it fails or leaves the VM not Off, Stop-VM -TurnOff.
func turnOffSingleHost(ctx context.Context, client api.Client, name string, timeout, poll uint32) error {
	stopErr := client.UpdateVmStatus(ctx, name, timeout, poll, api.VmState_Off)
	if stopErr == nil {
		if st, err := client.GetVmStatus(ctx, name); err == nil && st.State == api.VmState_Off {
			return nil
		}
	}
	t, ok := client.(turnOffer)
	if !ok {
		return stopErr // nothing to fall back to
	}
	log.Printf("[WARN][hyperv][delete] %s did not shut down gracefully (%v); turning it off", name, stopErr)
	if err := t.TurnOffVm(ctx, name); err != nil {
		return fmt.Errorf("turning off %s: %w", name, err)
	}
	return nil
}

// waitVmGone polls VmExists until the VM is no longer found on its host, for
// at most timeout seconds. A failed lookup is an error, never "gone".
func waitVmGone(ctx context.Context, client api.Client, name string, timeout, poll uint32) error {
	if poll == 0 {
		poll = 1
	}
	for attempts := timeout/poll + 1; ; {
		e, err := client.VmExists(ctx, name)
		if err != nil {
			return fmt.Errorf("checking that %s is gone: %w", name, err)
		}
		if !e.Exists {
			return nil
		}
		if attempts--; attempts == 0 || ctx.Err() != nil {
			return fmt.Errorf("VM %s still exists %ds after Remove-VM; not continuing to its disks", name, timeout)
		}
		safeDeleteSleep(ctx, time.Duration(poll)*time.Second)
	}
}

// guardVhdUnattached refuses to act (action is a verb phrase such as "delete")
// on a disk that any VM on any Up member (cluster mode) still has attached.
// In single-host mode the api script itself makes the same check on the host.
// Unreadable Up members are an error from VhdAttachments.
func guardVhdUnattached(ctx context.Context, meta interface{}, path, action string) error {
	ext, ok := clusterExt(meta)
	if !ok {
		return nil
	}
	atts, err := ext.VhdAttachments(ctx, path)
	if err != nil {
		return err
	}
	var lines []string
	for _, a := range atts {
		if strings.EqualFold(a.State, "Off") {
			lines = append(lines, fmt.Sprintf("VM %q on node %s (state Off; the VM still exists: destroy or detach it first)", a.VM, a.Node))
		} else {
			lines = append(lines, fmt.Sprintf("VM %q on node %s (state %s)", a.VM, a.Node, a.State))
		}
	}
	if len(lines) > 0 {
		return fmt.Errorf("refusing to %s %s: it is attached to %s", action, path, strings.Join(lines, "; "))
	}
	return nil
}
