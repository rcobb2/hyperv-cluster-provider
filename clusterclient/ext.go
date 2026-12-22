package clusterclient

import (
	"context"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"

	"github.com/rcobb2/hyperv-cluster-provider/api"
	"github.com/rcobb2/hyperv-cluster-provider/cluster"
)

// Ext is what the cluster-only parts of the SDKv2 provider (machine instance
// cluster attributes, hyperv_vm_power, hyperv_nodes, hyperv_csvs, hyperv_switches) need on top
// of api.Client. *ClusterClient implements it; a provider in single-host mode
// does not, which is how those parts detect (and reject) single-host mode.
type Ext interface {
	api.Client

	// PlanCreation picks the creation host for a new VM (see ChooseNode) and
	// pins it so the following CreateVm lands there. Returns the short name.
	PlanCreation(ctx context.Context, vm string, preferred, avoid []string) (string, error)
	// AllocateMAC returns a free static MAC (12 upper-case hex) from the
	// pool of node (short name or FQDN).
	AllocateMAC(ctx context.Context, node, vm string) (string, error)
	// ReleaseMAC returns an unused allocation to the run's pool.
	ReleaseMAC(mac string)
	// HostOf returns the short name (upper case) of the node hosting vm.
	HostOf(ctx context.Context, vm string) (string, bool, error)

	ReadGroup(ctx context.Context, vm string) (*cluster.Group, error)
	EnsureRole(ctx context.Context, vm string) (string, error)
	RemoveRole(ctx context.Context, vm string) error
	SetOwners(ctx context.Context, vm string, owners []string) error
	SetPriority(ctx context.Context, vm, priority string) error

	ReadProcessorMode(ctx context.Context, vm string) (string, error)
	SetProcessorMode(ctx context.Context, vm, mode string) error

	PowerState(ctx context.Context, vm string) (state string, found bool, err error)
	StartVM(ctx context.Context, vm string) error
	StopVM(ctx context.Context, vm string, shutdownTimeoutSeconds int) error

	// VhdAttachments lists the VMs on every Up member that have the disk at
	// path attached. An Up member that cannot be read is an error.
	VhdAttachments(ctx context.Context, path string) ([]cluster.VhdAttachment, error)

	Nodes(ctx context.Context) ([]NodeFacts, []string, error)
	CSVs(ctx context.Context) ([]cluster.CSV, error)
	Switches(ctx context.Context, names []string) (*SwitchReport, error)
}

var _ Ext = (*ClusterClient)(nil)

// NodeFacts is one row of the hyperv_nodes data source.
type NodeFacts struct {
	Name                 string // short name, as Get-ClusterNode reports it
	State                string
	MemoryTotalBytes     int64
	MemoryAvailableBytes int64
	LogicalProcessors    int
	Known                bool // capacity was read
}

type extState struct {
	mu      sync.Mutex
	planned map[string]string // vm -> creation node FQDN

	macMu    sync.Mutex
	macAlloc *MacAllocator
	pools    map[string]cluster.MacPool // node FQDN -> pool
}

func (cc *ClusterClient) memberFor(node string) (cluster.Member, error) {
	for _, m := range cc.opts.Members.All {
		if strings.EqualFold(m.FQDN, node) || strings.EqualFold(m.Name, node) {
			return m, nil
		}
	}
	return cluster.Member{}, fmt.Errorf("%q is not a usable cluster member", node)
}

func (cc *ClusterClient) shortName(fqdn string) string {
	if m, err := cc.memberFor(fqdn); err == nil {
		return strings.ToUpper(m.Name)
	}
	return strings.ToUpper(strings.SplitN(fqdn, ".", 2)[0])
}

// candidates are the Up, not-known-dead members, in member order.
func (cc *ClusterClient) candidates() []cluster.Member {
	var out []cluster.Member
	for _, m := range cc.opts.Members.All {
		if m.Up && !cc.opts.Cluster.IsDead(m.FQDN) {
			out = append(out, m)
		}
	}
	return out
}

