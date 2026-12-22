package cluster

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// Scripts and parsers for the facts data sources hyperv_vms,
// hyperv_cluster_groups and hyperv_affinity_rules. Like the rest of this
// package they never pass -Cluster. Written from the cmdlet documentation,
// not verified live.
//
// Every list is emitted with ConvertTo-Json -InputObject so a one-element
// array stays an array; the parsers still accept a bare object (and, for
// string lists, a bare string) because that is what a pipeline would give.

const discoveryPrelude = "$ErrorActionPreference='Stop';$ProgressPreference='SilentlyContinue'\n"

// ScriptListVMs lists the VMs hosted by the node it runs on, with their NICs
// and disks. vlan_id is the access VLAN (0 for untagged, trunk or private).
const ScriptListVMs = discoveryPrelude +
	"$vms = @(Get-VM | ForEach-Object {\n" +
	"  $v = $_\n" +
	"  $nics = @(Get-VMNetworkAdapter -VM $v | ForEach-Object {\n" +
	"    $n = $_\n" +
	"    $vl = Get-VMNetworkAdapterVlan -VMNetworkAdapter $n -ErrorAction SilentlyContinue\n" +
	`    @{name="$($n.Name)"; switch_name="$($n.SwitchName)"; mac_address="$($n.MacAddress)"; dynamic_mac_address=[bool]$n.DynamicMacAddressEnabled; vlan_id=[int]$vl.AccessVlanId}` + "\n" +
	"  })\n" +
	`  $disks = @(Get-VMHardDiskDrive -VM $v | ForEach-Object { "$($_.Path)" })` + "\n" +
	`  @{id="$($v.Id)"; name="$($v.Name)"; state="$($v.State)"; generation=[int]$v.Generation; processor_count=[int]$v.ProcessorCount; memory_startup_bytes=[int64]$v.MemoryStartup; dynamic_memory=[bool]$v.DynamicMemoryEnabled; notes="$($v.Notes)"; network_adaptors=$nics; hard_disk_paths=$disks}` + "\n" +
	"})\n" +
	"ConvertTo-Json -Compress -Depth 6 -InputObject $vms\n"

// ScriptListVMGroups lists the cluster groups of type VirtualMachine with the
// VmId of their "Virtual Machine" resource ("" if none), in one call.
const ScriptListVMGroups = discoveryPrelude +
	"$ids = @{}\n" +
	"Get-ClusterResource | Where-Object { $_.ResourceType -eq 'Virtual Machine' } | ForEach-Object {\n" +
	`  $ids["$($_.OwnerGroup.Name)"] = "$((Get-ClusterParameter -InputObject $_ -Name VmId).Value)"` + "\n" +
	"}\n" +
	"$g = @(Get-ClusterGroup | Where-Object { \"$($_.GroupType)\" -eq 'VirtualMachine' } | ForEach-Object {\n" +
	`  $vid = $ids["$($_.Name)"]; if (-not $vid) { $vid = '' }` + "\n" +
	`  @{name="$($_.Name)"; vm_id="$vid"}` + "\n" +
	"})\n" +
	"ConvertTo-Json -Compress -Depth 4 -InputObject $g\n"

// ScriptListGroups lists every cluster group with its preferred owners
// (Get-ClusterOwnerNode, upper case, in cluster order), in one call.
const ScriptListGroups = discoveryPrelude +
	"$g = @(Get-ClusterGroup | ForEach-Object {\n" +
	"  $grp = $_\n" +
	`  $o = @((Get-ClusterOwnerNode -Group $grp.Name).OwnerNodes | ForEach-Object { "$($_.Name)".ToUpper() })` + "\n" +
	`  @{name="$($grp.Name)"; group_type="$($grp.GroupType)"; owner_node="$($grp.OwnerNode.Name)".ToUpper(); state="$($grp.State)"; priority=[int]$grp.Priority; preferred_owners=$o}` + "\n" +
	"})\n" +
	"ConvertTo-Json -Compress -Depth 4 -InputObject $g\n"

// ScriptListAffinity lists every affinity rule. The cmdlet has no -Cluster
// parameter.
const ScriptListAffinity = discoveryPrelude +
	"$r = @(Get-ClusterAffinityRule | ForEach-Object {\n" +
	`  @{name="$($_.Name)"; rule_type="$($_.RuleType)"; enabled=[bool]$_.Enabled; soft_anti_affinity=[bool]$_.SoftAntiAffinity; groups=@($_.Groups | ForEach-Object { "$_" })}` + "\n" +
	"})\n" +
	"ConvertTo-Json -Compress -Depth 4 -InputObject $r\n"

