package provider

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/hashicorp/go-cty/cty"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
	"github.com/hashicorp/terraform-plugin-sdk/v2/terraform"
	"github.com/rcobb2/hyperv-cluster-provider/api"
)

// stateFor builds the InstanceState upstream v1.2.1 would have stored after a
// Read: every attribute explicit, with overrides applied to the flatmap.
func stateFor(t *testing.T, r *schema.Resource, id string, raw map[string]interface{}, overrides map[string]string) *terraform.InstanceState {
	t.Helper()
	d := schema.TestResourceDataRaw(t, r.Schema, raw)
	d.SetId(id)
	st := d.State()
	if st == nil {
		t.Fatal("nil state")
	}
	for k, v := range overrides {
		st.Attributes[k] = v
	}
	return st
}

func assertNoDiff(t *testing.T, r *schema.Resource, st *terraform.InstanceState, cfg map[string]interface{}) {
	t.Helper()
	diff, err := r.Diff(context.Background(), st, terraform.NewResourceConfigRaw(cfg), nil)
	if err != nil {
		t.Fatalf("diff error: %v", err)
	}
	if diff != nil && !diff.Empty() {
		var lines []string
		for k, a := range diff.Attributes {
			lines = append(lines, fmt.Sprintf("%s: %q -> %q (computed=%v)", k, a.Old, a.New, a.NewComputed))
		}
		sort.Strings(lines)
		t.Fatalf("expected empty diff, got:\n%s", strings.Join(lines, "\n"))
	}
}

func diffOf(t *testing.T, r *schema.Resource, st *terraform.InstanceState, cfg map[string]interface{}) *terraform.InstanceDiff {
	t.Helper()
	diff, err := r.Diff(context.Background(), st, terraform.NewResourceConfigRaw(cfg), nil)
	if err != nil {
		t.Fatalf("diff error: %v", err)
	}
	return diff
}

// moduleNIC mirrors the hyperv_base_vm module's NIC block (primary or additional).
func moduleNIC(name string, static string) map[string]interface{} {
	n := map[string]interface{}{
		"name":         name,
		"switch_name":  "vlan100",
		"wait_for_ips": false,
		"vlan_id":      100,
		"vlan_access":  true,
	}
	if static == "" {
		n["dynamic_mac_address"] = true
	} else {
		n["dynamic_mac_address"] = false
		n["static_mac_address"] = static // module form: upper, no colons
	}
	return n
}

// upstreamNIC is what upstream stored (all attributes), with fields Hyper-V
// reports differently from upstream's hard-coded defaults.
func upstreamNIC(name string, static string) map[string]interface{} {
	n := moduleNIC(name, static)
	n["allow_teaming"] = "Off"
	n["iov_interrupt_moderation"] = "Default"
	n["iov_weight"] = 0
	n["is_legacy"] = false
	n["packet_direct_moderation_count"] = 64
	n["packet_direct_moderation_interval"] = 1000
	n["resource_pool_name"] = ""
	n["vmmq_enabled"] = true
	n["mandatory_feature_id"] = []interface{}{"feat-1"}
	return n
}

