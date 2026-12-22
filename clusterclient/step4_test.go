package clusterclient

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"strings"
	"sync"
	"testing"

	"github.com/rcobb2/hyperv-cluster-provider/api"
	"github.com/rcobb2/hyperv-cluster-provider/cluster"
)

// scriptedRunner answers every script by pattern and records (node, script).
type scriptedRunner struct {
	mu     sync.Mutex
	inv    map[string][]string // node -> VM names (inventory)
	macs   map[string][]string // node -> NIC MACs
	pool   cluster.MacPool
	conn   map[string]bool   // connection failure for every script
	failS  map[string]string // substring of script -> conn failure on that script
	stderr string            // stderr returned for the role-ensure script
	nodes  string            // Get-ClusterNode JSON
	extra  func(node, script string) (string, bool)
	log    []string
}

func (r *scriptedRunner) Run(_ context.Context, node, script string) (string, string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.log = append(r.log, node+"|"+script)
	if r.conn[node] {
		return "", "", &cluster.ConnError{Node: node, Err: fmt.Errorf("dial timeout")}
	}
	for sub := range r.failS {
		if strings.Contains(script, sub) && r.failS[sub] == node {
			return "", "", &cluster.ConnError{Node: node, Err: fmt.Errorf("dial timeout")}
		}
	}
	if r.extra != nil {
		if out, ok := r.extra(node, script); ok {
			return out, "", nil
		}
	}
	switch {
	case script == ScriptInventory:
		type vm struct{ Name, Id string }
		vms := []vm{}
		for _, n := range r.inv[node] {
			vms = append(vms, vm{n, fakeVMID(n)})
		}
		b, _ := json.Marshal(vms)
		return string(b), "", nil
	case script == cluster.ScriptNodeMACs:
		b, _ := json.Marshal(r.macs[node])
		return string(b), "", nil
	case script == cluster.ScriptMacPool:
		return fmt.Sprintf(`{"min":"%s","max":"%s"}`, cluster.FormatMAC(r.pool.Min), cluster.FormatMAC(r.pool.Max)), "", nil
	case script == cluster.ScriptListNodes:
		return r.nodes, "", nil
	case strings.Contains(script, "Get-VM -Name $n") && strings.Contains(script, "id=\"$($v.Id)\""):
		return `{"id":"11111111-2222-3333-4444-555555555555"}`, "", nil
	case strings.Contains(script, "Add-ClusterVirtualMachineRole"):
		return `{"action":"added"}`, r.stderr, nil
	}
	return `{"ok":true}`, "", nil
}

func (r *scriptedRunner) scripts() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.log...)
}

func (r *scriptedRunner) find(sub string) []string {
	var out []string
	for _, l := range r.scripts() {
		if strings.Contains(l, sub) {
			out = append(out, l)
		}
	}
	return out
}

func newExtEnv(t *testing.T, mutate func(*scriptedRunner, *Options)) (*ClusterClient, *scriptedRunner, *recorder) {
	t.Helper()
	run := &scriptedRunner{
		inv:   map[string][]string{},
		macs:  map[string][]string{},
		conn:  map[string]bool{},
		failS: map[string]string{},
		pool:  cluster.MacPool{Min: 0x00155D357000, Max: 0x00155D3570FF},
		nodes: `[{"Name":"HV1","State":"Up"},{"Name":"HV2","State":"Up"},{"Name":"HV3","State":"Up"}]`,
	}
	rec := &recorder{}
	members := &cluster.Members{}
	clients := map[string]api.Client{}
	for _, n := range []string{"hv1.test", "hv2.test", "hv3.test"} {
		members.All = append(members.All, cluster.Member{Name: strings.ToUpper(strings.TrimSuffix(n, ".test")), FQDN: n, Up: true})
		clients[n] = &fakeNode{name: n, rec: rec}
	}
	opts := Options{Members: members, Clients: clients}
	if mutate != nil {
		mutate(run, &opts)
	}
	opts.Cluster = cluster.New(run, members.UpNodes())
	cc, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	return cc, run, rec
}