// ---- placement ------------------------------------------------------------

// PlanCreation implements Ext.
func (cc *ClusterClient) PlanCreation(ctx context.Context, vm string, preferred, avoid []string) (string, error) {
	if err := cc.ready(ctx); err != nil {
		return "", err
	}
	avoidNodes := map[string]bool{}
	for _, peer := range avoid {
		node, err := cc.owner(ctx, peer)
		var nf *VMNotFoundError
		if errors.As(err, &nf) {
			continue // the peer does not exist (yet): nothing to avoid
		}
		if err != nil {
			return "", fmt.Errorf("avoid_hosts_of: locating %q: %w", peer, err)
		}
		avoidNodes[cc.shortName(node)] = true
	}
	var cands []string
	for _, m := range cc.candidates() {
		cands = append(cands, m.Name)
	}
	choice, ok := ChooseNode(vm, preferred, cands, avoidNodes)
	if !ok {
		return "", errors.New("no reachable Up cluster member to create the VM on")
	}
	m, err := cc.memberFor(choice.Node)
	if err != nil {
		return "", err
	}
	cc.ext.mu.Lock()
	if cc.ext.planned == nil {
		cc.ext.planned = map[string]string{}
	}
	cc.ext.planned[vm] = m.FQDN
	cc.ext.mu.Unlock()
	return strings.ToUpper(m.Name), nil
}

func (cc *ClusterClient) plannedNode(vm string) (string, bool) {
	cc.ext.mu.Lock()
	defer cc.ext.mu.Unlock()
	n, ok := cc.ext.planned[vm]
	return n, ok
}

func (cc *ClusterClient) clearPlanned(vm string) {
	cc.ext.mu.Lock()
	delete(cc.ext.planned, vm)
	cc.ext.mu.Unlock()
}

// ---- MAC allocation ---------------------------------------------------------

// macAllocator scans every Up member once per run. Any Up member that cannot
// be scanned is an error: its VMs' MACs are unknown, so a "free" MAC could be
// a duplicate (same principle as VM absence).
func (cc *ClusterClient) macAllocator(ctx context.Context) (*MacAllocator, error) {
	cc.ext.macMu.Lock()
	defer cc.ext.macMu.Unlock()
	if cc.ext.macAlloc != nil {
		return cc.ext.macAlloc, nil
	}
	var problems []string
	for _, m := range cc.opts.Members.Unusable {
		if m.Up {
			problems = append(problems, m.FQDN+" (skipped: no tls_fingerprints pin)")
		}
	}
	type res struct {
		macs []string
		err  error
	}
	var ups []cluster.Member
	for _, m := range cc.opts.Members.All {
		if m.Up {
			ups = append(ups, m)
		}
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
			out, err := cc.opts.Cluster.On(ctx, node, cluster.ScriptNodeMACs)
			if err == nil {
				rs[i].macs, err = cluster.ParseMACList(out)
			}
			cc.noteConn(node, err)
			rs[i].err = err
		}(i, m.FQDN)
	}
	wg.Wait()
	var all []string
	for i, r := range rs {
		if r.err != nil {
			problems = append(problems, fmt.Sprintf("%s (%v)", ups[i].FQDN, r.err))
			continue
		}
		all = append(all, r.macs...)
	}
	if len(problems) > 0 {
		return nil, fmt.Errorf("cannot allocate a static MAC address because the NICs on these Up cluster members could not be listed, so a free MAC cannot be guaranteed: %s", strings.Join(problems, "; "))
	}
	cc.ext.macAlloc = NewMacAllocator(all)
	return cc.ext.macAlloc, nil
}

