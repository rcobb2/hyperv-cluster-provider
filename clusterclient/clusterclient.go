// Package clusterclient implements api.Client over a Hyper-V failover
// cluster. Upstream resources address VMs by name, VHDs by path and switches
// by name; ClusterClient routes each call to the member node that must run it
// (the node currently hosting the VM, any reachable node for CSV paths, every
// node for switch reads). It lives under internal/ (not api/) because it is
// ours, not upstream's: api/ keeps the upstream interface and implementation.
//
// Every api.Client method is routed explicitly (methods.go, kinds in
// routingKinds); nothing embeds a default single-node client.
package clusterclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"reflect"
	"sort"
	"strings"
	"sync"

	"github.com/rcobb2/hyperv-cluster-provider/api"
	"github.com/rcobb2/hyperv-cluster-provider/cluster"
)

var _ api.Client = (*ClusterClient)(nil)

type routeKind string

const (
	kindOwner       routeKind = "owner"        // node hosting the VM (vmName first arg)
	kindGetvm       routeKind = "owner-absent" // as owner; absent VM -> empty result, like upstream
	kindDelete      routeKind = "owner-delete" // as owner; absent VM -> success, cache entry dropped
	kindInventory   routeKind = "inventory"    // answered from the per-run inventory
	kindCreate      routeKind = "create"       // creation-node hook
	kindAny         routeKind = "any"          // any reachable member
	kindVhdSource   routeKind = "any-or-owner" // owner of sourceVm when set, else any
	kindPure        routeKind = "pure"         // no remote call
	kindSwitchRead  routeKind = "all-compare"  // every member, must agree
	kindSwitchWrite routeKind = "unsupported"  // error in cluster mode
)

// Options wires a ClusterClient.
type Options struct {
	// Cluster supplies the per-run dead-node cache and runs the inventory
	// scripts (without -Cluster).
	Cluster *cluster.Cluster
	// Members are the discovered, pinned members in cluster order.
	Members *cluster.Members
	// Clients holds one api.Client per member, keyed by member FQDN, each
	// bound to that node (inline executor).
	Clients map[string]api.Client
	// CreationNode chooses the node for CreateVm. Nil means the first
	// reachable Up member in order (see creationNode).
	CreationNode func(ctx context.Context, vmName string) (string, error)
}

// ClusterClient implements api.Client by routing to member nodes.
type ClusterClient struct {
	opts Options

	// Lazy connect: when init is set, opts is filled by the first call that
	// needs a host (ready); until then no host has been contacted.
	init     func(ctx context.Context) (Options, []string, error)
	initOnce sync.Once
	initErr  error
	warnMu   sync.Mutex
	warnings []string // discovery warnings not yet handed out by TakeWarnings

	scanMu sync.Mutex // serialises inventory scans

	mu       sync.Mutex
	gen      int // bumped by every completed scan
	owners   map[string]string
	ids      map[string]string // VM name -> VM ID from the inventory
	dupes    map[string][]string
	blocking []string // Up members the last scan could not read

	ext extState // step-4 state (placement pins, MAC allocator)

	anyMu  sync.Mutex
	anyCur string // last node that served an "any" call (keeps ISO upload+create on one node)
}

// New validates opts and returns the client.
func New(opts Options) (*ClusterClient, error) {
	if opts.Cluster == nil || opts.Members == nil || len(opts.Members.All) == 0 {
		return nil, errors.New("clusterclient: cluster and at least one member are required")
	}
	for _, m := range opts.Members.All {
		if opts.Clients[m.FQDN] == nil {
			return nil, fmt.Errorf("clusterclient: no client for member %s", m.FQDN)
		}
	}
	return &ClusterClient{opts: opts, owners: map[string]string{}, dupes: map[string][]string{}}, nil
}

// NewLazy returns a client that contacts no host until the first operation
// that needs one. init (member discovery and per-member client setup) then runs
// exactly once; its error is cached and returned to every caller, and its
// warnings are logged at WARN and kept for TakeWarnings.
func NewLazy(init func(ctx context.Context) (Options, []string, error)) *ClusterClient {
	return &ClusterClient{init: init, owners: map[string]string{}, dupes: map[string][]string{}}
}

