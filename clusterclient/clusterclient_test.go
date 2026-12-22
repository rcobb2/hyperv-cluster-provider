package clusterclient

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/rcobb2/hyperv-cluster-provider/api"
	"github.com/rcobb2/hyperv-cluster-provider/cluster"
)

var ctx = context.Background()

// TestEveryMethodRouted fails if api.Client gains a method that is not in the
// routing table, and drives every method through the ClusterClient to check
// where it lands.
func TestEveryMethodRouted(t *testing.T) {
	typ := reflect.TypeOf((*api.Client)(nil)).Elem()
	for i := 0; i < typ.NumMethod(); i++ {
		if _, ok := routingKinds[typ.Method(i).Name]; !ok {
			t.Errorf("api.Client method %s has no routing kind", typ.Method(i).Name)
		}
	}
	if len(routingKinds) != typ.NumMethod() {
		t.Errorf("routing table has %d entries, api.Client has %d methods", len(routingKinds), typ.NumMethod())
	}

	e := newEnv(t, map[string][]string{"hv2.test": {"vm1"}}, func(o *Options) {
		o.CreationNode = func(context.Context, string) (string, error) { return "hv3.test", nil }
	})
	cv := reflect.ValueOf(e.cc)
	for i := 0; i < typ.NumMethod(); i++ {
		m := typ.Method(i)
		mt := cv.MethodByName(m.Name).Type()
		args := []reflect.Value{reflect.ValueOf(ctx)}
		for j := 1; j < mt.NumIn(); j++ {
			z := reflect.Zero(mt.In(j))
			if j == 1 && mt.In(j).Kind() == reflect.String {
				z = reflect.ValueOf("vm1") // vm name / switch name
				if m.Name == "CreateVm" {
					z = reflect.ValueOf("newvm") // must not move vm1 in the cache
				}
			}
			args = append(args, z)
		}
		e.rec.take()
		out := cv.MethodByName(m.Name).Call(args)
		var err error
		if n := len(out); n > 0 && out[n-1].Type() == reflect.TypeOf((*error)(nil)).Elem() && !out[n-1].IsNil() {
			err = out[n-1].Interface().(error)
		}
		calls := e.rec.take()
		var want []string
		switch kind := routingKinds[m.Name]; kind {
		case kindOwner, kindGetvm, kindDelete:
			want = []string{"hv2.test:" + m.Name}
		case kindInventory:
			want = nil
		case kindCreate:
			want = []string{"hv3.test:" + m.Name}
		case kindAny:
			want = []string{"hv1.test:" + m.Name}
		case kindVhdSource:
			want = []string{"hv1.test:" + m.Name} // sourceVm == "" in this call
		case kindPure:
			want = nil // local, no host (and no lazy discovery)
		case kindSwitchRead:
			if len(calls) != 3 {
				t.Errorf("%s: want a call on all 3 nodes, got %v", m.Name, calls)
			}
			continue
		case kindSwitchWrite:
			if err == nil || !strings.Contains(err.Error(), "not supported in cluster mode") {
				t.Errorf("%s: want unsupported error, got %v", m.Name, err)
			}
			want = nil
		}
		if !reflect.DeepEqual(calls, want) && !(len(calls) == 0 && len(want) == 0) {
			t.Errorf("%s (%s): calls %v, want %v", m.Name, routingKinds[m.Name], calls, want)
		}
	}
}

