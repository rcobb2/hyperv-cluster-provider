package provider

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/go-cty/cty"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
	"github.com/hashicorp/terraform-plugin-sdk/v2/terraform"

	"github.com/rcobb2/hyperv-cluster-provider/api"
	"github.com/rcobb2/hyperv-cluster-provider/cluster"
	"github.com/rcobb2/hyperv-cluster-provider/clusterclient"
)

// ---- helpers -----------------------------------------------------------------

// toCty converts a Go config value to a cty value of type t. Missing object
// attributes are null, except missing lists of objects (nested blocks) which
// are empty lists, as Terraform core produces them.
func toCty(t *testing.T, v interface{}, ty cty.Type) cty.Value {
	t.Helper()
	if v == nil {
		return cty.NullVal(ty)
	}
	switch {
	case ty.IsObjectType():
		m, ok := v.(map[string]interface{})
		if !ok {
			t.Fatalf("want map for %s, got %T", ty.FriendlyName(), v)
		}
		out := map[string]cty.Value{}
		for name, at := range ty.AttributeTypes() {
			if x, ok := m[name]; ok {
				out[name] = toCty(t, x, at)
			} else if at.IsListType() && at.ElementType().IsObjectType() {
				out[name] = cty.ListValEmpty(at.ElementType())
			} else if at.IsSetType() && at.ElementType().IsObjectType() {
				out[name] = cty.SetValEmpty(at.ElementType())
			} else {
				out[name] = cty.NullVal(at)
			}
		}
		for k := range m {
			if _, ok := ty.AttributeTypes()[k]; !ok {
				t.Fatalf("config attribute %q is not in the schema", k)
			}
		}
		return cty.ObjectVal(out)
	case ty.IsListType() || ty.IsSetType():
		l, ok := v.([]interface{})
		if !ok {
			t.Fatalf("want slice, got %T", v)
		}
		vals := make([]cty.Value, len(l))
		for i, x := range l {
			vals[i] = toCty(t, x, ty.ElementType())
		}
		if len(vals) == 0 {
			if ty.IsListType() {
				return cty.ListValEmpty(ty.ElementType())
			}
			return cty.SetValEmpty(ty.ElementType())
		}
		if ty.IsListType() {
			return cty.ListVal(vals)
		}
		return cty.SetVal(vals)
	case ty.IsMapType():
		m := v.(map[string]interface{})
		vals := map[string]cty.Value{}
		for k, x := range m {
			vals[k] = toCty(t, x, ty.ElementType())
		}
		if len(vals) == 0 {
			return cty.MapValEmpty(ty.ElementType())
		}
		return cty.MapVal(vals)
	case ty == cty.String:
		return cty.StringVal(v.(string))
	case ty == cty.Bool:
		return cty.BoolVal(v.(bool))
	case ty == cty.Number:
		switch n := v.(type) {
		case int:
			return cty.NumberIntVal(int64(n))
		case int64:
			return cty.NumberIntVal(n)
		}
	}
	t.Fatalf("unsupported conversion of %T to %s", v, ty.FriendlyName())
	return cty.NilVal
}

// shimmedConfig builds a config that carries the raw cty value, as Terraform
// core provides it (CustomizeDiff and the suppressors read the raw config).
func shimmedConfig(t *testing.T, r *schema.Resource, raw map[string]interface{}) (*terraform.ResourceConfig, cty.Value) {
	t.Helper()
	blk := r.CoreConfigSchema()
	val := toCty(t, raw, blk.ImpliedType())
	return terraform.NewResourceConfigShimmed(val, blk), val
}

// fakeExt is a clusterclient.Ext for diff tests that only need the type.
type fakeExt struct{ clusterclient.Ext }

func diffRaw(t *testing.T, r *schema.Resource, st *terraform.InstanceState, cfg map[string]interface{}, meta interface{}) (*terraform.InstanceDiff, error) {
	t.Helper()
	rc, raw := shimmedConfig(t, r, cfg)
	// Terraform core hands the raw config to the SDK on the prior state
	// (even for a resource that does not exist yet).
	if st == nil {
		st = &terraform.InstanceState{Attributes: map[string]string{}}
	} else {
		st = st.DeepCopy()
	}
	st.RawConfig = raw
	return r.Diff(context.Background(), st, rc, meta)
}

func assertNoDiffRaw(t *testing.T, r *schema.Resource, st *terraform.InstanceState, cfg map[string]interface{}, meta interface{}) {
	t.Helper()
	d, err := diffRaw(t, r, st, cfg, meta)
	if err != nil {
		t.Fatalf("diff error: %v", err)
	}
	if d != nil && !d.Empty() {
		var lines []string
		for k, a := range d.Attributes {
			lines = append(lines, fmt.Sprintf("%s: %q -> %q (computed=%v)", k, a.Old, a.New, a.NewComputed))
		}
		sort.Strings(lines)
		t.Fatalf("expected empty diff, got:\n%s", strings.Join(lines, "\n"))
	}
}