// ready runs the lazy initialisation (a no-op for clients built with New).
// Discovery is not tied to the first caller's cancellation: its result is
// shared by every later caller.
func (cc *ClusterClient) ready(ctx context.Context) error {
	if cc.init == nil {
		return nil
	}
	cc.initOnce.Do(func() {
		opts, warns, err := cc.init(context.WithoutCancel(ctx))
		if err == nil {
			var v *ClusterClient
			if v, err = New(opts); err == nil {
				cc.opts = v.opts
			}
		}
		if err != nil {
			cc.initErr = fmt.Errorf("cluster discovery: %w", err)
			return
		}
		for _, w := range warns {
			log.Printf("[WARN][hyperv] %s", w)
		}
		cc.warnMu.Lock()
		cc.warnings = append(cc.warnings, warns...)
		cc.warnMu.Unlock()
	})
	return cc.initErr
}

// TakeWarnings returns the discovery warnings not yet reported and clears them,
// so the provider can attach them once to the operation that triggered discovery.
func (cc *ClusterClient) TakeWarnings() []string {
	cc.warnMu.Lock()
	defer cc.warnMu.Unlock()
	w := cc.warnings
	cc.warnings = nil
	return w
}

// NodeClient returns the api.Client bound to one member (for tests/diagnostics).
func (cc *ClusterClient) NodeClient(node string) api.Client {
	if cc.ready(context.Background()) != nil {
		return nil
	}
	return cc.opts.Clients[node]
}

// Members returns the discovered membership (nil if discovery failed).
func (cc *ClusterClient) Members() *cluster.Members {
	if cc.ready(context.Background()) != nil {
		return nil
	}
	return cc.opts.Members
}

// ---- errors --------------------------------------------------------------

// VMNotFoundError means the VM is on no scanned member.
type VMNotFoundError struct{ Name string }

func (e *VMNotFoundError) Error() string {
	return fmt.Sprintf("VM %q not found on any cluster node", e.Name)
}

func isVMNotFound(err error) bool {
	var nf *VMNotFoundError
	if errors.As(err, &nf) {
		return true
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "unable to find a virtual machine") || strings.Contains(s, "vm does not exist")
}

func errSwitchWrite(method string) error {
	return fmt.Errorf("managing virtual switches is not supported in cluster mode (%s)", method)
}

// ---- inventory -----------------------------------------------------------

// ScriptInventory lists the VMs hosted by the node it runs on.
const ScriptInventory = "$ErrorActionPreference='Stop';$ProgressPreference='SilentlyContinue'\n" +
	"ConvertTo-Json -Compress -InputObject @(Get-VM | Select-Object Name, @{n='Id';e={[string]$_.Id}})"

type nodeScan struct {
	node string
	vms  []struct{ Name, Id string }
	err  error
}

// scan queries every member in parallel and replaces the cache.
func (cc *ClusterClient) scan(ctx context.Context) {
	members := cc.opts.Members.All
	res := make([]nodeScan, len(members))
	var wg sync.WaitGroup
	for i, m := range members {
		res[i].node = m.FQDN
		if cc.opts.Cluster.IsDead(m.FQDN) {
			res[i].err = errors.New("unreachable earlier in this run")
			continue
		}
		wg.Add(1)
		go func(i int, node string) {
			defer wg.Done()
			out, err := cc.opts.Cluster.On(ctx, node, ScriptInventory)
			if err == nil {
				var raw json.RawMessage
				if err = cluster.ParseJSON(out, &raw); err == nil {
					if len(raw) > 0 && raw[0] == '{' {
						raw = append(append([]byte("["), raw...), ']')
					}
					err = json.Unmarshal(raw, &res[i].vms)
				}
			}
			if err != nil {
				if cluster.IsConnError(err) {
					cc.opts.Cluster.MarkDead(node)
				}
				res[i].err = err
			}
		}(i, m.FQDN)
	}
	wg.Wait()

	owners := map[string]string{}
	ids := map[string]string{}
	seen := map[string][]string{}
	var blocking []string
	for _, m := range cc.opts.Members.Unusable {
		if m.Up {
			blocking = append(blocking, m.FQDN+" (skipped: no tls_fingerprints pin)")
		}
	}
	for i, r := range res {
		if r.err != nil {
			if members[i].Up { // a Down node's VMs run elsewhere; an Up node we cannot read could hide one
				blocking = append(blocking, fmt.Sprintf("%s (%v)", r.node, r.err))
			}
			continue
		}
		for _, v := range r.vms {
			seen[v.Name] = append(seen[v.Name], r.node)
			owners[v.Name] = r.node
			ids[v.Name] = v.Id
		}
	}
	dupes := map[string][]string{}
	for n, nodes := range seen {
		if len(nodes) > 1 {
			dupes[n] = nodes
		}
	}
	cc.mu.Lock()
	cc.owners, cc.ids, cc.dupes, cc.blocking = owners, ids, dupes, blocking
	cc.gen++
	cc.mu.Unlock()
}

