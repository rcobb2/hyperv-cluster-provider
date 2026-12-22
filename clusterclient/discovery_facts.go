package clusterclient

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/rcobb2/hyperv-cluster-provider/cluster"
)

// Facts for the framework data sources hyperv_vms, hyperv_cluster_groups and
// hyperv_affinity_rules. Facts only: no interpretation of names or sites.

// VMNICFacts is one network adapter of a VM.
type VMNICFacts struct {
	Name       string
	SwitchName string
	MAC        string // XX:XX:XX:XX:XX:XX, "" when not assigned yet
	DynamicMAC bool
	VlanID     int64
}

// VMFacts is one VM.
type VMFacts struct {
	Name               string
	ID                 string
	Host               string // short node name, upper case
	State              string
	Generation         int64
	ProcessorCount     int64
	MemoryStartupBytes int64
	DynamicMemory      bool
	Notes              string
	Clustered          bool
	NICs               []VMNICFacts
	HardDiskPaths      []string
}

// VMReport is the result of VMs.
type VMReport struct {
	VMs         []VMFacts // sorted by name
	Unreachable []string  // Up members that could not be queried, sorted
}

// VMs lists every VM on every Up member, queried in parallel (one script per
// member). Up members that cannot be queried (connection failure, or skipped
// for a missing pin) are returned in Unreachable. The same VM name on two
// members is an error, like in the per-run inventory.
func (cc *ClusterClient) VMs(ctx context.Context) (*VMReport, error) {
	if err := cc.ready(ctx); err != nil {
		return nil, err
	}
	rep := &VMReport{}
	for _, m := range cc.opts.Members.Unusable {
		if m.Up {
			rep.Unreachable = append(rep.Unreachable, strings.ToUpper(m.Name))
		}
	}
	var ups []cluster.Member
	for _, m := range cc.opts.Members.All {
		if m.Up {
			ups = append(ups, m)
		}
	}
	type res struct {
		vms []cluster.VMRow
		err error
	}
	rs := make([]res, len(ups))
	var wg sync.WaitGroup
	for i, m := range ups {
		if cc.opts.Cluster.IsDead(m.FQDN) {
			rs[i].err = errors.New("unreachable earlier in this run")
			continue
		}
		wg.Add(1)
		go func(i int, node string) {
			defer wg.Done()
			out, err := cc.opts.Cluster.On(ctx, node, cluster.ScriptListVMs)
			if err == nil {
				rs[i].vms, err = cluster.ParseVMs(out)
			}
			if err != nil {
				cc.noteConn(node, err)
			}
			rs[i].err = err
		}(i, m.FQDN)
	}
	wg.Wait()

	// Which VMs have a cluster role: one Get-ClusterGroup call.
	out, err := cc.opts.Cluster.Any(ctx, cluster.ScriptListVMGroups)
	if err != nil {
		return nil, fmt.Errorf("listing VM cluster groups: %w", err)
	}
	groups, err := cluster.ParseVMGroups(out)
	if err != nil {
		return nil, err
	}
	clusteredID := map[string]bool{}
	clusteredName := map[string]bool{}
	for _, g := range groups {
		if g.VMID != "" {
			clusteredID[strings.ToLower(g.VMID)] = true
		} else {
			clusteredName[strings.ToLower(g.Name)] = true
		}
	}

	seen := map[string][]string{}
	for i, r := range rs {
		node := strings.ToUpper(ups[i].Name)
		if r.err != nil {
			rep.Unreachable = append(rep.Unreachable, node)
			continue
		}
		for _, v := range r.vms {
			seen[v.Name] = append(seen[v.Name], node)
			f := VMFacts{
				Name: v.Name, ID: strings.ToLower(v.ID), Host: node, State: v.State,
				Generation: v.Generation, ProcessorCount: v.ProcessorCount,
				MemoryStartupBytes: v.MemoryStartupBytes, DynamicMemory: v.DynamicMemory,
				Notes:         v.Notes,
				Clustered:     clusteredID[strings.ToLower(v.ID)] || clusteredName[strings.ToLower(v.Name)],
				NICs:          []VMNICFacts{},
				HardDiskPaths: append([]string{}, v.Disks...),
			}
			for _, n := range v.NICs {
				f.NICs = append(f.NICs, VMNICFacts{Name: n.Name, SwitchName: n.SwitchName, MAC: cluster.ColonMAC(n.MAC), DynamicMAC: n.DynamicMAC, VlanID: n.VlanID})
			}
			rep.VMs = append(rep.VMs, f)
		}
	}
	var dupes []string
	for n, nodes := range seen {
		if len(nodes) > 1 {
			sort.Strings(nodes)
			dupes = append(dupes, fmt.Sprintf("%q on %s", n, strings.Join(nodes, ", ")))
		}
	}
	if len(dupes) > 0 {
		sort.Strings(dupes)
		return nil, fmt.Errorf("the same VM name is hosted on more than one cluster member: %s", strings.Join(dupes, "; "))
	}
	sort.Strings(rep.Unreachable)
	sort.Slice(rep.VMs, func(i, j int) bool { return rep.VMs[i].Name < rep.VMs[j].Name })
	return rep, nil
}

// ClusterGroups lists every cluster group with its preferred owners, sorted by
// name.
func (cc *ClusterClient) ClusterGroups(ctx context.Context) ([]cluster.GroupRow, error) {
	if err := cc.ready(ctx); err != nil {
		return nil, err
	}
	out, err := cc.opts.Cluster.Any(ctx, cluster.ScriptListGroups)
	if err != nil {
		return nil, err
	}
	gs, err := cluster.ParseGroups(out)
	if err != nil {
		return nil, err
	}
	sort.Slice(gs, func(i, j int) bool { return gs[i].Name < gs[j].Name })
	return gs, nil
}

// AffinityRules lists every cluster affinity rule, sorted by name.
func (cc *ClusterClient) AffinityRules(ctx context.Context) ([]cluster.AffinityRuleRow, error) {
	if err := cc.ready(ctx); err != nil {
		return nil, err
	}
	out, err := cc.opts.Cluster.Any(ctx, cluster.ScriptListAffinity)
	if err != nil {
		return nil, err
	}
	rs, err := cluster.ParseAffinityRules(out)
	if err != nil {
		return nil, err
	}
	sort.Slice(rs, func(i, j int) bool { return rs[i].Name < rs[j].Name })
	return rs, nil
}