// ---- creation host -----------------------------------------------------------

func TestChooseNodePreferredOrderAndUpFiltering(t *testing.T) {
	cands := []string{"HV1", "HV3"} // HV2 is Down/unreachable: not a candidate
	c, ok := ChooseNode("vm", []string{"hv2", "hv3", "hv1"}, cands, nil)
	if !ok || c.Node != "HV3" || c.Hashed {
		t.Fatalf("want first Up preferred HV3, got %+v", c)
	}
	c, _ = ChooseNode("vm", []string{"hv1", "hv3"}, cands, map[string]bool{"HV1": true})
	if c.Node != "HV3" {
		t.Fatalf("avoid set must skip HV1: %+v", c)
	}
}

func TestChooseNodeHashIsDeterministicAndOrderIndependent(t *testing.T) {
	a := []string{"HV1", "HV2", "HV3", "HV4"}
	b := []string{"HV4", "HV3", "HV2", "HV1"}
	first, _ := ChooseNode("web-01", nil, a, nil)
	if !first.Hashed {
		t.Fatal("no preferred owners must hash")
	}
	for i := 0; i < 50; i++ {
		c1, _ := ChooseNode("web-01", nil, a, nil)
		c2, _ := ChooseNode("WEB-01", nil, b, nil) // case and member order must not matter
		if c1.Node != first.Node || c2.Node != first.Node {
			t.Fatalf("not deterministic: %s %s %s", first.Node, c1.Node, c2.Node)
		}
	}
	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		c, _ := ChooseNode(fmt.Sprintf("vm-%d", i), nil, a, nil)
		seen[c.Node] = true
	}
	if len(seen) != 4 {
		t.Fatalf("hash does not spread over all nodes: %v", seen)
	}
	// avoided nodes are excluded from the hash pool
	for i := 0; i < 50; i++ {
		c, _ := ChooseNode(fmt.Sprintf("vm-%d", i), nil, a, map[string]bool{"HV1": true, "HV2": true})
		if c.Node != "HV3" && c.Node != "HV4" {
			t.Fatalf("avoided node chosen: %s", c.Node)
		}
	}
}

func TestStableHashValue(t *testing.T) {
	// FNV-1a 32-bit of "a" is 0xe40c292c (published test vector).
	if got := StableHash("A"); got != 0xe40c292c {
		t.Fatalf("StableHash(A) = %#x, want FNV-1a(\"a\") 0xe40c292c", got)
	}
}

func TestChooseNodeAllAvoidedFallsBackToFirstUp(t *testing.T) {
	cands := []string{"HV2", "HV3"}
	av := map[string]bool{"HV2": true, "HV3": true}
	c, ok := ChooseNode("vm", nil, cands, av)
	if !ok || c.Node != "HV2" || !c.AllAvoided {
		t.Fatalf("got %+v", c)
	}
	c, _ = ChooseNode("vm", []string{"hv3"}, cands, av)
	if c.Node != "HV3" || !c.AllAvoided {
		t.Fatalf("preferred first: %+v", c)
	}
	if _, ok := ChooseNode("vm", nil, nil, nil); ok {
		t.Fatal("no candidates must report not ok")
	}
}

func TestPlanCreationUsesAvoidAndRoutesCreate(t *testing.T) {
	cc, _, rec := newExtEnv(t, func(r *scriptedRunner, _ *Options) {
		r.inv["hv1.test"] = []string{"peer-a"}
	})
	node, err := cc.PlanCreation(ctx, "newvm", []string{"hv1", "hv2"}, []string{"peer-a", "no-such-peer"})
	if err != nil || node != "HV2" {
		t.Fatalf("got %s, %v (hv1 hosts peer-a)", node, err)
	}
	callCreate(t, cc, "newvm")
	if calls := rec.take(); len(calls) != 1 || calls[0] != "hv2.test:CreateVm" {
		t.Fatalf("CreateVm must land on the planned node: %v", calls)
	}
	if h, ok, _ := cc.HostOf(ctx, "newvm"); !ok || h != "HV2" {
		t.Fatalf("host %s %v", h, ok)
	}
}