// lookup reads the cache: (node, true, nil) hit; ("", false, err) duplicate.
func (cc *ClusterClient) lookup(name string) (string, bool, error) {
	cc.mu.Lock()
	defer cc.mu.Unlock()
	if d := cc.dupes[name]; len(d) > 1 {
		return "", true, fmt.Errorf("VM %q exists on more than one cluster node: %s", name, strings.Join(d, " and "))
	}
	n, ok := cc.owners[name]
	return n, ok, nil
}

func (cc *ClusterClient) generation() int {
	cc.mu.Lock()
	defer cc.mu.Unlock()
	return cc.gen
}

// owner returns the node hosting vm. A cache miss triggers one scan (shared
// with concurrent callers); still missing -> VMNotFoundError.
func (cc *ClusterClient) owner(ctx context.Context, vm string) (string, error) {
	return cc.ownerSince(ctx, vm, cc.generation(), false)
}

// ownerSince is owner with an explicit generation: if no scan has completed
// since gen0 (or force is set for a stale hit) it rescans once.
func (cc *ClusterClient) ownerSince(ctx context.Context, vm string, gen0 int, rescan bool) (string, error) {
	if !rescan {
		if n, ok, err := cc.lookup(vm); ok || err != nil {
			return n, err
		}
	}
	cc.scanMu.Lock()
	defer cc.scanMu.Unlock()
	if cc.generation() == gen0 { // nobody refreshed while we waited
		cc.scan(ctx)
	}
	n, ok, err := cc.lookup(vm)
	if err != nil {
		return "", err
	}
	if ok {
		return n, nil
	}
	cc.mu.Lock()
	blocking := append([]string(nil), cc.blocking...)
	cc.mu.Unlock()
	if len(blocking) > 0 {
		return "", fmt.Errorf("VM %q not found, but cluster members could not be read, so it may be on one of them: %s", vm, strings.Join(blocking, "; "))
	}
	return "", &VMNotFoundError{Name: vm}
}

func (cc *ClusterClient) forget(vm string) {
	cc.mu.Lock()
	delete(cc.owners, vm)
	cc.mu.Unlock()
}

func (cc *ClusterClient) remember(vm, node string) {
	cc.mu.Lock()
	cc.owners[vm] = node
	cc.mu.Unlock()
}

func (cc *ClusterClient) clientFor(node string) (api.Client, error) {
	if c := cc.opts.Clients[node]; c != nil {
		return c, nil
	}
	return nil, fmt.Errorf("no client for node %q", node)
}

func (cc *ClusterClient) noteConn(node string, err error) {
	if err != nil && cluster.IsConnError(err) {
		log.Printf("[WARN][hyperv] %s marked unreachable for this run: %v", node, err)
		cc.opts.Cluster.MarkDead(node)
	}
}

// ---- routing helpers -----------------------------------------------------

func routeVM[T any](cc *ClusterClient, ctx context.Context, vm string, fn func(api.Client) (T, error)) (T, error) {
	var zero T
	if err := cc.ready(ctx); err != nil {
		return zero, err
	}
	gen0 := cc.generation()
	node, err := cc.ownerSince(ctx, vm, gen0, false)
	if err != nil {
		return zero, err
	}
	nc, err := cc.clientFor(node)
	if err != nil {
		return zero, err
	}
	out, err := fn(nc)
	if err == nil {
		return out, nil
	}
	cc.noteConn(node, err)
	if !isVMNotFound(err) {
		return zero, err
	}
	// The VM moved since the inventory: rescan once, retry once.
	cc.forget(vm)
	node2, err2 := cc.ownerSince(ctx, vm, gen0, true)
	if err2 != nil || node2 == node {
		return zero, err
	}
	nc2, err2 := cc.clientFor(node2)
	if err2 != nil {
		return zero, err2
	}
	out, err = fn(nc2)
	cc.noteConn(node2, err)
	return out, err
}

