package cluster

import (
	"context"
	"fmt"
	"strings"
)

// ErrAffinityExists is returned by CreateAffinity when the rule already exists.
type ErrAffinityExists struct{ Name string }

func (e *ErrAffinityExists) Error() string {
	return fmt.Sprintf("affinity rule %q already exists; adopt it with `terraform import hyperv_affinity_rule.<name> %q`", e.Name, e.Name)
}

// VMRole is the observed state of a VM cluster role.
type VMRole struct {
	OwnerNode string
	VMID      string
}

// EnsureVMRole creates (or replaces a stale) cluster role for the VM, running
// on the node that hosts it. Returns "added", "replaced" or "noop".
func (c *Cluster) EnsureVMRole(ctx context.Context, name, vmID string) (string, error) {
	host, err := c.FindVMHost(ctx, vmID)
	if err != nil {
		return "", err
	}
	return c.EnsureVMRoleOn(ctx, host, name, vmID)
}

// EnsureVMRoleOn is EnsureVMRole with the hosting node already known (e.g.
// from the VM inventory).
func (c *Cluster) EnsureVMRoleOn(ctx context.Context, host, name, vmID string) (string, error) {
	script, err := ScriptEnsureVMRole(name, vmID)
	if err != nil {
		return "", err
	}
	out, err := c.On(ctx, host, script)
	if err != nil {
		return "", err
	}
	var r ensureResult
	if err := ParseJSON(out, &r); err != nil {
		return "", err
	}
	return r.Action, nil
}

// ReadVMRole returns nil if the role does not exist.
func (c *Cluster) ReadVMRole(ctx context.Context, name string) (*VMRole, error) {
	script, err := ScriptReadVMRole(name)
	if err != nil {
		return nil, err
	}
	out, err := c.Any(ctx, script)
	if err != nil {
		return nil, err
	}
	var r vmRoleResult
	if err := ParseJSON(out, &r); err != nil {
		return nil, err
	}
	if !r.Exists {
		return nil, nil
	}
	return &VMRole{OwnerNode: r.OwnerNode, VMID: r.VMID}, nil
}

// RemoveVMRole removes vmID's role named name if present (never the VM); it
// refuses if that role belongs to a different VM.
func (c *Cluster) RemoveVMRole(ctx context.Context, name, vmID string) error {
	script, err := ScriptRemoveVMRole(name, vmID)
	if err != nil {
		return err
	}
	_, err = c.Any(ctx, script)
	return err
}

// ReadOwners returns (nil, false, nil) if the group is missing.
func (c *Cluster) ReadOwners(ctx context.Context, group string) ([]string, bool, error) {
	script, err := ScriptReadOwners(group)
	if err != nil {
		return nil, false, err
	}
	out, err := c.Any(ctx, script)
	if err != nil {
		return nil, false, err
	}
	var r ownersResult
	if err := ParseJSON(out, &r); err != nil {
		return nil, false, err
	}
	if !r.Exists {
		return nil, false, nil
	}
	return []string(r.Owners), true, nil
}

// SetOwners sets preferred owners; reports whether anything changed.
func (c *Cluster) SetOwners(ctx context.Context, group string, owners []string) (bool, error) {
	script, err := ScriptSetOwners(group, owners)
	if err != nil {
		return false, err
	}
	out, err := c.Any(ctx, script)
	if err != nil {
		return false, err
	}
	var r changedResult
	if err := ParseJSON(out, &r); err != nil {
		return false, err
	}
	return r.Changed, nil
}

// ResetOwners clears preferred owners (no-op if the group is gone). The reset
// mechanism is UNVERIFIED LIVE: try Set-ClusterOwnerNode -Owners @(), then
// fall back to piping the group with -Owners $null. Isolated here on purpose.
func (c *Cluster) ResetOwners(ctx context.Context, group string) error {
	script, err := ScriptResetOwners(group)
	if err != nil {
		return err
	}
	_, err = c.Any(ctx, script)
	return err
}

// Affinity is the observed state of an affinity rule.
type Affinity struct {
	RuleType string
	Enabled  bool
	Soft     bool
	Groups   []string
}

// ReadAffinity returns nil if the rule does not exist.
func (c *Cluster) ReadAffinity(ctx context.Context, name string) (*Affinity, error) {
	script, err := ScriptReadAffinity(name)
	if err != nil {
		return nil, err
	}
	out, err := c.Any(ctx, script)
	if err != nil {
		return nil, err
	}
	var r affinityResult
	if err := ParseJSON(out, &r); err != nil {
		return nil, err
	}
	if !r.Exists {
		return nil, nil
	}
	return &Affinity{RuleType: r.RuleType, Enabled: r.Enabled, Soft: r.Soft, Groups: []string(r.Groups)}, nil
}

// CreateAffinity creates the rule; *ErrAffinityExists if it already exists.
func (c *Cluster) CreateAffinity(ctx context.Context, name, ruleType string, groups []string, enabled, soft bool) error {
	script, err := ScriptCreateAffinity(name, ruleType, groups, enabled, soft)
	if err != nil {
		return err
	}
	out, err := c.Any(ctx, script)
	if err != nil {
		return err
	}
	var r existsResult
	if err := ParseJSON(out, &r); err != nil {
		return err
	}
	if r.Exists {
		return &ErrAffinityExists{Name: name}
	}
	return nil
}

// UpdateAffinity applies a group diff and/or flag change.
func (c *Cluster) UpdateAffinity(ctx context.Context, name string, u AffinityUpdate) error {
	if len(u.Add) == 0 && len(u.Remove) == 0 && !u.SetFlags {
		return nil
	}
	script, err := ScriptUpdateAffinity(name, u)
	if err != nil {
		return err
	}
	_, err = c.Any(ctx, script)
	return err
}

// RemoveAffinity removes the rule if present.
func (c *Cluster) RemoveAffinity(ctx context.Context, name string) error {
	script, err := ScriptRemoveAffinity(name)
	if err != nil {
		return err
	}
	_, err = c.Any(ctx, script)
	return err
}

// OwnersEqualFold reports whether a and b match element-wise, ignoring case.
func OwnersEqualFold(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !strings.EqualFold(a[i], b[i]) {
			return false
		}
	}
	return true
}
