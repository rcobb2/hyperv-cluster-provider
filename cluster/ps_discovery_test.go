package cluster

import (
	"reflect"
	"strings"
	"testing"
)

func TestDiscoveryScriptsLocalAndUseCmdlets(t *testing.T) {
	for name, tc := range map[string]struct {
		script string
		cmdlet []string
	}{
		"vms":      {ScriptListVMs, []string{"Get-VM", "Get-VMNetworkAdapter", "Get-VMHardDiskDrive", "Get-VMNetworkAdapterVlan"}},
		"vmgroups": {ScriptListVMGroups, []string{"Get-ClusterGroup", "Get-ClusterResource", "Get-ClusterParameter"}},
		"groups":   {ScriptListGroups, []string{"Get-ClusterGroup", "Get-ClusterOwnerNode"}},
		"affinity": {ScriptListAffinity, []string{"Get-ClusterAffinityRule"}},
	} {
		for _, c := range tc.cmdlet {
			if !strings.Contains(tc.script, c) {
				t.Errorf("%s script lacks %s", name, c)
			}
		}
		if strings.Contains(tc.script, "-Cluster ") || strings.Contains(tc.script, "-ComputerName") {
			t.Errorf("%s script must run locally (no -Cluster / -ComputerName)", name)
		}
		if !strings.Contains(tc.script, "-InputObject") {
			t.Errorf("%s script must keep one-element arrays (ConvertTo-Json -InputObject)", name)
		}
	}
}

func TestParseVMsShapes(t *testing.T) {
	// single object, single NIC as object, single disk as string, null notes.
	one := `{"id":"AAAA","name":"vm1","state":"Running","generation":2,"processor_count":4,"memory_startup_bytes":4294967296,"dynamic_memory":true,"notes":null,` +
		`"network_adaptors":{"name":"Network Adapter","switch_name":"S","mac_address":"00155D357001","dynamic_mac_address":false,"vlan_id":12},"hard_disk_paths":"C:\\a.vhdx"}`
	got, err := ParseVMs(one)
	if err != nil || len(got) != 1 {
		t.Fatalf("%+v %v", got, err)
	}
	v := got[0]
	if v.Notes != "" || len(v.NICs) != 1 || v.NICs[0].VlanID != 12 || !reflect.DeepEqual([]string(v.Disks), []string{`C:\a.vhdx`}) {
		t.Fatalf("%+v", v)
	}
	// array, empty NICs and null disks.
	arr := `[{"id":"A","name":"a","state":"Off","network_adaptors":[],"hard_disk_paths":null},{"id":"B","name":"b","state":"Off"}]`
	got, err = ParseVMs(arr)
	if err != nil || len(got) != 2 || got[0].NICs == nil || len(got[1].NICs) != 0 || got[0].Disks == nil || got[1].Disks == nil {
		t.Fatalf("%+v %v", got, err)
	}
	for _, empty := range []string{"[]", "null"} {
		got, err = ParseVMs(empty)
		if err != nil || got == nil || len(got) != 0 {
			t.Fatalf("%q: %#v %v", empty, got, err)
		}
	}
	if _, err = ParseVMs("not json"); err == nil {
		t.Fatal("expected error")
	}
}

func TestParseGroupsShapes(t *testing.T) {
	got, err := ParseGroups(`{"name":"g","group_type":"VirtualMachine","owner_node":"hv1","state":"Online","priority":2000,"preferred_owners":"hv2"}`)
	if err != nil || len(got) != 1 || got[0].OwnerNode != "HV1" || !reflect.DeepEqual([]string(got[0].PreferredOwners), []string{"HV2"}) || got[0].Priority != 2000 {
		t.Fatalf("%+v %v", got, err)
	}
	got, err = ParseGroups(`[{"name":"a","group_type":"ClusterStorage","owner_node":null,"state":"Online","priority":0,"preferred_owners":["hv3","hv1","hv2"]},{"name":"b","preferred_owners":null}]`)
	if err != nil || len(got) != 2 || !reflect.DeepEqual([]string(got[0].PreferredOwners), []string{"HV3", "HV1", "HV2"}) || got[0].OwnerNode != "" || got[1].PreferredOwners == nil {
		t.Fatalf("%+v %v", got, err)
	}
	got, err = ParseGroups("[]")
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("%#v %v", got, err)
	}
}

func TestParseAffinityRulesShapes(t *testing.T) {
	got, err := ParseAffinityRules(`{"name":"r","rule_type":"DifferentNode","enabled":true,"soft_anti_affinity":false,"groups":"only"}`)
	if err != nil || len(got) != 1 || !reflect.DeepEqual([]string(got[0].Groups), []string{"only"}) || !got[0].Enabled {
		t.Fatalf("%+v %v", got, err)
	}
	got, err = ParseAffinityRules(`[{"name":"r","rule_type":"SameNode","groups":["b","a"]},{"name":"e","groups":null}]`)
	if err != nil || !reflect.DeepEqual([]string(got[0].Groups), []string{"a", "b"}) || got[1].Groups == nil {
		t.Fatalf("%+v %v", got, err)
	}
	got, err = ParseAffinityRules("[]")
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("%#v %v", got, err)
	}
}

func TestParseVMGroupsShapes(t *testing.T) {
	got, err := ParseVMGroups(`{"name":"vm1","vm_id":"X"}`)
	if err != nil || len(got) != 1 || got[0].VMID != "X" {
		t.Fatalf("%+v %v", got, err)
	}
	if got, err = ParseVMGroups("[]"); err != nil || len(got) != 0 {
		t.Fatalf("%+v %v", got, err)
	}
}