func routeVMErr(cc *ClusterClient, ctx context.Context, vm string, fn func(api.Client) error) error {
	_, err := routeVM(cc, ctx, vm, func(nc api.Client) (struct{}, error) { return struct{}{}, fn(nc) })
	return err
}

// routeVMEmptyOK mirrors upstream's Get* behaviour for an absent VM: an empty
// result and no error, which Read treats as "gone".
func routeVMEmptyOK[T any](cc *ClusterClient, ctx context.Context, vm string, fn func(api.Client) (T, error)) (T, error) {
	out, err := routeVM(cc, ctx, vm, fn)
	var nf *VMNotFoundError
	if errors.As(err, &nf) {
		var zero T
		return zero, nil
	}
	return out, err
}

func routeDelete(cc *ClusterClient, ctx context.Context, vm string, fn func(api.Client) error) error {
	err := routeVMErr(cc, ctx, vm, fn)
	var nf *VMNotFoundError
	if errors.As(err, &nf) {
		return nil // already gone
	}
	if err == nil {
		cc.forget(vm)
	}
	return err
}

func (cc *ClusterClient) vmExists(ctx context.Context, vm string) (api.VmExists, error) {
	if err := cc.ready(ctx); err != nil {
		return api.VmExists{}, err
	}
	_, err := cc.owner(ctx, vm)
	var nf *VMNotFoundError
	if errors.As(err, &nf) {
		return api.VmExists{Exists: false}, nil
	}
	if err != nil {
		return api.VmExists{}, err
	}
	return api.VmExists{Exists: true}, nil
}

// creationNode is the CreateVm hook. Precedence: Options.CreationNode (tests,
// embedders), then the node pinned by PlanCreation (preferred_owners /
// avoid_hosts_of), then the same placement with no preferences: the stable
// name hash over the Up, reachable members.
func (cc *ClusterClient) creationNode(ctx context.Context, vm string) (string, error) {
	if cc.opts.CreationNode != nil {
		return cc.opts.CreationNode(ctx, vm)
	}
	if n, ok := cc.plannedNode(vm); ok {
		if !cc.opts.Cluster.IsDead(n) {
			return n, nil
		}
		cc.clearPlanned(vm)
	}
	var cands []string
	for _, m := range cc.candidates() {
		cands = append(cands, m.Name)
	}
	choice, ok := ChooseNode(vm, nil, cands, nil)
	if !ok {
		return "", errors.New("no reachable Up cluster member to create the VM on")
	}
	m, err := cc.memberFor(choice.Node)
	if err != nil {
		return "", err
	}
	return m.FQDN, nil
}

// routeCreate runs create on the creation node and records the new owner. It
// never retries on another node: creation is not idempotent.
func routeCreate(cc *ClusterClient, ctx context.Context, vm string, fn func(api.Client) error) error {
	if err := cc.ready(ctx); err != nil {
		return err
	}
	node, err := cc.creationNode(ctx, vm)
	if err != nil {
		return err
	}
	nc, err := cc.clientFor(node)
	if err != nil {
		return err
	}
	if err := fn(nc); err != nil {
		cc.noteConn(node, err)
		return err
	}
	cc.remember(vm, node)
	cc.clearPlanned(vm)
	return nil
}

// anyNodes lists candidates for "any reachable member": the last node that
// worked first, then Up members in order (all members if none are Up).
func (cc *ClusterClient) anyNodes() []string {
	cc.anyMu.Lock()
	cur := cc.anyCur
	cc.anyMu.Unlock()
	cands := cc.opts.Members.UpNodes()
	if len(cands) == 0 {
		cands = cc.opts.Members.Reachable()
	}
	out := make([]string, 0, len(cands))
	if cur != "" && !cc.opts.Cluster.IsDead(cur) {
		out = append(out, cur)
	}
	for _, n := range cands {
		if n != cur && !cc.opts.Cluster.IsDead(n) {
			out = append(out, n)
		}
	}
	return out
}