// upstreamMachineState is state as upstream v1.2.1 stored it: state "Running",
// none of the step-4 attributes.
func upstreamMachineState(t *testing.T, nics []interface{}) *terraform.InstanceState {
	st := machineState(t, nics, map[string]string{"state": "Running"})
	for k := range st.Attributes {
		for _, bad := range []string{"preferred_owners", "avoid_hosts_of", "clustered", "cluster_priority", "host", "mac_address", "mac_type", "compatibility_mode"} {
			if k == bad || strings.HasPrefix(k, bad+".") || strings.HasSuffix(k, "."+bad) {
				delete(st.Attributes, k)
			}
		}
	}
	return st
}

// ---- THE MIGRATION TEST -----------------------------------------------------------

func TestMigratedStateThenMacTypeStaticTransitionNoDiff(t *testing.T) {
	r := resourceHyperVMachineInstance()
	st := upstreamMachineState(t, []interface{}{
		upstreamNIC("eth0", ""),
		upstreamNIC("eth1", "00155D112233"),
	})
	for k := range st.Attributes {
		if strings.Contains(k, "mac_type") || strings.Contains(k, "compatibility_mode") || k == "host" {
			t.Fatalf("test state must not carry new attributes: %s", k)
		}
	}
	meta := &fakeExt{}

	// 1. today's module config: static_mac_address / dynamic_mac_address, vm_state set.
	cfg := machineConfig([]interface{}{moduleNIC("eth0", ""), moduleNIC("eth1", "00155D112233")})
	cfg["state"] = "Running"
	assertNoDiffRaw(t, r, st, cfg, meta)

	// 2. config switched to mac_type, static_mac_address and dynamic_mac_address dropped.
	nic := func(name, mt string) map[string]interface{} {
		return map[string]interface{}{"name": name, "switch_name": "vlan100", "wait_for_ips": false, "vlan_id": 100, "vlan_access": true, "mac_type": mt}
	}
	cfg2 := machineConfig([]interface{}{nic("eth0", "dynamic"), nic("eth1", "static")})
	cfg2["state"] = "Running"
	assertNoDiffRaw(t, r, st, cfg2, meta)

	// 3. the same after a refresh has filled in the new attributes.
	st2 := upstreamMachineState(t, []interface{}{upstreamNIC("eth0", ""), upstreamNIC("eth1", "00155D112233")})
	for k, v := range map[string]string{
		"network_adaptors.0.mac_type": "dynamic", "network_adaptors.1.mac_type": "static",
		"network_adaptors.0.mac_address": "00:15:5D:00:00:00", "network_adaptors.1.mac_address": "00:15:5D:11:22:33",
		"mac_address": "00:15:5D:00:00:00", "host": "HV1", "clustered": "true", "cluster_priority": "Medium",
		"preferred_owners.#": "2", "preferred_owners.0": "HV1", "preferred_owners.1": "HV2",
		"vm_processor.0.compatibility_mode": "CommonClusterFeatureSet",
	} {
		st2.Attributes[k] = v
	}
	assertNoDiffRaw(t, r, st2, cfg, meta)
	assertNoDiffRaw(t, r, st2, cfg2, meta)

	// 4. no state in config (cluster mode: not managed).
	cfg3 := machineConfig([]interface{}{moduleNIC("eth0", ""), moduleNIC("eth1", "00155D112233")})
	assertNoDiffRaw(t, r, st, cfg3, meta)
}

// mac_type is create-only on an existing NIC, like its MAC: switching a live
// NIC needs the VM Off (and a new MAC for static), so config never does it.
func TestMacTypeOnExistingNICIsCreateOnly(t *testing.T) {
	r := resourceHyperVMachineInstance()
	st := upstreamMachineState(t, []interface{}{upstreamNIC("eth0", "00155D112233")}) // static
	st.Attributes["network_adaptors.0.mac_type"] = "static"
	nic := map[string]interface{}{"name": "eth0", "switch_name": "vlan100", "wait_for_ips": false, "vlan_id": 100, "vlan_access": true, "mac_type": "dynamic"}
	assertNoDiffRaw(t, r, st, machineConfig([]interface{}{nic}), &fakeExt{})
	// dynamic -> static, with and without mac_type in state
	st2 := upstreamMachineState(t, []interface{}{upstreamNIC("eth0", "")})
	nic["mac_type"] = "static"
	assertNoDiffRaw(t, r, st2, machineConfig([]interface{}{nic}), &fakeExt{})
	st2.Attributes["network_adaptors.0.mac_type"] = "dynamic"
	assertNoDiffRaw(t, r, st2, machineConfig([]interface{}{nic}), &fakeExt{})
}

func TestMacTypeConflicts(t *testing.T) {
	r := resourceHyperVMachineInstance()
	st := upstreamMachineState(t, []interface{}{upstreamNIC("eth0", "00155D112233")})
	nic := map[string]interface{}{"name": "eth0", "switch_name": "vlan100", "wait_for_ips": false, "vlan_id": 100, "vlan_access": true,
		"mac_type": "static", "static_mac_address": "00155D112233"}
	if _, err := diffRaw(t, r, st, machineConfig([]interface{}{nic}), &fakeExt{}); err == nil || !strings.Contains(err.Error(), "conflicts with static_mac_address") {
		t.Fatalf("want conflict error, got %v", err)
	}
	delete(nic, "static_mac_address")
	nic["dynamic_mac_address"] = true
	if _, err := diffRaw(t, r, st, machineConfig([]interface{}{nic}), &fakeExt{}); err == nil || !strings.Contains(err.Error(), "contradicts") {
		t.Fatalf("want contradiction error, got %v", err)
	}
}