func TestOwnerCacheHitMissRescan(t *testing.T) {
	e := newEnv(t, map[string][]string{"hv1.test": {"a"}, "hv2.test": {"b"}}, nil)
	for i := 0; i < 3; i++ { // hits after the first scan
		if _, err := e.cc.GetVmStatus(ctx, "a"); err != nil {
			t.Fatal(err)
		}
	}
	if e.run.scans != 3 { // one parallel scan = one call per node
		t.Fatalf("scans = %d, want 3 (one per node, once)", e.run.scans)
	}
	// Miss: VM appears on hv3 after the scan -> exactly one rescan finds it.
	e.run.inv["hv3.test"] = []string{"c"}
	if _, err := e.cc.GetVmStatus(ctx, "c"); err != nil {
		t.Fatal(err)
	}
	if e.run.scans != 6 {
		t.Fatalf("scans = %d, want 6 after one rescan", e.run.scans)
	}
	got := e.rec.take()
	if got[len(got)-1] != "hv3.test:GetVmStatus" {
		t.Fatalf("calls %v", got)
	}
	// Absent everywhere: one rescan, then not-found semantics.
	ex, err := e.cc.VmExists(ctx, "ghost")
	if err != nil || ex.Exists {
		t.Fatalf("VmExists = %v, %v", ex, err)
	}
	if v, err := e.cc.GetVm(ctx, "ghost"); err != nil || !reflect.DeepEqual(v, api.Vm{}) {
		t.Fatalf("GetVm absent = %v, %v", v, err)
	}
	var nf *VMNotFoundError
	if _, err := e.cc.GetVmStatus(ctx, "ghost"); !errors.As(err, &nf) {
		t.Fatalf("GetVmStatus absent err = %v", err)
	}
	if err := e.cc.DeleteVm(ctx, "ghost"); err != nil {
		t.Fatalf("DeleteVm absent = %v", err)
	}
}

func TestDuplicateNameIsHardError(t *testing.T) {
	e := newEnv(t, map[string][]string{"hv1.test": {"dup"}, "hv2.test": {"dup"}}, nil)
	_, err := e.cc.GetVmStatus(ctx, "dup")
	if err == nil || !strings.Contains(err.Error(), "hv1.test") || !strings.Contains(err.Error(), "hv2.test") {
		t.Fatalf("err = %v", err)
	}
	if _, err := e.cc.VmExists(ctx, "dup"); err == nil {
		t.Fatal("VmExists must also error on duplicates")
	}
}

// movedFake fails the first GetVmProcessors with the Hyper-V not-found error.
type movedFake struct {
	api.Client
	node  string
	rec   *recorder
	fails int
}

func (m *movedFake) GetVmProcessors(_ context.Context, vm string) ([]api.VmProcessor, error) {
	m.rec.add(m.node, "GetVmProcessors")
	if m.fails > 0 {
		m.fails--
		return nil, &cluster.PSError{Node: m.node, Stderr: "Hyper-V was unable to find a virtual machine with name \"" + vm + "\"."}
	}
	return nil, nil
}

