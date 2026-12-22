package provider

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-sdk/v2/diag"
	"github.com/hashicorp/terraform-plugin-sdk/v2/terraform"

	"github.com/rcobb2/hyperv-cluster-provider/cluster"
	"github.com/rcobb2/hyperv-cluster-provider/clusterclient"
)

type fakePower struct {
	clusterclient.Ext
	state string
	gone  bool
	calls []string
	nodes []clusterclient.NodeFacts
	warns []string
	csvs  []cluster.CSV
	sw    *clusterclient.SwitchReport
	swArg []string
}

func (f *fakePower) PowerState(context.Context, string) (string, bool, error) {
	return f.state, !f.gone, nil
}
func (f *fakePower) StartVM(context.Context, string) error {
	f.calls = append(f.calls, "start")
	f.state = "Running"
	return nil
}
func (f *fakePower) StopVM(_ context.Context, _ string, t int) error {
	f.calls = append(f.calls, fmt.Sprintf("stop:%d", t))
	f.state = "Off"
	return nil
}
func (f *fakePower) Nodes(context.Context) ([]clusterclient.NodeFacts, []string, error) {
	return f.nodes, f.warns, nil
}
func (f *fakePower) Switches(_ context.Context, names []string) (*clusterclient.SwitchReport, error) {
	f.swArg = names
	return f.sw, nil
}
func (f *fakePower) CSVs(context.Context) ([]cluster.CSV, error) { return f.csvs, nil }

func powerApply(t *testing.T, st *terraform.InstanceState, cfg map[string]interface{}, meta interface{}) (*terraform.InstanceState, error) {
	t.Helper()
	r := resourceHyperVVmPower()
	d, err := diffRaw(t, r, st, cfg, meta)
	if err != nil {
		t.Fatal(err)
	}
	if st != nil && st.ID == "" {
		st = nil
	}
	out, diags := r.Apply(context.Background(), st, d, meta)
	if diags.HasError() {
		return out, fmt.Errorf("%v", diags)
	}
	return out, nil
}

func TestVmPowerStartStopReadGoneDelete(t *testing.T) {
	r := resourceHyperVVmPower()
	f := &fakePower{state: "Off"}
	st, err := powerApply(t, nil, map[string]interface{}{"vm_name": "vm1", "state": "Running"}, f)
	if err != nil || len(f.calls) != 1 || f.calls[0] != "start" || st.Attributes["state"] != "Running" || st.ID != "vm1" {
		t.Fatalf("create: %v %v %+v", err, f.calls, st)
	}
	// already in the wanted state: nothing to do
	f.calls = nil
	if _, err := powerApply(t, nil, map[string]interface{}{"vm_name": "vm1", "state": "Running"}, f); err != nil || len(f.calls) != 0 {
		t.Fatalf("idempotent create: %v %v", err, f.calls)
	}
	// update to Off uses the configured shutdown timeout (default 300)
	st, err = powerApply(t, st, map[string]interface{}{"vm_name": "vm1", "state": "Off"}, f)
	if err != nil || len(f.calls) != 1 || f.calls[0] != "stop:300" || st.Attributes["state"] != "Off" {
		t.Fatalf("stop: %v %v", err, f.calls)
	}
	f.calls = nil
	f.state = "Running"
	if _, err = powerApply(t, st, map[string]interface{}{"vm_name": "vm1", "state": "Off", "shutdown_timeout_seconds": 45}, f); err != nil || f.calls[0] != "stop:45" {
		t.Fatalf("%v %v", err, f.calls)
	}
	// Read reports drift and a vanished VM
	f.state = "Running"
	rd, diags := r.RefreshWithoutUpgrade(context.Background(), st, f)
	if diags.HasError() || rd.Attributes["state"] != "Running" {
		t.Fatalf("read: %v %+v", diags, rd)
	}
	f.gone = true
	rd, diags = r.RefreshWithoutUpgrade(context.Background(), st, f)
	if diags.HasError() || rd != nil && rd.ID != "" {
		t.Fatalf("gone VM must leave state: %v %+v", diags, rd)
	}
	// Delete is a no-op: the VM keeps running
	f.gone, f.state, f.calls = false, "Running", nil
	if _, diags := r.Apply(context.Background(), st, &terraform.InstanceDiff{Destroy: true}, f); diags.HasError() || len(f.calls) != 0 || f.state != "Running" {
		t.Fatalf("delete must not touch the VM: %v %v %s", diags, f.calls, f.state)
	}
}

func TestVmPowerRejectsMissingVmAndSingleHost(t *testing.T) {
	f := &fakePower{gone: true}
	if _, err := powerApply(t, nil, map[string]interface{}{"vm_name": "vm1", "state": "Running"}, f); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("%v", err)
	}
	if _, err := powerApply(t, nil, map[string]interface{}{"vm_name": "vm1", "state": "Running"}, &hostOnlyClient{}); err == nil || !strings.Contains(err.Error(), "cluster mode") {
		t.Fatalf("single-host must be rejected: %v", err)
	}
	r := resourceHyperVVmPower()
	if d := r.Schema["state"].ValidateDiagFunc("Paused", nil); !d.HasError() {
		t.Fatal("only Running|Off")
	}
	if d := r.Schema["vm_name"].ValidateDiagFunc("bad name", nil); !d.HasError() {
		t.Fatal("vm_name is validated")
	}
	if !r.Schema["vm_name"].ForceNew {
		t.Fatal("vm_name must be ForceNew")
	}
}

