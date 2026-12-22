package clusterclient

import (
	"context"
	"strings"

	"github.com/rcobb2/hyperv-cluster-provider/cluster"
)

// Operations for the framework-side placement resources (hyperv_vm_role,
// hyperv_owner_nodes, hyperv_affinity_rule). They run the unchanged
// cluster package scripts through the discovered, shared state: the
// cluster-wide calls go to the sticky any-member (with failover and the shared
// dead-node memory) over the Up members, and the VM's host comes from the
// per-run inventory.

// clusterFor runs lazy discovery and returns the shared cluster handle.
func (cc *ClusterClient) clusterFor(ctx context.Context) (*cluster.Cluster, error) {
	if err := cc.ready(ctx); err != nil {
		return nil, err
	}
	return cc.opts.Cluster, nil
}

// vmHost returns the member hosting the VM with the given name and ID. The
// inventory answers when it knows the VM under that ID; otherwise (stale,
// or the VM was just created) the Up members are asked by ID.
func (cc *ClusterClient) vmHost(ctx context.Context, name, vmID string) (string, error) {
	if node, err := cc.owner(ctx, name); err == nil {
		cc.mu.Lock()
		id := cc.ids[name]
		cc.mu.Unlock()
		if id != "" && strings.EqualFold(id, vmID) {
			return node, nil
		}
	}
	return cc.opts.Cluster.FindVMHost(ctx, vmID)
}

func (cc *ClusterClient) EnsureVMRole(ctx context.Context, name, vmID string) (string, error) {
	cl, err := cc.clusterFor(ctx)
	if err != nil {
		return "", err
	}
	host, err := cc.vmHost(ctx, name, vmID)
	if err != nil {
		return "", err
	}
	return cl.EnsureVMRoleOn(ctx, host, name, vmID)
}

func (cc *ClusterClient) ReadVMRole(ctx context.Context, name string) (*cluster.VMRole, error) {
	cl, err := cc.clusterFor(ctx)
	if err != nil {
		return nil, err
	}
	return cl.ReadVMRole(ctx, name)
}

func (cc *ClusterClient) RemoveVMRole(ctx context.Context, name, vmID string) error {
	cl, err := cc.clusterFor(ctx)
	if err != nil {
		return err
	}
	return cl.RemoveVMRole(ctx, name, vmID)
}

func (cc *ClusterClient) ReadGroupOwners(ctx context.Context, group string) ([]string, bool, error) {
	cl, err := cc.clusterFor(ctx)
	if err != nil {
		return nil, false, err
	}
	return cl.ReadOwners(ctx, group)
}

func (cc *ClusterClient) SetGroupOwners(ctx context.Context, group string, owners []string) (bool, error) {
	cl, err := cc.clusterFor(ctx)
	if err != nil {
		return false, err
	}
	return cl.SetOwners(ctx, group, owners)
}

func (cc *ClusterClient) ResetGroupOwners(ctx context.Context, group string) error {
	cl, err := cc.clusterFor(ctx)
	if err != nil {
		return err
	}
	return cl.ResetOwners(ctx, group)
}

func (cc *ClusterClient) ReadAffinity(ctx context.Context, name string) (*cluster.Affinity, error) {
	cl, err := cc.clusterFor(ctx)
	if err != nil {
		return nil, err
	}
	return cl.ReadAffinity(ctx, name)
}

func (cc *ClusterClient) CreateAffinity(ctx context.Context, name, ruleType string, groups []string, enabled, soft bool) error {
	cl, err := cc.clusterFor(ctx)
	if err != nil {
		return err
	}
	return cl.CreateAffinity(ctx, name, ruleType, groups, enabled, soft)
}

func (cc *ClusterClient) UpdateAffinity(ctx context.Context, name string, u cluster.AffinityUpdate) error {
	cl, err := cc.clusterFor(ctx)
	if err != nil {
		return err
	}
	return cl.UpdateAffinity(ctx, name, u)
}

func (cc *ClusterClient) RemoveAffinity(ctx context.Context, name string) error {
	cl, err := cc.clusterFor(ctx)
	if err != nil {
		return err
	}
	return cl.RemoveAffinity(ctx, name)
}