func TestStaticMacAddressDeprecated(t *testing.T) {
	r := resourceHyperVMachineInstance()
	nic := r.Schema["network_adaptors"].Elem.(*schema.Resource)
	if nic.Schema["static_mac_address"].Deprecated == "" || !strings.Contains(nic.Schema["static_mac_address"].Deprecated, "mac_type") {
		t.Fatal("static_mac_address must be deprecated in favour of mac_type")
	}
	if err := r.InternalValidate(nil, true); err != nil {
		t.Fatal(err)
	}
	if err := resourceHyperVVmPower().InternalValidate(nil, true); err != nil {
		t.Fatal(err)
	}
	if err := dataSourceHyperVNodes().InternalValidate(nil, false); err != nil {
		t.Fatal(err)
	}
	if err := dataSourceHyperVCsvs().InternalValidate(nil, false); err != nil {
		t.Fatal(err)
	}
}

// ---- single-host mode ---------------------------------------------------------------

func TestSingleHostRejectsClusterOnlyAttributes(t *testing.T) {
	r := resourceHyperVMachineInstance()
	nicOK := moduleNIC("eth0", "")
	cases := map[string]func(map[string]interface{}){
		"preferred_owners": func(c map[string]interface{}) { c["preferred_owners"] = []interface{}{"hv1"} },
		"avoid_hosts_of":   func(c map[string]interface{}) { c["avoid_hosts_of"] = []interface{}{"peer"} },
		"clustered":        func(c map[string]interface{}) { c["clustered"] = true },
		"cluster_priority": func(c map[string]interface{}) { c["cluster_priority"] = "High" },
		"vm_processor.compatibility_mode": func(c map[string]interface{}) {
			c["vm_processor"].([]interface{})[0].(map[string]interface{})["compatibility_mode"] = "MinimumFeatureSet"
		},
		"mac_type": func(c map[string]interface{}) {
			c["network_adaptors"] = []interface{}{map[string]interface{}{"name": "eth0", "switch_name": "v", "mac_type": "static"}}
		},
	}
	for name, mut := range cases {
		cfg := machineConfig([]interface{}{nicOK})
		mut(cfg)
		_, err := diffRaw(t, r, nil, cfg, nil)
		if err == nil || !strings.Contains(err.Error(), "only work in cluster mode") || !strings.Contains(err.Error(), strings.Split(name, ".")[len(strings.Split(name, "."))-1]) {
			t.Errorf("%s: want a clear cluster-mode error, got %v", name, err)
		}
		// ... and the same config is fine in cluster mode
		if _, err := diffRaw(t, r, nil, cfg, &fakeExt{}); err != nil {
			t.Errorf("%s: cluster mode must accept it: %v", name, err)
		}
	}
	// a single-host client that is not a cluster client is "single host" too
	if _, ok := clusterExt(&hostOnlyClient{}); ok {
		t.Fatal("plain api.Client must not look like a cluster")
	}
}

type hostOnlyClient struct{ api.Client }

func TestSingleHostStateStillDefaultsToRunning(t *testing.T) {
	r := resourceHyperVMachineInstance()
	st := upstreamMachineState(t, []interface{}{upstreamNIC("eth0", "")})
	st.Attributes["state"] = "Off"
	cfg := machineConfig([]interface{}{moduleNIC("eth0", "")})
	d, err := diffRaw(t, r, st, cfg, nil)
	if err != nil || d == nil || d.Attributes["state"] == nil || d.Attributes["state"].New != "Running" {
		t.Fatalf("single-host unset state must still plan Running: %+v %v", d, err)
	}
	// cluster mode: unset state is not managed
	assertNoDiffRaw(t, r, st, cfg, &fakeExt{})
	// a new single-host VM plans state = Running (known)
	d, err = diffRaw(t, r, nil, cfg, nil)
	if err != nil || d.Attributes["state"] == nil || d.Attributes["state"].New != "Running" || d.Attributes["state"].NewComputed {
		t.Fatalf("%+v %v", d.Attributes["state"], err)
	}
}

// ---- cluster attributes in the plan ---------------------------------------------------