func TestPlanCreationSkipsDeadAndDownNodes(t *testing.T) {
	cc, _, _ := newExtEnv(t, func(_ *scriptedRunner, o *Options) { o.Members.All[1].Up = false })
	cc.opts.Cluster.MarkDead("hv1.test")
	node, err := cc.PlanCreation(ctx, "x", []string{"hv1", "hv2", "hv3"}, nil)
	if err != nil || node != "HV3" {
		t.Fatalf("got %s %v", node, err)
	}
}

func TestPlanCreationUnreadablePeerLocationIsAnError(t *testing.T) {
	cc, run, _ := newExtEnv(t, nil)
	run.conn["hv2.test"] = true // the peer may live on the unreadable node
	if _, err := cc.PlanCreation(ctx, "x", nil, []string{"peer"}); err == nil {
		t.Fatal("expected an error when the avoid peer cannot be located safely")
	}
}

// ---- MAC allocation ----------------------------------------------------------

func TestMACNormalisation(t *testing.T) {
	for in, want := range map[string]string{
		"00155D357000":      "00:15:5D:35:70:00",
		"00-15-5d-35-70-00": "00:15:5D:35:70:00",
		"00155d.357000":     "00:15:5D:35:70:00",
		"000000000000":      "",
		"":                  "",
	} {
		if got := cluster.ColonMAC(in); got != want {
			t.Errorf("ColonMAC(%q) = %q, want %q", in, got, want)
		}
	}
	if v, err := cluster.ParseMAC("00:15:5d:35:70:ff"); err != nil || v != 0x00155D3570FF {
		t.Fatalf("%x %v", v, err)
	}
	if _, err := cluster.ParseMAC("xyz"); err == nil {
		t.Fatal("bad MAC must fail")
	}
	p, err := cluster.ParseMacPool(`{"min":"00155D357000","max":"00155D3570FF"}`)
	if err != nil || p.Max-p.Min != 255 {
		t.Fatalf("%+v %v", p, err)
	}
}

func TestMACAllocateWithinPoolAndSkipsScanned(t *testing.T) {
	pool := cluster.MacPool{Min: 0x00155D357000, Max: 0x00155D357003}
	scanned := []string{"00:15:5d:35:70:00", "00155D357001"}
	a := NewMacAllocator(scanned)
	got := map[string]bool{}
	for i := 0; i < 2; i++ {
		m, err := a.Allocate("vm", pool)
		if err != nil {
			t.Fatal(err)
		}
		v, _ := cluster.ParseMAC(m)
		if v < pool.Min || v > pool.Max || m == "00155D357000" || m == "00155D357001" || got[m] {
			t.Fatalf("bad allocation %s", m)
		}
		got[m] = true
	}
	if _, err := a.Allocate("vm", pool); err == nil || !strings.Contains(err.Error(), "exhausted") {
		t.Fatalf("pool must be exhausted: %v", err)
	}
	a.Release("00155D357002")
	if m, err := a.Allocate("vm", pool); err != nil || (m != "00155D357002" && m != "00155D357003") {
		t.Fatalf("released MAC reusable: %s %v", m, err)
	}
}

func TestMACAllocationConcurrentCreatesDoNotCollide(t *testing.T) {
	cc, run, _ := newExtEnv(t, nil)
	run.pool = cluster.MacPool{Min: 0x00155D357000, Max: 0x00155D35703F} // 64 MACs
	run.macs["hv1.test"] = []string{"00155D357005", "00155D357006"}
	run.macs["hv2.test"] = []string{"00:15:5d:35:70:07"}
	const n = 50
	out := make([]string, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			m, err := cc.AllocateMAC(ctx, "hv3", fmt.Sprintf("vm-%d", i%5)) // same names collide on the hash start
			if err != nil {
				t.Error(err)
				return
			}
			out[i] = m
		}(i)
	}
	wg.Wait()
	seen := map[string]bool{}
	for _, m := range out {
		if m == "" || seen[m] {
			t.Fatalf("duplicate or empty MAC %q in %v", m, out)
		}
		seen[m] = true
		v, _ := cluster.ParseMAC(m)
		if v < 0x00155D357000 || v > 0x00155D35703F {
			t.Fatalf("outside pool: %s", m)
		}
		if m == "00155D357005" || m == "00155D357006" || m == "00155D357007" {
			t.Fatalf("collides with a MAC in use on a member: %s", m)
		}
	}
	// the scan ran once per Up member for the whole run
	if got := len(run.find(cluster.ScriptNodeMACs)); got != 3 {
		t.Fatalf("scanned %d times, want 3 (once per member)", got)
	}
}