// decodeMany decodes null, a single object or an array of objects.
func decodeMany[T any](stdout, what string) ([]T, error) {
	var raw json.RawMessage
	if err := ParseJSON(stdout, &raw); err != nil {
		return nil, err
	}
	return decodeRaw[T](raw, what)
}

func decodeRaw[T any](raw json.RawMessage, what string) ([]T, error) {
	t := strings.TrimSpace(string(raw))
	var out []T
	switch {
	case t == "" || t == "null":
		return []T{}, nil
	case t[0] == '{':
		var one T
		if err := json.Unmarshal(raw, &one); err != nil {
			return nil, fmt.Errorf("parsing %s output: %w", what, err)
		}
		return []T{one}, nil
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("parsing %s output: %w", what, err)
	}
	if out == nil {
		out = []T{}
	}
	return out, nil
}

// VMNIC is one network adapter of a VM.
type VMNIC struct {
	Name       string `json:"name"`
	SwitchName string `json:"switch_name"`
	MAC        string `json:"mac_address"` // as reported; use ColonMAC for display
	DynamicMAC bool   `json:"dynamic_mac_address"`
	VlanID     int64  `json:"vlan_id"`
}

// VMRow is one VM as one node reports it.
type VMRow struct {
	ID                 string     `json:"id"`
	Name               string     `json:"name"`
	State              string     `json:"state"`
	Generation         int64      `json:"generation"`
	ProcessorCount     int64      `json:"processor_count"`
	MemoryStartupBytes int64      `json:"memory_startup_bytes"`
	DynamicMemory      bool       `json:"dynamic_memory"`
	Notes              string     `json:"notes"`
	NICs               []VMNIC    `json:"-"`
	Disks              StringList `json:"hard_disk_paths"`
}

// ParseVMs decodes ScriptListVMs output: an array, a bare object, or null;
// network_adaptors and hard_disk_paths may likewise be an object/string or
// null.
func ParseVMs(stdout string) ([]VMRow, error) {
	type wire struct {
		VMRow
		NICs json.RawMessage `json:"network_adaptors"`
	}
	ws, err := decodeMany[wire](stdout, "Get-VM")
	if err != nil {
		return nil, err
	}
	out := make([]VMRow, 0, len(ws))
	for _, w := range ws {
		r := w.VMRow
		nics, err := decodeRaw[VMNIC](w.NICs, "Get-VMNetworkAdapter")
		if err != nil {
			return nil, err
		}
		r.NICs = nics
		if r.Disks == nil {
			r.Disks = StringList{}
		}
		out = append(out, r)
	}
	return out, nil
}

// VMGroupRow is a VirtualMachine-type cluster group with its VM's Id.
type VMGroupRow struct {
	Name string `json:"name"`
	VMID string `json:"vm_id"`
}

// ParseVMGroups decodes ScriptListVMGroups output.
func ParseVMGroups(stdout string) ([]VMGroupRow, error) {
	return decodeMany[VMGroupRow](stdout, "Get-ClusterGroup")
}

// GroupRow is one cluster group.
type GroupRow struct {
	Name            string     `json:"name"`
	GroupType       string     `json:"group_type"`
	OwnerNode       string     `json:"owner_node"`
	State           string     `json:"state"`
	Priority        int64      `json:"priority"`
	PreferredOwners StringList `json:"preferred_owners"`
}

// ParseGroups decodes ScriptListGroups output. Owners are upper-cased and
// never nil; their order (cluster order) is kept.
func ParseGroups(stdout string) ([]GroupRow, error) {
	gs, err := decodeMany[GroupRow](stdout, "Get-ClusterGroup")
	if err != nil {
		return nil, err
	}
	for i := range gs {
		gs[i].OwnerNode = strings.ToUpper(gs[i].OwnerNode)
		owners := StringList{}
		for _, o := range gs[i].PreferredOwners {
			owners = append(owners, strings.ToUpper(o))
		}
		gs[i].PreferredOwners = owners
	}
	return gs, nil
}

// AffinityRuleRow is one affinity rule.
type AffinityRuleRow struct {
	Name             string     `json:"name"`
	RuleType         string     `json:"rule_type"`
	Enabled          bool       `json:"enabled"`
	SoftAntiAffinity bool       `json:"soft_anti_affinity"`
	Groups           StringList `json:"groups"`
}

// ParseAffinityRules decodes ScriptListAffinity output; groups are sorted and
// never nil.
func ParseAffinityRules(stdout string) ([]AffinityRuleRow, error) {
	rs, err := decodeMany[AffinityRuleRow](stdout, "Get-ClusterAffinityRule")
	if err != nil {
		return nil, err
	}
	for i := range rs {
		g := append(StringList{}, rs[i].Groups...)
		slices.Sort(g)
		rs[i].Groups = g
	}
	return rs, nil
}