func machineConfig(nics []interface{}) map[string]interface{} {
	return map[string]interface{}{
		"name":                   "vm1",
		"path":                   `D:\VMs\`,
		"generation":             2,
		"static_memory":          true,
		"smart_paging_file_path": `D:\VMs\`,
		"snapshot_file_location": `D:\VMs\`,
		"network_adaptors":       nics,
		"vm_processor": []interface{}{map[string]interface{}{
			"hw_thread_count_per_core": 0,
			"maximum":                  100,
			"relative_weight":          100,
			"reserve":                  0,
		}},
	}
}

func machineState(t *testing.T, nics []interface{}, extra map[string]string) *terraform.InstanceState {
	r := resourceHyperVMachineInstance()
	raw := machineConfig(nics)
	raw["path"] = `d:\vms\vm1`
	raw["smart_paging_file_path"] = `d:\vms`
	raw["snapshot_file_location"] = `D:/VMs`
	raw["notes"] = "set by something else"
	raw["vm_processor"] = []interface{}{map[string]interface{}{
		"hw_thread_count_per_core":      0,
		"maximum":                       100,
		"relative_weight":               100,
		"reserve":                       0,
		"maximum_count_per_numa_node":   8,
		"maximum_count_per_numa_socket": 1,
	}}
	ov := map[string]string{}
	for i, n := range nics {
		m := n.(map[string]interface{})
		if m["static_mac_address"] == nil {
			// Hyper-V reports the dynamically assigned MAC.
			ov[fmt.Sprintf("network_adaptors.%d.static_mac_address", i)] = fmt.Sprintf("00155D0000%02X", i)
		} else {
			ov[fmt.Sprintf("network_adaptors.%d.static_mac_address", i)] = m["static_mac_address"].(string)
		}
	}
	for k, v := range extra {
		ov[k] = v
	}
	return stateFor(t, r, "vm1", raw, ov)
}

func TestMachineInstanceInternalValidate(t *testing.T) {
	if err := resourceHyperVMachineInstance().InternalValidate(nil, true); err != nil {
		t.Fatal(err)
	}
	if err := resourceHyperVVhd().InternalValidate(nil, true); err != nil {
		t.Fatal(err)
	}
}

func TestMachineInstanceNoDiffSingleNIC(t *testing.T) {
	r := resourceHyperVMachineInstance()
	st := machineState(t, []interface{}{upstreamNIC("eth0", "")}, nil)
	cfg := machineConfig([]interface{}{moduleNIC("eth0", "")})
	assertNoDiff(t, r, st, cfg)
}

func TestMachineInstanceNoDiffThreeNICsMixedMACs(t *testing.T) {
	r := resourceHyperVMachineInstance()
	// Hyper-V reports static MACs without separators in upper case; module
	// passes the same, but operators may also use ':'/'-' and lower case.
	st := machineState(t, []interface{}{
		upstreamNIC("eth0", ""),
		upstreamNIC("eth1", "00155D112233"),
		upstreamNIC("eth2", "00155D445566"),
	}, nil)
	cfg := machineConfig([]interface{}{
		moduleNIC("eth0", ""),
		moduleNIC("eth1", "00:15:5d:11:22:33"),
		moduleNIC("eth2", "00-15-5D-44-55-66"),
	})
	assertNoDiff(t, r, st, cfg)
}

func TestMachineInstanceStaticMacAdoptedAsDynamic(t *testing.T) {
	// Hyper-V still reports dynamic=true while the configured static MAC
	// equals the assigned MAC: dynamic_mac_address must not flip-flop.
	r := resourceHyperVMachineInstance()
	st := machineState(t, []interface{}{upstreamNIC("eth0", "00155D112233")}, map[string]string{
		"network_adaptors.0.dynamic_mac_address": "true",
	})
	cfg := machineConfig([]interface{}{moduleNIC("eth0", "00155D112233")})
	assertNoDiff(t, r, st, cfg)
}

func TestMachineInstanceRealMacChangeOnExistingNICNotApplied(t *testing.T) {
	// Create-only: a static MAC never changes after creation, even if config
	// disagrees (seen offline: five VMs whose tfvars MAC differs from the VM's).
	r := resourceHyperVMachineInstance()
	st := machineState(t, []interface{}{moduleNIC("eth0", "00155D357305")}, nil)
	d := diffOf(t, r, st, machineConfig([]interface{}{moduleNIC("eth0", "00155D357005")}))
	if d != nil && d.Attributes["network_adaptors.0.static_mac_address"] != nil {
		t.Fatalf("existing NIC's MAC must not be planned to change: %+v", d.Attributes["network_adaptors.0.static_mac_address"])
	}
}

func TestMachineInstancePrimordialPool(t *testing.T) {
	r := resourceHyperVMachineInstance()
	st := machineState(t, []interface{}{upstreamNIC("eth0", "")}, nil)
	nic := moduleNIC("eth0", "")
	nic["resource_pool_name"] = "Primordial"
	assertNoDiff(t, r, st, machineConfig([]interface{}{nic}))
}

func TestMachineInstanceGenerationOneUnsetDoesNotReplace(t *testing.T) {
	r := resourceHyperVMachineInstance()
	st := machineState(t, []interface{}{upstreamNIC("eth0", "")}, map[string]string{"generation": "1"})
	cfg := machineConfig([]interface{}{moduleNIC("eth0", "")})
	delete(cfg, "generation")
	assertNoDiff(t, r, st, cfg)
	// Create-only: even an explicit mismatch never replaces an existing VM
	// (rebuilding is an explicit `terraform apply -replace=...`).
	cfg["generation"] = 2
	if d := diffOf(t, r, st, cfg); d != nil && d.RequiresNew() {
		t.Fatalf("generation must not force replacement of an existing VM: %+v", d)
	}
}

func TestMachineInstanceNewResourceUnsetNICValues(t *testing.T) {
	// On create, unset Optional+Computed NIC attributes are computed (unknown),
	// and the expander sees Hyper-V's own defaults (zero values).
	r := resourceHyperVMachineInstance()
	d := diffOf(t, r, nil, machineConfig([]interface{}{moduleNIC("eth0", "")}))
	for _, k := range []string{"allow_teaming", "iov_weight", "vmmq_enabled", "is_legacy"} {
		a := d.Attributes["network_adaptors.0."+k]
		if a == nil || !a.NewComputed {
			t.Errorf("%s should be computed on create, got %+v", k, a)
		}
	}
}

func TestPathSuppression(t *testing.T) {
	r := resourceHyperVMachineInstance()
	for _, attr := range []string{"smart_paging_file_path", "snapshot_file_location"} {
		f := r.Schema[attr].DiffSuppressFunc
		if f == nil {
			t.Fatalf("%s has no DiffSuppressFunc", attr)
		}
		for _, c := range [][2]string{{`D:\VMs`, `d:\vms\`}, {`d:\vms\`, `D:/VMs`}, {`D:\VMs`, `D:\VMs`}} {
			if !f(attr, c[0], c[1], nil) {
				t.Errorf("%s: %q vs %q should be suppressed", attr, c[0], c[1])
			}
		}
		if f(attr, `D:\VMs`, `E:\VMs`, nil) {
			t.Errorf("%s: different drive must not be suppressed", attr)
		}
	}
}

func vhdRaw() map[string]interface{} {
	return map[string]interface{}{"path": `D:\VMs\vm1\vm1.vhdx`}
}

func TestVhdSourceCreateOnly(t *testing.T) {
	r := resourceHyperVVhd()
	st := stateFor(t, r, `D:\VMs\vm1\vm1.vhdx`, vhdRaw(), map[string]string{"vhd_type": "Dynamic", "size": "1073741824"})
	cfg := map[string]interface{}{
		"path":   `D:\VMs\vm1\vm1.vhdx`,
		"source": `\\nas\templates\new-template.vhdx`,
		"size":   1073741824,
	}
	assertNoDiff(t, r, st, cfg)
	// A stale, different source recorded in state is also ignored.
	st.Attributes["source"] = `\\nas\templates\old.vhdx`
	assertNoDiff(t, r, st, cfg)
	// On create the source is part of the diff.
	d := diffOf(t, r, nil, cfg)
	if d == nil || d.Attributes["source"] == nil {
		t.Fatalf("source must be present on create: %+v", d)
	}
}

func TestVhdTypeNeverAppliedOnExisting(t *testing.T) {
	r := resourceHyperVVhd()
	// Adopted Fixed disk, module sets Dynamic.
	st := stateFor(t, r, `D:\d.vhdx`, map[string]interface{}{"path": `D:\d.vhdx`, "vhd_type": "Fixed", "size": 4096}, nil)
	assertNoDiff(t, r, st, map[string]interface{}{"path": `D:\d.vhdx`, "vhd_type": "Dynamic", "size": 4096})
	// Unset on adopted disk: keeps what is read.
	assertNoDiff(t, r, st, map[string]interface{}{"path": `D:\d.vhdx`, "size": 4096})
	// Differencing disks from the module (vhd_type + parent_path).
	st2 := stateFor(t, r, `D:\c.vhdx`, map[string]interface{}{"path": `D:\c.vhdx`, "vhd_type": "Differencing", "parent_path": `D:\p.vhdx`}, nil)
	assertNoDiff(t, r, st2, map[string]interface{}{"path": `D:\c.vhdx`, "vhd_type": "Differencing", "parent_path": `D:\p.vhdx`})
	// The CustomizeDiff warning hook must not error without raw config.
	if _, err := r.Diff(context.Background(), st, terraform.NewResourceConfigRaw(map[string]interface{}{"path": `D:\d.vhdx`, "vhd_type": "Dynamic", "size": 4096}), nil); err != nil {
		t.Fatal(err)
	}
}

func TestResolveVhdType(t *testing.T) {
	if got := resolveVhdType("", ""); got.String() != "Dynamic" {
		t.Errorf("unset -> %v", got)
	}
	if got := resolveVhdType("", `D:\p.vhdx`); got.String() != "Differencing" {
		t.Errorf("unset with parent -> %v", got)
	}
	if got := resolveVhdType("Fixed", ""); got.String() != "Fixed" {
		t.Errorf("Fixed -> %v", got)
	}
}

// TestModuleIgnoreChangesCovered maps every attribute terraform-hyperv's
// hyperv_base_vm module lists in lifecycle.ignore_changes to the schema-level
// fix, and checks the schema still carries that fix.
func TestModuleIgnoreChangesCovered(t *testing.T) {
	type check func(*schema.Schema) bool
	computed := func(s *schema.Schema) bool { return s.Optional && s.Computed && s.Default == nil }
	suppress := func(s *schema.Schema) bool { return s.DiffSuppressFunc != nil }
	computedForceNew := func(s *schema.Schema) bool { return computed(s) && s.ForceNew }
	computedOrSuppress := func(s *schema.Schema) bool { return computed(s) || suppress(s) }

	machine := resourceHyperVMachineInstance().Schema
	nic := machine["network_adaptors"].Elem.(*schema.Resource).Schema
	proc := machine["vm_processor"].Elem.(*schema.Resource).Schema
	vhd := resourceHyperVVhd().Schema

	cases := []struct {
		name string
		s    *schema.Schema
		fix  string
		ok   check
	}{
		{"machine.notes", machine["notes"], "Optional+Computed", computed},
		{"machine.generation", machine["generation"], "Optional+Computed, ForceNew", computedForceNew},
		{"machine.path", machine["path"], "DiffSuppress (case/trailing slash)", suppress},
		{"machine.smart_paging_file_path", machine["smart_paging_file_path"], "DiffSuppress (case/trailing slash)", suppress},
		{"machine.snapshot_file_location", machine["snapshot_file_location"], "DiffSuppress (case/trailing slash)", suppress},
		{"nic.allow_teaming", nic["allow_teaming"], "Optional+Computed", computed},
		{"nic.dynamic_mac_address", nic["dynamic_mac_address"], "DiffSuppress", suppress},
		{"nic.iov_interrupt_moderation", nic["iov_interrupt_moderation"], "Optional+Computed", computed},
		{"nic.iov_weight", nic["iov_weight"], "Optional+Computed", computed},
		{"nic.is_legacy", nic["is_legacy"], "Optional+Computed", computed},
		{"nic.mandatory_feature_id", nic["mandatory_feature_id"], "Optional+Computed", computed},
		{"nic.packet_direct_moderation_count", nic["packet_direct_moderation_count"], "Optional+Computed", computed},
		{"nic.packet_direct_moderation_interval", nic["packet_direct_moderation_interval"], "Optional+Computed", computed},
		{"nic.resource_pool_name", nic["resource_pool_name"], "Optional+Computed, DiffSuppress", func(s *schema.Schema) bool { return computed(s) && suppress(s) }},
		{"nic.static_mac_address", nic["static_mac_address"], "DiffSuppress (MAC normalised)", suppress},
		{"nic.vmmq_enabled", nic["vmmq_enabled"], "Optional+Computed", computed},
		{"vm_processor.maximum_count_per_numa_node", proc["maximum_count_per_numa_node"], "Optional+Computed", computedOrSuppress},
		{"vm_processor.maximum_count_per_numa_socket", proc["maximum_count_per_numa_socket"], "Optional+Computed", computedOrSuppress},
		{"vm_processor.hw_thread_count_per_core", proc["hw_thread_count_per_core"], "Optional+Computed", computed},
		{"vm_processor.reserve", proc["reserve"], "Optional+Computed", computed},
		{"vhd.source", vhd["source"], "DiffSuppress when exists", suppress},
		{"vhd.vhd_type", vhd["vhd_type"], "Optional+Computed, DiffSuppress when exists", func(s *schema.Schema) bool { return computed(s) && suppress(s) }},
	}
	for _, c := range cases {
		if c.s == nil {
			t.Errorf("%s: missing from schema", c.name)
			continue
		}
		if !c.ok(c.s) {
			t.Errorf("%s: schema does not carry fix %q", c.name, c.fix)
		}
	}
}

func TestNewNICUnsetUsesUpstreamDefaultsInExpand(t *testing.T) {
	r := resourceHyperVMachineInstance()
	d := schema.TestResourceDataRaw(t, r.Schema, machineConfig([]interface{}{moduleNIC("eth0", ""), moduleNIC("eth1", "")}))
	// Unset on every new NIC (unknown in plan).
	got, err := api.ExpandNetworkAdaptersWith(d, func(int, string) bool { return true })
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("want 2 NICs, got %d", len(got))
	}
	for i, n := range got {
		if n.AllowTeaming.String() != "On" || n.IovWeight != 100 || n.IovInterruptModeration.String() != "Off" {
			t.Errorf("nic %d: got teaming=%v iov_weight=%d moderation=%v, want On/100/Off", i, n.AllowTeaming, n.IovWeight, n.IovInterruptModeration)
		}
	}
	// Known values (existing NICs / explicit config) are untouched.
	got, _ = api.ExpandNetworkAdaptersWith(d, func(int, string) bool { return false })
	if got[0].IovInterruptModeration.String() != "Default" || got[0].IovWeight != 0 {
		t.Errorf("known values must not be overridden: %+v", got[0])
	}
}

func TestNicAttrUnknownInPlan(t *testing.T) {
	nicT := cty.Object(map[string]cty.Type{"allow_teaming": cty.String, "iov_weight": cty.Number})
	plan := cty.ObjectVal(map[string]cty.Value{"network_adaptors": cty.ListVal([]cty.Value{
		cty.ObjectVal(map[string]cty.Value{"allow_teaming": cty.StringVal("Off"), "iov_weight": cty.NumberIntVal(0)}),
		cty.ObjectVal(map[string]cty.Value{"allow_teaming": cty.UnknownVal(cty.String), "iov_weight": cty.UnknownVal(cty.Number)}),
	})})
	_ = nicT
	if api.NicAttrUnknownInPlan(plan, 0, "allow_teaming") || api.NicAttrUnknownInPlan(plan, 0, "iov_weight") {
		t.Error("existing NIC (known) must not be treated as unset")
	}
	if !api.NicAttrUnknownInPlan(plan, 1, "allow_teaming") || !api.NicAttrUnknownInPlan(plan, 1, "iov_weight") {
		t.Error("new NIC (unknown) must be treated as unset")
	}
	if api.NicAttrUnknownInPlan(cty.NullVal(plan.Type()), 0, "allow_teaming") {
		t.Error("null plan")
	}
}

func TestExistingStateAnyValueConfigUnsetNoDiff(t *testing.T) {
	r := resourceHyperVMachineInstance()
	for _, v := range []struct {
		teaming, mod string
		weight       int
	}{{"On", "Off", 100}, {"Off", "Adaptive", 0}, {"On", "High", 37}} {
		nic := upstreamNIC("eth0", "")
		nic["allow_teaming"], nic["iov_interrupt_moderation"], nic["iov_weight"] = v.teaming, v.mod, v.weight
		st := machineState(t, []interface{}{nic, upstreamNIC("eth1", "")}, nil)
		assertNoDiff(t, r, st, machineConfig([]interface{}{moduleNIC("eth0", ""), moduleNIC("eth1", "")}))
	}
}

// Settings blocks omitted from config keep what Hyper-V reports instead of
// planning their removal (seen live: a config without vm_firmware planned to
// remove the Gen 2 firmware settings).
func TestMachineInstanceOmittedSettingsBlocksDoNotDiff(t *testing.T) {
	nics := []interface{}{moduleNIC("primary", "00155D357000")}
	st := machineState(t, nics, map[string]string{
		"vm_firmware.#":                          "1",
		"vm_firmware.0.enable_secure_boot":       "On",
		"vm_firmware.0.secure_boot_template":     "MicrosoftWindows",
		"vm_firmware.0.console_mode":             "Default",
		"vm_firmware.0.pause_after_boot_failure": "Off",
		"integration_services.%":                 "1",
		"integration_services.Heartbeat":         "true",
	})
	cfg := machineConfig(nics)
	delete(cfg, "vm_processor")
	// Raw config is what real Terraform sends; the suppression depends on it.
	assertNoDiffRaw(t, resourceHyperVMachineInstance(), st, cfg, &fakeExt{})
	// A block that IS in config still diffs normally.
	cfg2 := machineConfig(nics)
	cfg2["vm_processor"] = []interface{}{map[string]interface{}{"hw_thread_count_per_core": 0, "maximum": 50, "relative_weight": 100, "reserve": 0}}
	if d, err := diffRaw(t, resourceHyperVMachineInstance(), st, cfg2, &fakeExt{}); err != nil || d == nil || d.Attributes["vm_processor.0.maximum"] == nil {
		t.Fatalf("a configured vm_processor change must still diff: %v %v", d, err)
	}
}

// Clustering sets AutomaticStartAction = Nothing; an unset config must not
// plan it back to the upstream default (seen live on afftest-p02).
func TestAutomaticStartActionOmittedKeepsClusterValue(t *testing.T) {
	nics := []interface{}{moduleNIC("primary", "00155D357000")}
	st := machineState(t, nics, map[string]string{"automatic_start_action": "Nothing"})
	cfg := machineConfig(nics)
	assertNoDiffRaw(t, resourceHyperVMachineInstance(), st, cfg, &fakeExt{})
	cfg["automatic_start_action"] = "Start"
	if d, err := diffRaw(t, resourceHyperVMachineInstance(), st, cfg, &fakeExt{}); err != nil || d == nil || d.Attributes["automatic_start_action"] == nil {
		t.Fatalf("an explicit value must still diff: %v %v", d, err)
	}
}

// Adopted VMs live elsewhere than the module computes; the location of an
// existing VM must never force a replacement (seen offline on dc03).
func TestExistingVMPathsAreCreateOnly(t *testing.T) {
	nics := []interface{}{moduleNIC("primary", "00155D357000")}
	st := machineState(t, nics, map[string]string{
		"path":                   `C:\ClusterStorage\Volume3\DC03\DC03`,
		"smart_paging_file_path": `C:\ClusterStorage\Volume3\DC03`,
		"snapshot_file_location": `C:\ClusterStorage\Volume3\DC03`,
	})
	cfg := machineConfig(nics)
	cfg["path"] = `C:\ClusterStorage\Volume1\dc03`
	cfg["smart_paging_file_path"] = `C:\ClusterStorage\Volume1\dc03`
	cfg["snapshot_file_location"] = `C:\ClusterStorage\Volume1\dc03`
	assertNoDiffRaw(t, resourceHyperVMachineInstance(), st, cfg, &fakeExt{})
}

func TestMandatoryFeatureIdEmptyNoDiff(t *testing.T) {
	nic := moduleNIC("primary", "00155D357000")
	nic["mandatory_feature_id"] = []interface{}{}
	st := machineState(t, []interface{}{moduleNIC("primary", "00155D357000")}, nil)
	assertNoDiffRaw(t, resourceHyperVMachineInstance(), st, machineConfig([]interface{}{nic}), &fakeExt{})
}

// Existing VMs/NICs: generation, MACs and case-only name differences never
// plan a change (seen offline on app03, app04, app02).
func TestExistingVMCreateOnlyIdentity(t *testing.T) {
	nics := []interface{}{moduleNIC("primary", "00155D357305")}
	st := machineState(t, nics, map[string]string{"generation": "1", "name": "App02"})
	cfg := machineConfig([]interface{}{moduleNIC("primary", "00155D357005")})
	cfg["generation"] = 2
	cfg["name"] = "app02"
	assertNoDiffRaw(t, resourceHyperVMachineInstance(), st, cfg, &fakeExt{})
	// A NEW second NIC on the existing VM still gets its configured MAC.
	cfg["network_adaptors"] = []interface{}{moduleNIC("primary", "00155D357005"), moduleNIC("second", "00155D357099")}
	d, err := diffRaw(t, resourceHyperVMachineInstance(), st, cfg, &fakeExt{})
	if err != nil || d == nil || d.Attributes["network_adaptors.1.static_mac_address"] == nil {
		t.Fatalf("a new NIC's MAC must still be planned: %v %v", d, err)
	}
}