func TestMACAllocationUsesCreationHostPool(t *testing.T) {
	cc, run, _ := newExtEnv(t, func(r *scriptedRunner, _ *Options) {
		r.extra = func(node, script string) (string, bool) {
			if script == cluster.ScriptMacPool && node == "hv2.test" {
				return `{"min":"00155D999000","max":"00155D999000"}`, true
			}
			return "", false
		}
	})
	_ = run
	m, err := cc.AllocateMAC(ctx, "HV2", "vm")
	if err != nil || m != "00155D999000" {
		t.Fatalf("must come from hv2's pool: %s %v", m, err)
	}
}

func TestMACAllocationFailsWhenAnUpMemberCannotBeScanned(t *testing.T) {
	cc, run, _ := newExtEnv(t, nil)
	run.failS[cluster.ScriptNodeMACs] = "hv2.test"
	_, err := cc.AllocateMAC(ctx, "hv1", "vm")
	if err == nil || !strings.Contains(err.Error(), "hv2.test") {
		t.Fatalf("expected an error naming hv2.test, got %v", err)
	}
	// not cached: once the member answers, allocation works.
	delete(run.failS, cluster.ScriptNodeMACs)
	cc.opts.Cluster = cluster.New(run, cc.opts.Members.UpNodes())
	if _, err := cc.AllocateMAC(ctx, "hv1", "vm"); err != nil {
		t.Fatal(err)
	}
}

func TestMACAllocationFailsForUnpinnedUpMember(t *testing.T) {
	cc, _, _ := newExtEnv(t, func(_ *scriptedRunner, o *Options) {
		o.Members.Unusable = []cluster.Member{{Name: "HV9", FQDN: "hv9.test", Up: true}}
	})
	if _, err := cc.AllocateMAC(ctx, "hv1", "vm"); err == nil || !strings.Contains(err.Error(), "hv9.test") {
		t.Fatalf("got %v", err)
	}
}

// ---- cluster role, owners, priority, processor mode -------------------------------

func TestEnsureRoleOnOwnerAcceptsClixmlWarning(t *testing.T) {
	cc, run, _ := newExtEnv(t, func(r *scriptedRunner, _ *Options) {
		r.inv["hv3.test"] = []string{"vm1"}
		// exit 0 plus a CLIXML warning, as Add-ClusterVirtualMachineRole does for a powered-off VM
		r.stderr = `#< CLIXML
<Objs Version="1.1.0.1"><Obj S="warning" RefId="0"><TN RefId="0"><T>System.String</T></TN><ToString>issues may prevent it from starting</ToString></Obj></Objs>`
	})
	action, err := cc.EnsureRole(ctx, "vm1")
	if err != nil || action != "added" {
		t.Fatalf("%s %v", action, err)
	}
	got := run.find("Add-ClusterVirtualMachineRole")
	if len(got) != 1 || !strings.HasPrefix(got[0], "hv3.test|") {
		t.Fatalf("role must be added on the node hosting the VM: %v", got)
	}
	if !strings.Contains(got[0], "11111111-2222-3333-4444-555555555555") || !strings.Contains(got[0], "'vm1'") {
		t.Fatalf("script missing id/name: %s", got[0])
	}
}