// routeAny: VHD and ISO calls act on CSV/shared paths, so any reachable
// member will do. Connection errors move on to the next node; script errors
// return. (ISO upload/RemoteFile* keep upstream's file-transfer mechanism, the
// only place uploads remain.)
func routeAny[T any](cc *ClusterClient, ctx context.Context, fn func(api.Client) (T, error)) (T, error) {
	var zero T
	if err := cc.ready(ctx); err != nil {
		return zero, err
	}
	var errs []string
	for _, n := range cc.anyNodes() {
		if err := ctx.Err(); err != nil {
			return zero, err
		}
		nc, err := cc.clientFor(n)
		if err != nil {
			return zero, err
		}
		out, err := fn(nc)
		if err == nil || !cluster.IsConnError(err) {
			if err == nil {
				cc.anyMu.Lock()
				cc.anyCur = n
				cc.anyMu.Unlock()
			}
			return out, err
		}
		cc.opts.Cluster.MarkDead(n)
		errs = append(errs, fmt.Sprintf("%s: %v", n, err))
	}
	return zero, fmt.Errorf("no cluster node reachable: %s", strings.Join(errs, "; "))
}

func routeAnyErr(cc *ClusterClient, ctx context.Context, fn func(api.Client) error) error {
	_, err := routeAny(cc, ctx, func(nc api.Client) (struct{}, error) { return struct{}{}, fn(nc) })
	return err
}

// routeVhdSource: cloning from a VM's disk (sourceVm) must run where the VM
// is; otherwise the VHD path is on a CSV and any node works.
func routeVhdSource(cc *ClusterClient, ctx context.Context, sourceVm string, fn func(api.Client) error) error {
	if sourceVm == "" {
		return routeAnyErr(cc, ctx, fn)
	}
	return routeVMErr(cc, ctx, sourceVm, fn)
}

// routeSwitchRead runs a switch read on every reachable member and requires
// identical answers, so a switch missing (or different) on one node is an error.
// portable projects the fields that must match on every node for a VM to run
// anywhere (e.g. switch name and type); other fields (physical adapter names,
// bandwidth reservations) are host-specific and only logged when they differ.
func routeSwitchRead[T any](cc *ClusterClient, ctx context.Context, name, method string, portable func(T) any, fn func(api.Client) (T, error)) (T, error) {
	var zero T
	if err := cc.ready(ctx); err != nil {
		return zero, err
	}
	type r struct {
		node string
		out  T
		err  error
	}
	members := cc.opts.Members.All
	rs := make([]r, len(members))
	var wg sync.WaitGroup
	for i, m := range members {
		rs[i].node = m.FQDN
		if cc.opts.Cluster.IsDead(m.FQDN) {
			rs[i].err = errors.New("unreachable earlier in this run")
			continue
		}
		wg.Add(1)
		go func(i int, node string) {
			defer wg.Done()
			rs[i].out, rs[i].err = fn(cc.opts.Clients[node])
			cc.noteConn(node, rs[i].err)
		}(i, m.FQDN)
	}
	wg.Wait()
	var ok []r
	for _, x := range rs {
		switch {
		case x.err == nil:
			ok = append(ok, x)
		case cluster.IsConnError(x.err) || strings.Contains(x.err.Error(), "unreachable earlier"):
			log.Printf("[WARN][hyperv] %s %q skipped on %s: %v", method, name, x.node, x.err)
		default:
			return zero, fmt.Errorf("%s %q on %s: %w", method, name, x.node, x.err)
		}
	}
	if len(ok) == 0 {
		return zero, fmt.Errorf("%s %q: no cluster node reachable", method, name)
	}
	for _, x := range ok[1:] {
		if !reflect.DeepEqual(portable(ok[0].out), portable(x.out)) {
			lines := make([]string, len(ok))
			for i, y := range ok {
				lines[i] = fmt.Sprintf("%s: %+v", y.node, portable(y.out))
			}
			sort.Strings(lines)
			return zero, fmt.Errorf("virtual switch %q differs between cluster nodes (%s): %s", name, method, strings.Join(lines, "; "))
		}
		if !reflect.DeepEqual(ok[0].out, x.out) {
			log.Printf("[WARN][hyperv] %s %q: host-specific settings differ between %s and %s (not a portability problem): %+v vs %+v", method, name, ok[0].node, x.node, ok[0].out, x.out)
		}
	}
	// Host-specific fields (adapter names, reservations) are reported as seen on
	// the first node that answered.
	return ok[0].out, nil
}