func TestVMMovedRescanAndRetryOnce(t *testing.T) {
	e := newEnv(t, map[string][]string{"hv1.test": {"a"}}, nil)
	rec := e.rec
	m1 := &movedFake{node: "hv1.test", rec: rec}
	m2 := &movedFake{node: "hv2.test", rec: rec}
	e.cc.opts.Clients["hv1.test"], e.cc.opts.Clients["hv2.test"] = m1, m2
	if _, err := e.cc.GetVmProcessors(ctx, "a"); err != nil { // populate cache
		t.Fatal(m1.fails, err)
	}
	// Now the VM live-migrates: hv1 reports not-found once, the rescan finds it on hv2.
	m1.fails = 1
	e.run.inv = map[string][]string{"hv2.test": {"a"}} // live migrated
	rec.take()
	if _, err := e.cc.GetVmProcessors(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	if got := rec.take(); !reflect.DeepEqual(got, []string{"hv1.test:GetVmProcessors", "hv2.test:GetVmProcessors"}) {
		t.Fatalf("calls %v", got)
	}
}

func TestCreateRoutesToHookAndJoinsInventory(t *testing.T) {
	var asked string
	e := newEnv(t, map[string][]string{}, func(o *Options) {
		o.CreationNode = func(_ context.Context, vm string) (string, error) { asked = vm; return "hv2.test", nil }
	})
	callCreate(t, e.cc, "new1")
	if asked != "new1" {
		t.Fatalf("hook asked for %q", asked)
	}
	e.rec.take()
	scans := e.run.scans
	if _, err := e.cc.GetVmStatus(ctx, "new1"); err != nil {
		t.Fatal(err)
	}
	if got := e.rec.take(); !reflect.DeepEqual(got, []string{"hv2.test:GetVmStatus"}) || e.run.scans != scans {
		t.Fatalf("calls %v, scans %d->%d (cache should serve the new VM)", got, scans, e.run.scans)
	}
	// Delete drops it from the cache.
	if err := e.cc.DeleteVm(ctx, "new1"); err != nil {
		t.Fatal(err)
	}
	if n, ok, _ := e.cc.lookup("new1"); ok {
		t.Fatalf("still cached on %s", n)
	}
}

func callCreate(t *testing.T, cc *ClusterClient, name string) {
	t.Helper()
	mt := reflect.ValueOf(cc).MethodByName("CreateVm")
	args := []reflect.Value{reflect.ValueOf(ctx), reflect.ValueOf(name)}
	for j := 2; j < mt.Type().NumIn(); j++ {
		args = append(args, reflect.Zero(mt.Type().In(j)))
	}
	if out := mt.Call(args); !out[0].IsNil() {
		t.Fatal(out[0].Interface())
	}
}

// Step 4 replaced "first reachable Up" with the stable name hash over the Up,
// reachable members; Down and dead members are still never chosen.
func TestDefaultCreationNodeSkipsDownAndDead(t *testing.T) {
	e := newEnv(t, map[string][]string{}, func(o *Options) {
		o.Members.All[0].Up = false // hv1 Down
	})
	if n, err := e.cc.creationNode(ctx, "x"); err != nil || (n != "hv2.test" && n != "hv3.test") {
		t.Fatalf("got %s, %v", n, err)
	}
	e.cl.MarkDead("hv2.test")
	if n, _ := e.cc.creationNode(ctx, "x"); n != "hv3.test" {
		t.Fatalf("dead node not skipped: %s", n)
	}
}

func TestAnyFailoverOnConnError(t *testing.T) {
	e := newEnv(t, map[string][]string{}, nil)
	e.cc.opts.Clients["hv1.test"] = &connFail{}
	if _, err := e.cc.GetVhd(ctx, `C:\ClusterStorage\x.vhdx`); err != nil {
		t.Fatal(err)
	}
	if !e.cl.IsDead("hv1.test") {
		t.Fatal("hv1 should be marked dead")
	}
	if got := e.rec.take(); !reflect.DeepEqual(got, []string{"hv2.test:GetVhd"}) {
		t.Fatalf("calls %v", got)
	}
}

type connFail struct{ api.Client }

func (connFail) GetVhd(context.Context, string) (api.Vhd, error) {
	return api.Vhd{}, &cluster.ConnError{Node: "hv1.test", Err: errors.New("dial")}
}

// switchFake answers switch reads from fixed values.
type switchFake struct {
	api.Client
	exists bool
	sw     api.VmSwitch
}

func (s switchFake) VMSwitchExists(context.Context, string) (api.VmSwitchExists, error) {
	return api.VmSwitchExists{Exists: s.exists}, nil
}
func (s switchFake) GetVMSwitch(context.Context, string) (api.VmSwitch, error) { return s.sw, nil }

func TestSwitchReadsMustAgree(t *testing.T) {
	e := newEnv(t, map[string][]string{}, nil)
	for _, n := range []string{"hv1.test", "hv2.test", "hv3.test"} {
		e.cc.opts.Clients[n] = switchFake{exists: true}
	}
	if r, err := e.cc.VMSwitchExists(ctx, "sw"); err != nil || !r.Exists {
		t.Fatalf("agree: %v %v", r, err)
	}
	e.cc.opts.Clients["hv3.test"] = switchFake{exists: false}
	_, err := e.cc.VMSwitchExists(ctx, "sw")
	if err == nil || !strings.Contains(err.Error(), "hv3.test") || !strings.Contains(err.Error(), "hv1.test") {
		t.Fatalf("want per-node disagreement error, got %v", err)
	}
	e.cc.opts.Clients["hv3.test"] = switchFake{exists: true, sw: api.VmSwitch{Name: "other"}}
	if _, err := e.cc.GetVMSwitch(ctx, "sw"); err == nil || !strings.Contains(err.Error(), "differs") {
		t.Fatalf("want config disagreement, got %v", err)
	}
}

// Host-specific switch settings (physical adapters, bandwidth reservation)
// legitimately differ per node and must not fail the read (seen live).
func TestSwitchHostSpecificDifferencesTolerated(t *testing.T) {
	e := newEnv(t, map[string][]string{}, nil)
	e.cc.opts.Clients["hv1.test"] = switchFake{exists: true, sw: api.VmSwitch{Name: "sw", NetAdapterNames: []string{"Slot 1", "Slot 2"}, DefaultFlowMinimumBandwidthAbsolute: 2500000000}}
	e.cc.opts.Clients["hv2.test"] = switchFake{exists: true, sw: api.VmSwitch{Name: "sw", NetAdapterNames: []string{"Slot 3", "Slot 1"}, DefaultFlowMinimumBandwidthAbsolute: 5000000000}}
	e.cc.opts.Clients["hv3.test"] = switchFake{exists: true, sw: api.VmSwitch{Name: "sw", NetAdapterNames: []string{"Slot 2", "Slot 1"}, DefaultFlowMinimumBandwidthAbsolute: 2500000000}}
	if _, err := e.cc.GetVMSwitch(ctx, "sw"); err != nil {
		t.Fatalf("host-specific differences must be tolerated: %v", err)
	}
}

func TestSwitchWritesUnsupported(t *testing.T) {
	e := newEnv(t, map[string][]string{}, nil)
	if err := e.cc.DeleteVMSwitch(ctx, "sw"); err == nil || !strings.Contains(err.Error(), "managing virtual switches is not supported in cluster mode") {
		t.Fatalf("err = %v", err)
	}
	if len(e.rec.take()) != 0 {
		t.Fatal("switch writes must not reach any node")
	}
}

func TestDownNodeUnreadableDoesNotBlockButUpNodeDoes(t *testing.T) {
	e := newEnv(t, map[string][]string{"hv1.test": {"a"}}, func(o *Options) { o.Members.All[2].Up = false })
	e.run.conn["hv3.test"] = true
	if ex, err := e.cc.VmExists(ctx, "ghost"); err != nil || ex.Exists {
		t.Fatalf("Down node unreadable must not block: %v %v", ex, err)
	}
	e2 := newEnv(t, map[string][]string{"hv1.test": {"a"}}, nil)
	e2.run.conn["hv3.test"] = true
	if _, err := e2.cc.VmExists(ctx, "ghost"); err == nil || !strings.Contains(err.Error(), "hv3.test") {
		t.Fatalf("Up node unreadable must block absence: %v", err)
	}
}

// A member skipped for having no TLS pin must block "absent" too: seen live,
// a VM on hv-node03 (no pin) read as "not found on any cluster node", which
// would make Terraform plan to recreate it.
func TestUnpinnedUpMemberBlocksAbsence(t *testing.T) {
	e := newEnv(t, map[string][]string{"hv1.test": {"a"}}, func(o *Options) {
		o.Members.Unusable = []cluster.Member{{Name: "hv9", FQDN: "hv9.test", Up: true}}
	})
	if _, err := e.cc.VmExists(ctx, "ghost"); err == nil || !strings.Contains(err.Error(), "hv9.test") {
		t.Fatalf("unpinned Up member must block absence: %v", err)
	}
	if _, err := e.cc.GetVm(ctx, "ghost"); err == nil {
		t.Fatal("GetVm must error, not report absent, while an Up member is unchecked")
	}
	e2 := newEnv(t, map[string][]string{"hv1.test": {"a"}}, func(o *Options) {
		o.Members.Unusable = []cluster.Member{{Name: "hv9", FQDN: "hv9.test", Up: false}}
	})
	if ex, err := e2.cc.VmExists(ctx, "ghost"); err != nil || ex.Exists {
		t.Fatalf("unpinned Down member must not block: %v %v", ex, err)
	}
}