func TestClusteredRoleMissingPlansUpdate(t *testing.T) {
	r := resourceHyperVMachineInstance()
	cfg := machineConfig([]interface{}{moduleNIC("eth0", "")})
	meta := &fakeExt{}
	nicst := []interface{}{upstreamNIC("eth0", "")}

	missing := upstreamMachineState(t, nicst)
	missing.Attributes["clustered"] = "false"
	d, err := diffRaw(t, r, missing, cfg, meta)
	if err != nil || d == nil || d.Attributes["clustered"] == nil || d.Attributes["clustered"].New != "true" {
		t.Fatalf("role missing must plan clustered false -> true: %+v %v", d, err)
	}
	// explicit false: no registration wanted, no diff
	cfgFalse := machineConfig([]interface{}{moduleNIC("eth0", "")})
	cfgFalse["clustered"] = false
	assertNoDiffRaw(t, r, missing, cfgFalse, meta)
	// role present, and state from before the attribute existed: no diff
	present := upstreamMachineState(t, nicst)
	present.Attributes["clustered"] = "true"
	assertNoDiffRaw(t, r, present, cfg, meta)
	assertNoDiffRaw(t, r, upstreamMachineState(t, nicst), cfg, meta)
	// clustered = false conflicts with owners/priority
	cfgFalse["preferred_owners"] = []interface{}{"hv1"}
	if _, err := diffRaw(t, r, missing, cfgFalse, meta); err == nil {
		t.Fatal("preferred_owners with clustered = false must be rejected")
	}
}

func TestPreferredOwnersPlan(t *testing.T) {
	r := resourceHyperVMachineInstance()
	st := upstreamMachineState(t, []interface{}{upstreamNIC("eth0", "")})
	st.Attributes["preferred_owners.#"] = "2"
	st.Attributes["preferred_owners.0"] = "HV1"
	st.Attributes["preferred_owners.1"] = "HV2"
	st.Attributes["host"] = "HV2"
	meta := &fakeExt{}
	base := func(owners interface{}) map[string]interface{} {
		c := machineConfig([]interface{}{moduleNIC("eth0", "")})
		if owners != nil {
			c["preferred_owners"] = owners
		}
		return c
	}
	assertNoDiffRaw(t, r, st, base(nil), meta)                         // unset: unmanaged, no diff; host never diffs
	assertNoDiffRaw(t, r, st, base([]interface{}{"hv1", "HV2"}), meta) // case-insensitive
	if d, _ := diffRaw(t, r, st, base([]interface{}{"HV2", "HV1"}), meta); d == nil || d.Empty() {
		t.Fatal("order matters: reordering must plan a change")
	}
	d, err := diffRaw(t, r, st, base([]interface{}{}), meta) // explicit empty list clears
	if err != nil || d == nil || d.Attributes["preferred_owners.#"] == nil || d.Attributes["preferred_owners.#"].New != "0" {
		t.Fatalf("empty list must plan a clear: %+v %v", d, err)
	}
	// avoid_hosts_of is create-only: later edits never diff
	c := base(nil)
	c["avoid_hosts_of"] = []interface{}{"other"}
	assertNoDiffRaw(t, r, st, c, meta)
}

func TestClusterPriorityAndProcessorModeNoDiffWhenUnsetAndDiffWhenChanged(t *testing.T) {
	r := resourceHyperVMachineInstance()
	st := upstreamMachineState(t, []interface{}{upstreamNIC("eth0", "")})
	st.Attributes["cluster_priority"] = "Medium"
	st.Attributes["vm_processor.0.compatibility_mode"] = "MinimumFeatureSet"
	meta := &fakeExt{}
	assertNoDiffRaw(t, r, st, machineConfig([]interface{}{moduleNIC("eth0", "")}), meta)

	c := machineConfig([]interface{}{moduleNIC("eth0", "")})
	c["cluster_priority"] = "high"
	d, err := diffRaw(t, r, st, c, meta)
	if err != nil || d == nil || d.Attributes["cluster_priority"] == nil {
		t.Fatalf("priority change: %+v %v", d, err)
	}
	c = machineConfig([]interface{}{moduleNIC("eth0", "")})
	c["vm_processor"].([]interface{})[0].(map[string]interface{})["compatibility_mode"] = "CommonClusterFeatureSet"
	d, err = diffRaw(t, r, st, c, meta)
	if err != nil || d == nil || d.Attributes["vm_processor.0.compatibility_mode"] == nil {
		t.Fatalf("compatibility_mode change: %+v %v", d, err)
	}
}

// ---- create / update / delete with a fake cluster -----------------------------------------

type fakeCluster struct {
	clusterclient.Ext
	mu    sync.Mutex
	calls []string

	vmExists    bool
	macs        []string
	nics        []api.VmNetworkAdapter // what GetVmNetworkAdapters returns
	roleExists  bool
	owners      []string
	priority    int
	procMode    string
	state       api.VmState
	planned     []string // owners passed to PlanCreation
	avoid       []string
	allocHost   []string
	createdNICs []api.VmNetworkAdapter
	updatedNICs []api.VmNetworkAdapter
	host        string
}

func (f *fakeCluster) rec(s string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, s)
}

func (f *fakeCluster) has(s string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if c == s || strings.HasPrefix(c, s+":") {
			return true
		}
	}
	return false
}

func (f *fakeCluster) order() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return strings.Join(f.calls, ",")
}