func (cc *ClusterClient) macPool(ctx context.Context, node string) (cluster.MacPool, error) {
	cc.ext.macMu.Lock()
	if p, ok := cc.ext.pools[node]; ok {
		cc.ext.macMu.Unlock()
		return p, nil
	}
	cc.ext.macMu.Unlock()
	out, err := cc.opts.Cluster.On(ctx, node, cluster.ScriptMacPool)
	cc.noteConn(node, err)
	if err != nil {
		return cluster.MacPool{}, fmt.Errorf("reading the MAC pool of %s: %w", node, err)
	}
	p, err := cluster.ParseMacPool(out)
	if err != nil {
		return cluster.MacPool{}, err
	}
	cc.ext.macMu.Lock()
	if cc.ext.pools == nil {
		cc.ext.pools = map[string]cluster.MacPool{}
	}
	cc.ext.pools[node] = p
	cc.ext.macMu.Unlock()
	return p, nil
}

// AllocateMAC implements Ext.
func (cc *ClusterClient) AllocateMAC(ctx context.Context, node, vm string) (string, error) {
	if err := cc.ready(ctx); err != nil {
		return "", err
	}
	m, err := cc.memberFor(node)
	if err != nil {
		return "", err
	}
	pool, err := cc.macPool(ctx, m.FQDN)
	if err != nil {
		return "", err
	}
	alloc, err := cc.macAllocator(ctx)
	if err != nil {
		return "", err
	}
	return alloc.Allocate(vm, pool)
}

// ReleaseMAC implements Ext.
func (cc *ClusterClient) ReleaseMAC(mac string) {
	cc.ext.macMu.Lock()
	a := cc.ext.macAlloc
	cc.ext.macMu.Unlock()
	if a != nil {
		a.Release(mac)
	}
}

// ---- owner-run scripts ------------------------------------------------------

// HostOf implements Ext.
func (cc *ClusterClient) HostOf(ctx context.Context, vm string) (string, bool, error) {
	if err := cc.ready(ctx); err != nil {
		return "", false, err
	}
	node, err := cc.owner(ctx, vm)
	var nf *VMNotFoundError
	if errors.As(err, &nf) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return cc.shortName(node), true, nil
}

// onOwner runs script on the node hosting vm; a "VM not found" answer
// triggers one rescan and one retry, as for api.Client calls.
func (cc *ClusterClient) onOwner(ctx context.Context, vm, script string) (string, error) {
	gen0 := cc.generation()
	node, err := cc.ownerSince(ctx, vm, gen0, false)
	if err != nil {
		return "", err
	}
	out, err := cc.opts.Cluster.On(ctx, node, script)
	if err == nil {
		return out, nil
	}
	cc.noteConn(node, err)
	if !isVMNotFound(err) {
		return "", err
	}
	cc.forget(vm)
	node2, err2 := cc.ownerSince(ctx, vm, gen0, true)
	if err2 != nil || node2 == node {
		return "", err
	}
	out, err = cc.opts.Cluster.On(ctx, node2, script)
	cc.noteConn(node2, err)
	return out, err
}

// ReadGroup implements Ext (Exists=false when the VM has no cluster role).
func (cc *ClusterClient) ReadGroup(ctx context.Context, vm string) (*cluster.Group, error) {
	if err := cc.ready(ctx); err != nil {
		return nil, err
	}
	script, err := cluster.ScriptReadGroup(vm)
	if err != nil {
		return nil, err
	}
	out, err := cc.opts.Cluster.Any(ctx, script)
	if err != nil {
		return nil, err
	}
	return cluster.ParseGroup(out)
}