func TestEnsureRoleRealCliXmlErrorFails(t *testing.T) {
	cc, _, _ := newExtEnv(t, func(r *scriptedRunner, _ *Options) {
		r.inv["hv3.test"] = []string{"vm1"}
		r.stderr = `#< CLIXML
<Objs Version="1.1.0.1"><Obj S="Error" RefId="0"><ToString>boom</ToString></Obj></Objs>`
	})
	if _, err := cc.EnsureRole(ctx, "vm1"); err == nil {
		t.Fatal("a CLIXML Error record must fail")
	}
}

func fakeVMID(name string) string {
	return fmt.Sprintf("%08x-0000-0000-0000-000000000000", crc32.ChecksumIEEE([]byte(name)))
}

func TestRemoveRoleScript(t *testing.T) {
	cc, run, _ := newExtEnv(t, func(r *scriptedRunner, _ *Options) { r.inv["hv3.test"] = []string{"vm1"} })
	if err := cc.RemoveRole(ctx, "vm1"); err != nil {
		t.Fatal(err)
	}
	got := run.find("Remove-ClusterGroup")
	if len(got) != 1 || !strings.Contains(got[0], "Remove-ClusterGroup -Name $name -RemoveResources -Force") || !strings.Contains(got[0], "Get-ClusterGroup -Name $name") {
		t.Fatalf("%v", got)
	}
	// The role must be checked against this VM's ID before removal.
	if !strings.Contains(got[0], fakeVMID("vm1")) || !strings.Contains(got[0], "refusing to remove") {
		t.Fatalf("role removal must verify the VM ID: %s", got[0])
	}
	if strings.Contains(got[0], "-Cluster ") || strings.Contains(got[0], "Remove-VM") {
		t.Fatalf("must not use -Cluster or touch the VM: %s", got[0])
	}
}

// A VM that is not in the inventory has no role of ours: a group with its name
// would belong to another VM, so nothing is removed.
func TestRemoveRoleSkipsUnknownVM(t *testing.T) {
	cc, run, _ := newExtEnv(t, nil)
	if err := cc.RemoveRole(ctx, "ghost"); err != nil {
		t.Fatal(err)
	}
	if got := run.find("Remove-ClusterGroup"); len(got) != 0 {
		t.Fatalf("must not remove a role for an unknown VM: %v", got)
	}
}

func TestSetOwnersAndClearScripts(t *testing.T) {
	cc, run, _ := newExtEnv(t, nil)
	if err := cc.SetOwners(ctx, "vm1", []string{"hv2", "HV1"}); err != nil {
		t.Fatal(err)
	}
	got := run.find("Set-ClusterOwnerNode")
	if len(got) != 1 || !strings.Contains(got[0], "@('HV2','HV1')") || !strings.Contains(got[0], "Set-ClusterOwnerNode -Group $grp -Owners $want") {
		t.Fatalf("%v", got)
	}
	if err := cc.SetOwners(ctx, "vm1", nil); err != nil {
		t.Fatal(err)
	}
	got = run.find("-Owners ''")
	if len(got) != 1 || strings.Contains(got[0], "@()") || strings.Contains(got[0], "$null") {
		t.Fatalf("clearing must use -Owners '' only: %v", got)
	}
	if err := cc.SetOwners(ctx, "vm1", []string{"bad name"}); err == nil {
		t.Fatal("invalid node names must be rejected")
	}
}

func TestPriorityAndProcessorModeMapping(t *testing.T) {
	for name, v := range map[string]int{"High": 3000, "Medium": 2000, "Low": 1000, "NoAutoStart": 0} {
		if cluster.ClusterPriorities[name] != v || cluster.PriorityName(v) != name {
			t.Errorf("priority %s <-> %d", name, v)
		}
	}
	if cluster.PriorityName(1234) != "" {
		t.Error("non-standard priority has no name")
	}
	cc, run, _ := newExtEnv(t, func(r *scriptedRunner, _ *Options) { r.inv["hv2.test"] = []string{"vm1"} })
	if err := cc.SetPriority(ctx, "vm1", "High"); err != nil {
		t.Fatal(err)
	}
	if got := run.find(".Priority = 3000"); len(got) != 1 {
		t.Fatalf("%v", got)
	}
	if err := cc.SetPriority(ctx, "vm1", "Urgent"); err == nil {
		t.Fatal("unknown priority must fail")
	}
	if err := cc.SetProcessorMode(ctx, "vm1", "MinimumFeatureSet"); err != nil {
		t.Fatal(err)
	}
	got := run.find("Set-VMProcessor")
	if len(got) != 1 || !strings.HasPrefix(got[0], "hv2.test|") || !strings.Contains(got[0], "-CompatibilityForMigrationMode MinimumFeatureSet") {
		t.Fatalf("must run on the owner: %v", got)
	}
	if err := cc.SetProcessorMode(ctx, "vm1", "Disabled"); err == nil {
		t.Fatal("unknown mode must fail")
	}
}