func (f *fakeCluster) VmExists(context.Context, string) (api.VmExists, error) {
	return api.VmExists{Exists: f.vmExists}, nil
}
func (f *fakeCluster) CreateVm(_ context.Context, name string, _ string, _ int, _ api.CriticalErrorAction, _ int32, _ api.StartAction, _ int32, _ api.StopAction, _ api.CheckpointType, _ bool, _ bool, _ uint64, _ api.OnOffState, _ uint32, _ int64, _ int64, _ int64, _ string, _ int64, _ string, _ string, _ bool) error {
	f.rec("CreateVm")
	f.vmExists = true
	return nil
}
func (f *fakeCluster) CreateOrUpdateVmProcessors(context.Context, string, []api.VmProcessor) error {
	f.rec("Processors")
	return nil
}
func (f *fakeCluster) CreateOrUpdateVmNetworkAdapters(_ context.Context, _ string, n []api.VmNetworkAdapter) error {
	f.rec("NICs")
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.createdNICs == nil {
		f.createdNICs = n
	} else {
		f.updatedNICs = n
	}
	f.nics = n
	return nil
}
func (f *fakeCluster) CreateOrUpdateVmIntegrationServices(context.Context, string, []api.VmIntegrationService) error {
	return nil
}
func (f *fakeCluster) CreateOrUpdateVmDvdDrives(context.Context, string, []api.VmDvdDrive) error {
	return nil
}
func (f *fakeCluster) CreateOrUpdateVmHardDiskDrives(context.Context, string, []api.VmHardDiskDrive) error {
	return nil
}
func (f *fakeCluster) CreateOrUpdateVmFirmwares(context.Context, string, []api.VmFirmware) error {
	return nil
}
func (f *fakeCluster) UpdateVmStatus(_ context.Context, _ string, _ uint32, _ uint32, s api.VmState) error {
	f.rec("Status:" + s.String())
	f.state = s
	return nil
}
func (f *fakeCluster) GetVm(_ context.Context, name string) (api.Vm, error) {
	if !f.vmExists {
		return api.Vm{}, nil
	}
	return api.Vm{Name: name, Generation: 2, StaticMemory: true, Path: `D:\VMs\vm1`, SmartPagingFilePath: `D:\VMs`, SnapshotFileLocation: `D:\VMs`}, nil
}
func (f *fakeCluster) GetVmProcessors(context.Context, string) ([]api.VmProcessor, error) {
	return []api.VmProcessor{{Maximum: 100, RelativeWeight: 100}}, nil
}
func (f *fakeCluster) GetVmIntegrationServices(context.Context, string) ([]api.VmIntegrationService, error) {
	return nil, nil
}
func (f *fakeCluster) GetVmDvdDrives(context.Context, string) ([]api.VmDvdDrive, error) {
	return nil, nil
}
func (f *fakeCluster) GetVmHardDiskDrives(context.Context, string) ([]api.VmHardDiskDrive, error) {
	return nil, nil
}
func (f *fakeCluster) GetVmFirmwares(context.Context, string) ([]api.VmFirmware, error) {
	return nil, nil
}
func (f *fakeCluster) GetNoVmFirmwares(context.Context) []api.VmFirmware { return nil }
func (f *fakeCluster) GetVmStatus(context.Context, string) (api.VmStatus, error) {
	return api.VmStatus{State: f.state}, nil
}
func (f *fakeCluster) WaitForVmNetworkAdaptersIps(context.Context, string, uint32, uint32, []api.VmNetworkAdapterWaitForIp) error {
	f.rec("WaitIps")
	return nil
}
func (f *fakeCluster) GetVmNetworkAdapters(context.Context, string, []api.VmNetworkAdapterWaitForIp) ([]api.VmNetworkAdapter, error) {
	out := make([]api.VmNetworkAdapter, len(f.nics))
	copy(out, f.nics)
	for i := range out { // Hyper-V reports the dynamic MAC it assigned
		if out[i].DynamicMacAddress && out[i].StaticMacAddress == "" {
			out[i].StaticMacAddress = fmt.Sprintf("00155D00000%d", i)
		}
	}
	return out, nil
}
func (f *fakeCluster) DeleteVm(context.Context, string) error {
	f.rec("DeleteVm")
	f.vmExists = false
	return nil
}
func (f *fakeCluster) PowerState(context.Context, string) (string, bool, error) {
	return f.state.String(), f.vmExists, nil
}
func (f *fakeCluster) StopVM(context.Context, string, int) error {
	f.rec("StopVM")
	f.state = api.VmState_Off
	return nil
}
func (f *fakeCluster) UpdateVm(context.Context, string, api.CriticalErrorAction, int32, api.StartAction, int32, api.StopAction, api.CheckpointType, bool, bool, uint64, api.OnOffState, uint32, int64, int64, int64, string, int64, string, string, bool) error {
	f.rec("UpdateVm")
	return nil
}