// EnsureRole implements Ext: Add-ClusterVirtualMachineRole on the node that
// hosts the VM, via the same ensure script as the hyperv_vm_role resource
// (a CLIXML warning with exit 0 counts as success, see StderrIsError).
func (cc *ClusterClient) EnsureRole(ctx context.Context, vm string) (string, error) {
	if err := cc.ready(ctx); err != nil {
		return "", err
	}
	idScript, err := cluster.ScriptVMID(vm)
	if err != nil {
		return "", err
	}
	out, err := cc.onOwner(ctx, vm, idScript)
	if err != nil {
		return "", err
	}
	var idr struct {
		ID string `json:"id"`
	}
	if err := cluster.ParseJSON(out, &idr); err != nil {
		return "", err
	}
	script, err := cluster.ScriptEnsureVMRole(vm, idr.ID)
	if err != nil {
		return "", err
	}
	out, err = cc.onOwner(ctx, vm, script)
	if err != nil {
		return "", err
	}
	var r struct {
		Action string `json:"action"`
	}
	if err := cluster.ParseJSON(out, &r); err != nil {
		return "", err
	}
	return r.Action, nil
}

// RemoveRole implements Ext: Remove-ClusterGroup -RemoveResources -Force if the
// group exists (the VM itself is untouched).
// The VM's ID comes from the inventory; if the VM is not found there is no
// role of ours to remove (a same-named group would belong to another VM).
func (cc *ClusterClient) RemoveRole(ctx context.Context, vm string) error {
	if err := cc.ready(ctx); err != nil {
		return err
	}
	if _, err := cc.owner(ctx, vm); err != nil {
		if isVMNotFound(err) {
			return nil
		}
		return err
	}
	cc.mu.Lock()
	id := cc.ids[vm]
	cc.mu.Unlock()
	if id == "" {
		return fmt.Errorf("VM %q has no ID in the cluster inventory; not removing its cluster role", vm)
	}
	return cc.opts.Cluster.RemoveVMRole(ctx, vm, id)
}

// SetOwners implements Ext; an empty list clears the preferred owners
// (Set-ClusterOwnerNode -Owners ”, the only form the cluster accepts).
func (cc *ClusterClient) SetOwners(ctx context.Context, vm string, owners []string) error {
	if err := cc.ready(ctx); err != nil {
		return err
	}
	if len(owners) == 0 {
		return cc.opts.Cluster.ResetOwners(ctx, vm)
	}
	_, err := cc.opts.Cluster.SetOwners(ctx, vm, owners)
	return err
}

// SetPriority implements Ext.
func (cc *ClusterClient) SetPriority(ctx context.Context, vm, priority string) error {
	if err := cc.ready(ctx); err != nil {
		return err
	}
	p, ok := cluster.ClusterPriorities[priority]
	if !ok {
		return fmt.Errorf("invalid cluster_priority %q", priority)
	}
	script, err := cluster.ScriptSetPriority(vm, p)
	if err != nil {
		return err
	}
	_, err = cc.opts.Cluster.Any(ctx, script)
	return err
}

// ReadProcessorMode implements Ext.
func (cc *ClusterClient) ReadProcessorMode(ctx context.Context, vm string) (string, error) {
	if err := cc.ready(ctx); err != nil {
		return "", err
	}
	script, err := cluster.ScriptReadProcessorMode(vm)
	if err != nil {
		return "", err
	}
	out, err := cc.onOwner(ctx, vm, script)
	if err != nil {
		return "", err
	}
	var r struct {
		Mode string `json:"mode"`
	}
	if err := cluster.ParseJSON(out, &r); err != nil {
		return "", err
	}
	return r.Mode, nil
}

// SetProcessorMode implements Ext.
func (cc *ClusterClient) SetProcessorMode(ctx context.Context, vm, mode string) error {
	if err := cc.ready(ctx); err != nil {
		return err
	}
	script, err := cluster.ScriptSetProcessorMode(vm, mode)
	if err != nil {
		return err
	}
	_, err = cc.onOwner(ctx, vm, script)
	return err
}

// PowerState implements Ext.
func (cc *ClusterClient) PowerState(ctx context.Context, vm string) (string, bool, error) {
	if err := cc.ready(ctx); err != nil {
		return "", false, err
	}
	script, err := cluster.ScriptVMState(vm)
	if err != nil {
		return "", false, err
	}
	out, err := cc.onOwner(ctx, vm, script)
	var nf *VMNotFoundError
	if errors.As(err, &nf) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	var r struct {
		Found bool   `json:"found"`
		State string `json:"state"`
	}
	if err := cluster.ParseJSON(out, &r); err != nil {
		return "", false, err
	}
	return r.State, r.Found, nil
}