func TestReadGroupParses(t *testing.T) {
	cc, _, _ := newExtEnv(t, func(r *scriptedRunner, _ *Options) {
		r.extra = func(_, script string) (string, bool) {
			if strings.Contains(script, "Get-ClusterOwnerNode") && strings.Contains(script, "priority=") {
				return `{"exists":true,"owner_node":"HV2","vm_id":"x","priority":3000,"owners":"HV1"}`, true // single owner: bare string
			}
			return "", false
		}
	})
	g, err := cc.ReadGroup(ctx, "vm1")
	if err != nil || !g.Exists || g.Priority != 3000 || len(g.Owners) != 1 || g.Owners[0] != "HV1" {
		t.Fatalf("%+v %v", g, err)
	}
}

// ---- power ---------------------------------------------------------------------

func TestPowerStartStopRead(t *testing.T) {
	cc, run, _ := newExtEnv(t, func(r *scriptedRunner, _ *Options) {
		r.inv["hv2.test"] = []string{"vm1"}
		r.extra = func(_, script string) (string, bool) {
			if strings.Contains(script, "found=$true; state=") {
				return `{"found":true,"state":"Running"}`, true
			}
			return "", false
		}
	})
	st, found, err := cc.PowerState(ctx, "vm1")
	if err != nil || !found || st != "Running" {
		t.Fatalf("%s %v %v", st, found, err)
	}
	if err := cc.StartVM(ctx, "vm1"); err != nil {
		t.Fatal(err)
	}
	if err := cc.StopVM(ctx, "vm1", 42); err != nil {
		t.Fatal(err)
	}
	start := run.find("Start-VM -Name $n")
	stop := run.find("Stop-VM -Name $x -Force")
	if len(start) != 1 || !strings.HasPrefix(start[0], "hv2.test|") || len(stop) != 1 || !strings.HasPrefix(stop[0], "hv2.test|") {
		t.Fatalf("start %v stop %v", start, stop)
	}
	if !strings.Contains(stop[0], "$timeout = 42") || !strings.Contains(stop[0], "Stop-VM -Name $n -TurnOff -Force") {
		t.Fatalf("graceful stop then -TurnOff after the timeout: %s", stop[0])
	}
	if _, found, err := cc.PowerState(ctx, "ghost"); err != nil || found {
		t.Fatalf("absent VM must be reported gone: %v %v", found, err)
	}
}

// ---- data sources ------------------------------------------------------------------