func (f *fakeCluster) PlanCreation(_ context.Context, vm string, preferred, avoid []string) (string, error) {
	f.rec("PlanCreation")
	f.planned, f.avoid = preferred, avoid
	if f.host == "" {
		f.host = "HV2"
	}
	return f.host, nil
}
func (f *fakeCluster) AllocateMAC(_ context.Context, node, vm string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.allocHost = append(f.allocHost, node)
	m := fmt.Sprintf("00155D3570%02X", 0x10+len(f.macs))
	f.macs = append(f.macs, m)
	f.calls = append(f.calls, "AllocateMAC")
	return m, nil
}
func (f *fakeCluster) ReleaseMAC(string) {}
func (f *fakeCluster) HostOf(context.Context, string) (string, bool, error) {
	if f.host == "" {
		return "HV2", true, nil
	}
	return f.host, true, nil
}
func (f *fakeCluster) ReadGroup(context.Context, string) (*cluster.Group, error) {
	return &cluster.Group{Exists: f.roleExists, Priority: f.priority, Owners: cluster.StringList(f.owners)}, nil
}
func (f *fakeCluster) EnsureRole(context.Context, string) (string, error) {
	f.rec("EnsureRole")
	f.roleExists = true
	return "added", nil
}
func (f *fakeCluster) RemoveRole(context.Context, string) error {
	f.rec("RemoveRole")
	f.roleExists = false
	return nil
}
func (f *fakeCluster) SetOwners(_ context.Context, _ string, o []string) error {
	f.rec("SetOwners:" + strings.Join(o, ","))
	f.owners = o
	return nil
}
func (f *fakeCluster) SetPriority(_ context.Context, _ string, p string) error {
	f.rec("SetPriority:" + p)
	f.priority = cluster.ClusterPriorities[p]
	return nil
}
func (f *fakeCluster) ReadProcessorMode(context.Context, string) (string, error) {
	return f.procMode, nil
}
func (f *fakeCluster) SetProcessorMode(_ context.Context, _ string, m string) error {
	f.rec("SetProcessorMode:" + m)
	f.procMode = m
	return nil
}

func applyOnce(t *testing.T, r *schema.Resource, st *terraform.InstanceState, cfg map[string]interface{}, meta interface{}) (*terraform.InstanceState, error) {
	t.Helper()
	_, raw := shimmedConfig(t, r, cfg)
	d, err := diffRaw(t, r, st, cfg, meta)
	if err != nil {
		t.Fatal(err)
	}
	if d == nil {
		t.Fatal("expected a diff")
	}
	d.RawConfig = raw
	if st != nil && st.ID == "" {
		st = nil
	}
	out, diags := r.Apply(context.Background(), st, d, meta)
	if diags.HasError() {
		return out, fmt.Errorf("%v", diags)
	}
	return out, nil
}

func vmCfg(nics []interface{}) map[string]interface{} {
	return machineConfig(nics)
}

func nicType(name, mt string) map[string]interface{} {
	return map[string]interface{}{"name": name, "switch_name": "vlan100", "wait_for_ips": false, "vlan_id": 100, "vlan_access": true, "mac_type": mt}
}

func TestCreateClusterFlowRoleOwnersPriorityMacsAndOff(t *testing.T) {
	r := resourceHyperVMachineInstance()
	f := &fakeCluster{}
	cfg := vmCfg([]interface{}{nicType("eth0", "static"), nicType("eth1", "dynamic")})
	cfg["preferred_owners"] = []interface{}{"hv3", "hv1"}
	cfg["avoid_hosts_of"] = []interface{}{"peer"}
	cfg["cluster_priority"] = "High"
	cfg["vm_processor"].([]interface{})[0].(map[string]interface{})["compatibility_mode"] = "MinimumFeatureSet"
	out, err := applyOnce(t, r, nil, cfg, f)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(f.planned, ",") != "HV3,HV1" || strings.Join(f.avoid, ",") != "peer" {
		t.Fatalf("placement input: %v %v", f.planned, f.avoid)
	}
	// static NIC got a MAC from the creation host's pool; dynamic NIC none.
	if len(f.allocHost) != 1 || f.allocHost[0] != "HV2" {
		t.Fatalf("allocation host %v", f.allocHost)
	}
	if len(f.createdNICs) != 2 || f.createdNICs[0].DynamicMacAddress || f.createdNICs[0].StaticMacAddress != "00155D357010" || !f.createdNICs[1].DynamicMacAddress || f.createdNICs[1].StaticMacAddress != "" {
		t.Fatalf("NICs created: %+v", f.createdNICs)
	}
	// order: place -> create -> processor mode -> NICs -> role -> owners -> priority; never powered on
	want := "PlanCreation,AllocateMAC,CreateVm,Processors,SetProcessorMode:MinimumFeatureSet,NICs,EnsureRole,SetOwners:HV3,HV1,SetPriority:High"
	if got := f.order(); got != want {
		t.Fatalf("call order\n got %s\nwant %s", got, want)
	}
	if f.has("Status") {
		t.Fatal("state unset in cluster mode: the VM must be created Off and never powered")
	}
	a := out.Attributes
	if a["host"] != "HV2" || a["clustered"] != "true" || a["cluster_priority"] != "High" || a["preferred_owners.0"] != "HV3" || a["vm_processor.0.compatibility_mode"] != "MinimumFeatureSet" {
		t.Fatalf("read-back state wrong: %v", a)
	}
	if a["network_adaptors.0.mac_type"] != "static" || a["network_adaptors.0.mac_address"] != "00:15:5D:35:70:10" || a["mac_address"] != "00:15:5D:35:70:10" {
		t.Fatalf("static NIC read-back: %v", a)
	}
	if a["network_adaptors.1.mac_type"] != "dynamic" || a["network_adaptors.1.mac_address"] != "00:15:5D:00:00:01" {
		t.Fatalf("dynamic NIC read-back: %v", a)
	}
}