// StartVM implements Ext (Start-VM on the owner node).
func (cc *ClusterClient) StartVM(ctx context.Context, vm string) error {
	if err := cc.ready(ctx); err != nil {
		return err
	}
	script, err := cluster.ScriptStartVM(vm)
	if err != nil {
		return err
	}
	_, err = cc.onOwner(ctx, vm, script)
	return err
}

// StopVM implements Ext: graceful Stop-VM, then -TurnOff after the timeout.
func (cc *ClusterClient) StopVM(ctx context.Context, vm string, timeout int) error {
	if err := cc.ready(ctx); err != nil {
		return err
	}
	script, err := cluster.ScriptStopVM(vm, timeout)
	if err != nil {
		return err
	}
	out, err := cc.onOwner(ctx, vm, script)
	if err != nil {
		return err
	}
	var r struct {
		TurnedOff bool `json:"turned_off"`
	}
	if cluster.ParseJSON(out, &r) == nil && r.TurnedOff {
		log.Printf("[WARN][hyperv] %s did not shut down within %ds; it was turned off", vm, timeout)
	}
	return nil
}

// ---- data sources -----------------------------------------------------------

// Nodes implements Ext. Membership and State come from Get-ClusterNode; memory
// and processors from each Up, reachable member in parallel. Members that
// cannot be read are still listed (State as reported, zero capacity) and
// explained in the returned warnings.
func (cc *ClusterClient) Nodes(ctx context.Context) ([]NodeFacts, []string, error) {
	if err := cc.ready(ctx); err != nil {
		return nil, nil, err
	}
	out, err := cc.opts.Cluster.Any(ctx, cluster.ScriptListNodes)
	if err != nil {
		return nil, nil, err
	}
	states, err := cluster.ParseNodeStates(out)
	if err != nil {
		return nil, nil, err
	}
	facts := make([]NodeFacts, len(states))
	warns := make([]string, len(states))
	var wg sync.WaitGroup
	for i, s := range states {
		facts[i] = NodeFacts{Name: s.Name, State: s.State}
		m, err := cc.memberFor(s.Name)
		switch {
		case err != nil:
			warns[i] = fmt.Sprintf("node %s: capacity unknown (no usable connection: skipped for a missing tls_fingerprints pin)", s.Name)
		case !strings.EqualFold(s.State, "Up"):
			warns[i] = fmt.Sprintf("node %s: state %s, capacity not read", s.Name, s.State)
		case cc.opts.Cluster.IsDead(m.FQDN):
			warns[i] = fmt.Sprintf("node %s: unreachable earlier in this run, capacity unknown", s.Name)
		default:
			wg.Add(1)
			go func(i int, node string) {
				defer wg.Done()
				o, err := cc.opts.Cluster.On(ctx, node, cluster.ScriptNodeInfo)
				var info cluster.NodeInfo
				if err == nil {
					info, err = cluster.ParseNodeInfo(o)
				}
				if err != nil {
					cc.noteConn(node, err)
					warns[i] = fmt.Sprintf("node %s: capacity unknown (%v)", facts[i].Name, err)
					return
				}
				facts[i].MemoryTotalBytes = info.MemoryTotalBytes
				facts[i].MemoryAvailableBytes = info.MemoryAvailableBytes
				facts[i].LogicalProcessors = info.LogicalProcessors
				facts[i].Known = true
			}(i, m.FQDN)
		}
	}
	wg.Wait()
	var ws []string
	for _, w := range warns {
		if w != "" {
			ws = append(ws, w)
		}
	}
	sort.Slice(facts, func(i, j int) bool { return strings.ToUpper(facts[i].Name) < strings.ToUpper(facts[j].Name) })
	return facts, ws, nil
}