func TestParseCSVsSingleObjectAndArray(t *testing.T) {
	one := `{"name":"Cluster Disk 1","path":"C:\\ClusterStorage\\Volume2","state":"Online","owner_node":"hv-node02","size_bytes":1000,"free_bytes":400}`
	got, err := cluster.ParseCSVs(one)
	if err != nil || len(got) != 1 || got[0].Key != "Volume2" || got[0].OwnerNode != "HV-NODE02" || got[0].FreeBytes != 400 {
		t.Fatalf("%+v %v", got, err)
	}
	arr := "[" + one + "," + strings.Replace(one, "Volume2", "Volume10", 1) + "]"
	got, err = cluster.ParseCSVs(arr)
	if err != nil || len(got) != 2 || got[1].Key != "Volume10" {
		t.Fatalf("%+v %v", got, err)
	}
	if got, err := cluster.ParseCSVs("[]"); err != nil || len(got) != 0 {
		t.Fatalf("%v %v", got, err)
	}
	if cluster.LastPathSegment(`C:\ClusterStorage\Volume3\`) != "Volume3" {
		t.Fatal("trailing separator")
	}
}

func TestParseNodeStatesSingleObjectAndArray(t *testing.T) {
	a, err := cluster.ParseNodeStates(`{"Name":"HV1","State":"Up"}`)
	if err != nil || len(a) != 1 || a[0].Name != "HV1" {
		t.Fatalf("%v %v", a, err)
	}
	b, err := cluster.ParseNodeStates(`[{"Name":"HV1","State":"Up"},{"Name":"HV2","State":"Down"}]`)
	if err != nil || len(b) != 2 {
		t.Fatalf("%v %v", b, err)
	}
}

func TestNodesListsUnreachableNodesWithWarning(t *testing.T) {
	cc, run, _ := newExtEnv(t, func(r *scriptedRunner, _ *Options) {
		r.nodes = `[{"Name":"HV3","State":"Up"},{"Name":"HV1","State":"Up"},{"Name":"HV2","State":"Up"},{"Name":"HV4","State":"Down"}]`
		r.extra = func(node, script string) (string, bool) {
			if script == cluster.ScriptNodeInfo {
				return `{"memory_total_bytes":1000,"memory_available_bytes":250,"logical_processors":32}`, true
			}
			return "", false
		}
	})
	run.failS[cluster.ScriptNodeInfo] = "hv2.test"
	facts, warns, err := cc.Nodes(ctx)
	if err != nil || len(facts) != 4 {
		t.Fatalf("%v %v", facts, err)
	}
	by := map[string]NodeFacts{}
	for _, f := range facts {
		by[f.Name] = f
	}
	if facts[0].Name != "HV1" || facts[3].Name != "HV4" {
		t.Fatalf("not sorted: %v", facts)
	}
	if f := by["HV1"]; !f.Known || f.MemoryTotalBytes != 1000 || f.MemoryAvailableBytes != 250 || f.LogicalProcessors != 32 {
		t.Fatalf("%+v", f)
	}
	for _, n := range []string{"HV2", "HV4"} {
		if f := by[n]; f.Known || f.MemoryTotalBytes != 0 || f.State == "" {
			t.Fatalf("%s must be listed with state and zero capacity: %+v", n, f)
		}
	}
	if len(warns) != 2 {
		t.Fatalf("want 2 warnings, got %v", warns)
	}
}

func TestCSVsViaCluster(t *testing.T) {
	cc, _, _ := newExtEnv(t, func(r *scriptedRunner, _ *Options) {
		r.extra = func(_, script string) (string, bool) {
			if script == cluster.ScriptListCSVs {
				return `{"name":"d","path":"C:\\ClusterStorage\\Volume1","state":"Online","owner_node":"HV1","size_bytes":5,"free_bytes":2}`, true
			}
			return "", false
		}
	})
	csvs, err := cc.CSVs(ctx)
	if err != nil || len(csvs) != 1 || csvs[0].Key != "Volume1" {
		t.Fatalf("%v %v", csvs, err)
	}
}

func TestScriptsNeverUseClusterParameter(t *testing.T) {
	for _, f := range []func() (string, error){
		func() (string, error) { return cluster.ScriptReadGroup("vm") },
		func() (string, error) { return cluster.ScriptSetPriority("vm", 2000) },
		func() (string, error) { return cluster.ScriptStopVM("vm", 5) },
	} {
		s, err := f()
		if err != nil || strings.Contains(s, "-Cluster ") {
			t.Fatalf("%v %s", err, s)
		}
	}
	for _, s := range []string{cluster.ScriptListCSVs, cluster.ScriptNodeMACs, cluster.ScriptMacPool, cluster.ScriptNodeInfo} {
		if strings.Contains(s, "-Cluster ") {
			t.Fatal("-Cluster in script")
		}
	}
}