func TestCreateClusterStateSetIsManaged(t *testing.T) {
	r := resourceHyperVMachineInstance()
	f := &fakeCluster{}
	cfg := vmCfg([]interface{}{moduleNIC("eth0", "")})
	cfg["state"] = "Running"
	if _, err := applyOnce(t, r, nil, cfg, f); err != nil {
		t.Fatal(err)
	}
	if !f.has("Status:Running") {
		t.Fatalf("state = Running must power the VM on: %s", f.order())
	}
	if !f.has("EnsureRole") {
		t.Fatal("clustered defaults to true")
	}
	if strings.Index(f.order(), "EnsureRole") > strings.Index(f.order(), "Status:Running") {
		t.Fatalf("role must be added before power-on: %s", f.order())
	}
}

func TestCreateClusteredFalseSkipsRole(t *testing.T) {
	r := resourceHyperVMachineInstance()
	f := &fakeCluster{}
	cfg := vmCfg([]interface{}{moduleNIC("eth0", "")})
	cfg["clustered"] = false
	out, err := applyOnce(t, r, nil, cfg, f)
	if err != nil {
		t.Fatal(err)
	}
	if f.has("EnsureRole") || out.Attributes["clustered"] != "false" {
		t.Fatalf("%s %v", f.order(), out.Attributes["clustered"])
	}
}

func TestCreateSingleHostStateDefaultsRunning(t *testing.T) {
	r := resourceHyperVMachineInstance()
	f := &singleHostFake{fakeCluster: fakeCluster{}}
	cfg := vmCfg([]interface{}{moduleNIC("eth0", "")})
	if _, err := applyOnce(t, r, nil, cfg, f); err != nil {
		t.Fatal(err)
	}
	if !f.has("Status:Running") || f.has("EnsureRole") {
		t.Fatalf("single-host: Running by default, no cluster calls: %s", f.order())
	}
}

// singleHostFake is the same fake exposing only api.Client.
type singleHostFake struct{ fakeCluster }

func (s *singleHostFake) ReadGroup()    {} // shadow: not the Ext signature, so singleHostFake is not an Ext
func (s *singleHostFake) PlanCreation() {}

// A static NIC added to an existing VM allocates from the CURRENT host's pool;
// the existing dynamic NIC stays dynamic even though config says static.
func TestUpdateAddedStaticNICAllocatesFromCurrentHost(t *testing.T) {
	r := resourceHyperVMachineInstance()
	f := &fakeCluster{vmExists: true, host: "HV3", roleExists: true, state: api.VmState_Off}
	f.nics = []api.VmNetworkAdapter{{Name: "eth0", DynamicMacAddress: true}}
	f.createdNICs = f.nics
	st := upstreamMachineState(t, []interface{}{upstreamNIC("eth0", "")})
	st.Attributes["network_adaptors.0.mac_type"] = "dynamic"
	st.Attributes["clustered"] = "true"
	cfg := vmCfg([]interface{}{nicType("eth0", "static"), nicType("eth1", "static")})
	cfg["state"] = "Off"
	if _, err := applyOnce(t, r, st, cfg, f); err != nil {
		t.Fatal(err)
	}
	if len(f.allocHost) != 1 || f.allocHost[0] != "HV3" {
		t.Fatalf("the added NIC must allocate once from the CURRENT host's pool: %v", f.allocHost)
	}
	if len(f.updatedNICs) != 2 || !f.updatedNICs[0].DynamicMacAddress || f.updatedNICs[1].DynamicMacAddress || f.updatedNICs[1].StaticMacAddress == "" {
		t.Fatalf("eth0 stays dynamic, eth1 gets a static MAC: %+v", f.updatedNICs)
	}
}

func TestUpdateStaticKeepsItsMac(t *testing.T) {
	r := resourceHyperVMachineInstance()
	f := &fakeCluster{vmExists: true, roleExists: true, state: api.VmState_Off}
	f.nics = []api.VmNetworkAdapter{{Name: "eth0", StaticMacAddress: "00155D112233"}}
	f.createdNICs = f.nics
	st := upstreamMachineState(t, []interface{}{upstreamNIC("eth0", "00155D112233")})
	st.Attributes["network_adaptors.0.mac_type"] = "static"
	st.Attributes["clustered"] = "true"
	nic := nicType("eth0", "static")
	nic["switch_name"] = "vlan200" // a real change, so the NIC is updated
	cfg := vmCfg([]interface{}{nic})
	cfg["state"] = "Off"
	if _, err := applyOnce(t, r, st, cfg, f); err != nil {
		t.Fatal(err)
	}
	if len(f.allocHost) != 0 || len(f.updatedNICs) != 1 || f.updatedNICs[0].StaticMacAddress != "00155D112233" {
		t.Fatalf("a static NIC keeps its MAC: alloc=%v nics=%+v", f.allocHost, f.updatedNICs)
	}
}