// CSVs implements Ext.
func (cc *ClusterClient) CSVs(ctx context.Context) ([]cluster.CSV, error) {
	if err := cc.ready(ctx); err != nil {
		return nil, err
	}
	out, err := cc.opts.Cluster.Any(ctx, cluster.ScriptListCSVs)
	if err != nil {
		return nil, err
	}
	return cluster.ParseCSVs(out)
}

// SwitchRow is one switch as one node reports it.
type SwitchRow struct {
	Node string // short name, upper case
	cluster.Switch
}

// SwitchMissing lists the queried (Up, reachable) nodes lacking a switch.
type SwitchMissing struct {
	Name         string
	NodesMissing []string
}

// SwitchReport is the result of Switches.
type SwitchReport struct {
	Rows        []SwitchRow     // sorted by name, then node
	Missing     []SwitchMissing // sorted by name
	Unreachable []string        // Up members that could not be queried, sorted
}

// Switches implements Ext. Every Up member is queried locally, in parallel.
// names (case-insensitive) limits the report to those switch names; empty
// means every switch seen. A switch is missing on a node when that node was
// queried and does not have it; Down members are not counted, and Up members
// that cannot be queried are returned in Unreachable instead.
func (cc *ClusterClient) Switches(ctx context.Context, names []string) (*SwitchReport, error) {
	if err := cc.ready(ctx); err != nil {
		return nil, err
	}
	var ups []cluster.Member
	rep := &SwitchReport{}
	for _, m := range cc.opts.Members.All {
		if m.Up {
			ups = append(ups, m)
		}
	}
	for _, m := range cc.opts.Members.Unusable {
		if m.Up {
			rep.Unreachable = append(rep.Unreachable, strings.ToUpper(m.Name))
		}
	}
	type res struct {
		sw  []cluster.Switch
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
			out, err := cc.opts.Cluster.On(ctx, node, cluster.ScriptListSwitches)
			if err == nil {
				rs[i].sw, err = cluster.ParseSwitches(out)
			}
			if err != nil {
				cc.noteConn(node, err)
			}
			rs[i].err = err
		}(i, m.FQDN)
	}
	wg.Wait()

	want := map[string]bool{}
	display := map[string]string{} // lower-case name -> display name
	for _, n := range names {
		want[strings.ToLower(n)] = true
		if _, ok := display[strings.ToLower(n)]; !ok {
			display[strings.ToLower(n)] = n
		}
	}
	has := map[string]map[string]bool{} // lower-case name -> node -> present
	var queried []string
	for i, r := range rs {
		node := strings.ToUpper(ups[i].Name)
		if r.err != nil {
			rep.Unreachable = append(rep.Unreachable, node)
			continue
		}
		queried = append(queried, node)
		for _, s := range r.sw {
			k := strings.ToLower(s.Name)
			if len(want) > 0 && !want[k] {
				continue
			}
			if _, ok := display[k]; !ok {
				display[k] = s.Name
			}
			if has[k] == nil {
				has[k] = map[string]bool{}
			}
			has[k][node] = true
			rep.Rows = append(rep.Rows, SwitchRow{Node: node, Switch: s})
		}
	}
	sort.Strings(rep.Unreachable)
	sort.Slice(rep.Rows, func(i, j int) bool {
		a, b := rep.Rows[i], rep.Rows[j]
		if la, lb := strings.ToLower(a.Name), strings.ToLower(b.Name); la != lb {
			return la < lb
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return a.Node < b.Node
	})
	keys := make([]string, 0, len(display))
	for k := range display {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		var miss []string
		for _, n := range queried {
			if !has[k][n] {
				miss = append(miss, n)
			}
		}
		if len(miss) > 0 {
			sort.Strings(miss)
			rep.Missing = append(rep.Missing, SwitchMissing{Name: display[k], NodesMissing: miss})
		}
	}
	return rep, nil
}