func TestNodesAndCsvsDataSources(t *testing.T) {
	f := &fakePower{
		nodes: []clusterclient.NodeFacts{
			{Name: "HV1", State: "Up", MemoryTotalBytes: 1 << 40, MemoryAvailableBytes: 1 << 39, LogicalProcessors: 64, Known: true},
			{Name: "HV2", State: "Down"},
		},
		warns: []string{"node HV2: state Down, capacity not read"},
		csvs: []cluster.CSV{
			{Key: "Volume2", Name: "Cluster Disk 2", Path: `C:\ClusterStorage\Volume2`, State: "Online", OwnerNode: "HV1", SizeBytes: 100, FreeBytes: 40},
		},
	}
	ds := dataSourceHyperVNodes()
	d := ds.TestResourceData()
	if diags := ds.ReadContext(context.Background(), d, f); diags.HasError() || len(diags) != 1 {
		t.Fatalf("want one warning and no error: %v", diags)
	}
	if d.Get("nodes.0.name") != "HV1" || d.Get("nodes.0.memory_total_bytes") != 1<<40 || d.Get("nodes.0.logical_processors") != 64 || d.Get("nodes.1.state") != "Down" || d.Get("nodes.1.memory_total_bytes") != 0 {
		t.Fatalf("%v", d.State().Attributes)
	}
	cs := dataSourceHyperVCsvs()
	d = cs.TestResourceData()
	if diags := cs.ReadContext(context.Background(), d, f); diags.HasError() {
		t.Fatal(diags)
	}
	if d.Get("csvs.0.key") != "Volume2" || d.Get("csvs.0.free_bytes") != 40 || d.Get("csvs.0.owner_node") != "HV1" {
		t.Fatalf("%v", d.State().Attributes)
	}
	for name, read := range map[string]func() error{
		"nodes": func() error {
			dd := ds.TestResourceData()
			return diagErr(ds.ReadContext(context.Background(), dd, &hostOnlyClient{}))
		},
		"csvs": func() error {
			dd := cs.TestResourceData()
			return diagErr(cs.ReadContext(context.Background(), dd, &hostOnlyClient{}))
		},
	} {
		if err := read(); err == nil || !strings.Contains(err.Error(), "cluster mode") {
			t.Errorf("%s: single-host must be rejected: %v", name, err)
		}
	}
}

func TestProviderRegistersStep4Types(t *testing.T) {
	p := New("test", "none")()
	if p.ResourcesMap["hyperv_vm_power"] == nil || p.DataSourcesMap["hyperv_nodes"] == nil || p.DataSourcesMap["hyperv_csvs"] == nil {
		t.Fatal("hyperv_vm_power / hyperv_nodes / hyperv_csvs must be registered")
	}
	if p.DataSourcesMap["hyperv_vhd"] == nil {
		t.Fatal("upstream hyperv_vhd stays")
	}
}

func diagErr(d diag.Diagnostics) error {
	if d.HasError() {
		return fmt.Errorf("%v", d)
	}
	return nil
}

func TestSwitchesDataSource(t *testing.T) {
	f := &fakePower{sw: &clusterclient.SwitchReport{
		Rows: []clusterclient.SwitchRow{
			{Node: "HV1", Switch: cluster.Switch{Name: "VM Traffic Switch", SwitchType: "External", NetAdapterNames: []string{"A", "B"}, EmbeddedTeamingEnabled: true, BandwidthReservationMode: "Absolute", DefaultFlowMinimumBandwidthAbsolute: 5000000000, IovEnabled: true}},
		},
		Missing:     []clusterclient.SwitchMissing{{Name: "VM Traffic Switch", NodesMissing: []string{"HV2"}}},
		Unreachable: []string{"HV3"},
	}}
	ds := dataSourceHyperVSwitches()
	if err := ds.InternalValidate(nil, false); err != nil {
		t.Fatal(err)
	}
	d := ds.TestResourceData()
	if err := d.Set("names", []interface{}{"VM Traffic Switch"}); err != nil {
		t.Fatal(err)
	}
	diags := ds.ReadContext(context.Background(), d, f)
	if diags.HasError() || len(diags) != 1 || diags[0].Severity != diag.Warning || !strings.Contains(diags[0].Summary, "HV3") {
		t.Fatalf("want one warning for HV3: %v", diags)
	}
	if len(f.swArg) != 1 || f.swArg[0] != "VM Traffic Switch" {
		t.Fatalf("names not passed: %v", f.swArg)
	}
	if d.Get("switches.0.node") != "HV1" || d.Get("switches.0.net_adapter_names.1") != "B" || d.Get("switches.0.default_flow_minimum_bandwidth_absolute") != 5000000000 ||
		d.Get("switches.0.iov_enabled") != true || d.Get("missing.0.nodes_missing.0") != "HV2" || d.Get("unreachable_nodes.0") != "HV3" {
		t.Fatalf("%v", d.State().Attributes)
	}
	dd := ds.TestResourceData()
	if err := diagErr(ds.ReadContext(context.Background(), dd, &hostOnlyClient{})); err == nil || !strings.Contains(err.Error(), "cluster mode") {
		t.Fatalf("single-host must be rejected: %v", err)
	}
	if New("test", "none")().DataSourcesMap["hyperv_switches"] == nil {
		t.Fatal("hyperv_switches must be registered")
	}
}