func TestUpdateReAddsMissingRoleAndAppliesOwners(t *testing.T) {
	r := resourceHyperVMachineInstance()
	f := &fakeCluster{vmExists: true, roleExists: false, state: api.VmState_Running}
	f.nics = []api.VmNetworkAdapter{{Name: "eth0", DynamicMacAddress: true}}
	st := upstreamMachineState(t, []interface{}{upstreamNIC("eth0", "")})
	st.Attributes["clustered"] = "false"
	st.Attributes["preferred_owners.#"] = "0"
	cfg := vmCfg([]interface{}{moduleNIC("eth0", "")})
	cfg["state"] = "Running"
	cfg["preferred_owners"] = []interface{}{"hv1"}
	cfg["cluster_priority"] = "Low"
	if _, err := applyOnce(t, r, st, cfg, f); err != nil {
		t.Fatal(err)
	}
	if got := f.order(); got != "EnsureRole,SetOwners:HV1,SetPriority:Low" {
		t.Fatalf("re-add then owners then priority: %s", got)
	}
}

func TestUpdateClearsOwnersWithEmptyList(t *testing.T) {
	r := resourceHyperVMachineInstance()
	f := &fakeCluster{vmExists: true, roleExists: true, owners: []string{"HV1"}, state: api.VmState_Running}
	f.nics = []api.VmNetworkAdapter{{Name: "eth0", DynamicMacAddress: true}}
	st := upstreamMachineState(t, []interface{}{upstreamNIC("eth0", "")})
	st.Attributes["clustered"] = "true"
	st.Attributes["preferred_owners.#"] = "1"
	st.Attributes["preferred_owners.0"] = "HV1"
	cfg := vmCfg([]interface{}{moduleNIC("eth0", "")})
	cfg["state"] = "Running"
	cfg["preferred_owners"] = []interface{}{}
	if _, err := applyOnce(t, r, st, cfg, f); err != nil {
		t.Fatal(err)
	}
	if got := f.order(); got != "EnsureRole,SetOwners:" {
		t.Fatalf("an empty list must reach SetOwners as an empty set: %s", got)
	}
}

func TestUpdateWithStateUnsetRestoresPowerAfterStop(t *testing.T) {
	r := resourceHyperVMachineInstance()
	f := &fakeCluster{vmExists: true, roleExists: true, state: api.VmState_Running}
	f.nics = []api.VmNetworkAdapter{{Name: "eth0", DynamicMacAddress: true}}
	st := upstreamMachineState(t, []interface{}{upstreamNIC("eth0", "")})
	st.Attributes["clustered"] = "true"
	cfg := vmCfg([]interface{}{moduleNIC("eth0", "")})
	cfg["notes"] = "changed" // needs the VM Off
	if _, err := applyOnce(t, r, st, cfg, f); err != nil {
		t.Fatal(err)
	}
	// turned off for the change, then put back as it was (state is not managed)
	if got := f.order(); !strings.Contains(got, "Status:Off") || !strings.HasSuffix(got, "Status:Running") {
		t.Fatalf("%s", got)
	}
}

func TestUpdateWithStateUnsetAndStoppedVmStaysStopped(t *testing.T) {
	r := resourceHyperVMachineInstance()
	f := &fakeCluster{vmExists: true, roleExists: true, state: api.VmState_Off}
	f.nics = []api.VmNetworkAdapter{{Name: "eth0", DynamicMacAddress: true}}
	st := upstreamMachineState(t, []interface{}{upstreamNIC("eth0", "")})
	st.Attributes["state"] = "Off"
	st.Attributes["clustered"] = "true"
	cfg := vmCfg([]interface{}{moduleNIC("eth0", "")})
	cfg["notes"] = "changed"
	if _, err := applyOnce(t, r, st, cfg, f); err != nil {
		t.Fatal(err)
	}
	if f.has("Status:Running") {
		t.Fatalf("an unmanaged stopped VM must not be started: %s", f.order())
	}
}

func TestDeleteRemovesRoleBeforeVm(t *testing.T) {
	r := resourceHyperVMachineInstance()
	f := &fakeCluster{vmExists: true, roleExists: true, state: api.VmState_Running}
	st := upstreamMachineState(t, []interface{}{upstreamNIC("eth0", "")})
	d := &terraform.InstanceDiff{Destroy: true}
	if _, diags := r.Apply(context.Background(), st, d, f); diags.HasError() {
		t.Fatal(diags)
	}
	if got := f.order(); got != "RemoveRole,StopVM,DeleteVm" {
		t.Fatalf("role first (VM untouched), then upstream's delete: %s", got)
	}
}

func TestDeleteSingleHostHasNoClusterCalls(t *testing.T) {
	r := resourceHyperVMachineInstance()
	f := &singleHostFake{}
	st := upstreamMachineState(t, []interface{}{upstreamNIC("eth0", "")})
	if _, diags := r.Apply(context.Background(), st, &terraform.InstanceDiff{Destroy: true}, f); diags.HasError() {
		t.Fatal(diags)
	}
	if got := f.order(); got != "Status:Off,DeleteVm" {
		t.Fatalf("%s", got)
	}
}
