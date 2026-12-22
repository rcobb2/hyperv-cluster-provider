package cluster

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// Scripts and parsers added for step 4 (hyperv_machine_instance cluster
// additions, hyperv_vm_power, hyperv_nodes, hyperv_csvs). Like the rest of this
// package they never pass -Cluster.

// ClusterPriorities maps the cluster_priority names to the cluster group
// Priority values (NoAutoStart = 0 ... High = 3000).
var ClusterPriorities = map[string]int{"High": 3000, "Medium": 2000, "Low": 1000, "NoAutoStart": 0}

// PriorityName returns the cluster_priority name for a group Priority value
// ("" if it is not one of the four standard values).
func PriorityName(p int) string {
	for k, v := range ClusterPriorities {
		if v == p {
			return k
		}
	}
	return ""
}

// ScriptVMID returns the VM's Id; runs on the node hosting the VM.
func ScriptVMID(name string) (string, error) {
	if err := ValidateName(name); err != nil {
		return "", err
	}
	return wrap(`$n = ` + Quote(name) + `
$v = @(Get-VM -Name $n | Where-Object { $_.Name -eq $n }) | Select-Object -First 1
if (-not $v) { throw "Unable to find a virtual machine with name $n" }
@{id="$($v.Id)"}` + toJSON + "\n"), nil
}

// ScriptReadGroup reads a VM's cluster group in one call: existence, owner
// node, VM resource VmId, failover priority and preferred owners.
func ScriptReadGroup(name string) (string, error) {
	if err := ValidateName(name); err != nil {
		return "", err
	}
	return wrap(`$name = ` + Quote(name) + `
$g = Get-ClusterGroup -Name $name -ErrorAction SilentlyContinue
if (-not $g) { @{exists=$false; owner_node=''; vm_id=''; priority=0; owners=@()}` + toJSON + `; return }
$res = @(Get-ClusterResource | Where-Object { $_.OwnerGroup.Name -eq $name -and $_.ResourceType -eq 'Virtual Machine' }) | Select-Object -First 1
$vmid = ''
if ($res) { $vmid = "$((Get-ClusterParameter -InputObject $res -Name VmId).Value)" }
$o = @((Get-ClusterOwnerNode -Group $name).OwnerNodes | ForEach-Object { $_.Name.ToUpper() })
@{exists=$true; owner_node="$($g.OwnerNode.Name)".ToUpper(); vm_id=$vmid; priority=[int]$g.Priority; owners=$o}` + toJSON + "\n"), nil
}

// ScriptSetPriority sets the group's failover priority (3000/2000/1000/0).
func ScriptSetPriority(name string, priority int) (string, error) {
	if err := ValidateName(name); err != nil {
		return "", err
	}
	if PriorityName(priority) == "" {
		return "", fmt.Errorf("invalid cluster priority %d", priority)
	}
	return wrap(`$g = Get-ClusterGroup -Name ` + Quote(name) + `
$g.Priority = ` + strconv.Itoa(priority) + `
@{ok=$true}` + toJSON + "\n"), nil
}

// ScriptMacPool reads the node's dynamic MAC pool bounds.
const ScriptMacPool = "$ErrorActionPreference='Stop';$ProgressPreference='SilentlyContinue'\n" +
	"$h = Get-VMHost\n" +
	`@{min="$($h.MacAddressMinimum)"; max="$($h.MacAddressMaximum)"} | ConvertTo-Json -Compress` + "\n"

// ScriptNodeMACs lists the MAC address of every NIC of every VM on the node.
const ScriptNodeMACs = "$ErrorActionPreference='Stop';$ProgressPreference='SilentlyContinue'\n" +
	`ConvertTo-Json -Compress -InputObject @(Get-VM | Get-VMNetworkAdapter | ForEach-Object { "$($_.MacAddress)" })` + "\n"

// ScriptNodeInfo reads a node's memory and logical processor facts.
const ScriptNodeInfo = "$ErrorActionPreference='Stop';$ProgressPreference='SilentlyContinue'\n" +
	"$h = Get-VMHost\n" +
	"$os = Get-CimInstance -ClassName Win32_OperatingSystem\n" +
	`@{memory_total_bytes=[int64]$h.MemoryCapacity; memory_available_bytes=([int64]$os.FreePhysicalMemory * 1024); logical_processors=[int]$h.LogicalProcessorCount} | ConvertTo-Json -Compress` + "\n"

// ScriptListCSVs lists cluster shared volumes (no -Cluster).
const ScriptListCSVs = "$ErrorActionPreference='Stop';$ProgressPreference='SilentlyContinue'\n" +
	"$csvs = @(Get-ClusterSharedVolume | ForEach-Object {\n" +
	"  $i = @($_.SharedVolumeInfo) | Select-Object -First 1\n" +
	`  @{name="$($_.Name)"; path="$($i.FriendlyVolumeName)"; state="$($_.State)"; owner_node="$($_.OwnerNode.Name)"; size_bytes=[int64]$i.Partition.Size; free_bytes=[int64]$i.Partition.FreeSpace}` + "\n" +
	"})\n" +
	"ConvertTo-Json -Compress -Depth 4 -InputObject $csvs\n"

// ScriptReadProcessorMode reads the VM's processor compatibility mode
// (empty when the Hyper-V module has no such property).
func ScriptReadProcessorMode(name string) (string, error) {
	if err := ValidateName(name); err != nil {
		return "", err
	}
	return wrap(`$n = ` + Quote(name) + `
$p = Get-VMProcessor -VMName $n
$m = ''
if ($p.PSObject.Properties['CompatibilityForMigrationMode']) { $m = "$($p.CompatibilityForMigrationMode)" }
@{mode=$m}` + toJSON + "\n"), nil
}

// ProcessorModes are the accepted compatibility_mode values.
var ProcessorModes = []string{"CommonClusterFeatureSet", "MinimumFeatureSet"}

// ScriptSetProcessorMode sets Set-VMProcessor -CompatibilityForMigrationMode
// (the VM must be Off).
func ScriptSetProcessorMode(name, mode string) (string, error) {
	if err := ValidateName(name); err != nil {
		return "", err
	}
	ok := false
	for _, m := range ProcessorModes {
		ok = ok || m == mode
	}
	if !ok {
		return "", fmt.Errorf("invalid compatibility_mode %q", mode)
	}
	return wrap(`Set-VMProcessor -VMName ` + Quote(name) + ` -CompatibilityForMigrationMode ` + mode + `
@{ok=$true}` + toJSON + "\n"), nil
}

// ScriptStopVM stops a VM gracefully (guest shutdown) and, if it is not Off
// after timeoutSeconds, turns it off. Reports {"turned_off":bool}. Runs on the
// node hosting the VM. The graceful Stop-VM runs in a runspace so the wait is
// bounded inside the script.
func ScriptStopVM(name string, timeoutSeconds int) (string, error) {
	if err := ValidateName(name); err != nil {
		return "", err
	}
	if timeoutSeconds < 0 {
		timeoutSeconds = 0
	}
	return wrap(`$n = ` + Quote(name) + `
$timeout = ` + strconv.Itoa(timeoutSeconds) + `
$v = @(Get-VM -Name $n | Where-Object { $_.Name -eq $n }) | Select-Object -First 1
if (-not $v) { throw "Unable to find a virtual machine with name $n" }
$turned = $false
if ("$($v.State)" -ne 'Off') {
  $ps = [powershell]::Create()
  $null = $ps.AddScript({ param($x) Stop-VM -Name $x -Force }).AddArgument($n)
  $h = $ps.BeginInvoke()
  if (-not $h.AsyncWaitHandle.WaitOne($timeout * 1000)) {
    $ps.Stop()
    Stop-VM -Name $n -TurnOff -Force
    $turned = $true
  } else { $null = $ps.EndInvoke($h) }
  $ps.Dispose()
}
@{turned_off=$turned}` + toJSON + "\n"), nil
}

// ScriptStartVM starts a VM if it is not already running.
func ScriptStartVM(name string) (string, error) {
	if err := ValidateName(name); err != nil {
		return "", err
	}
	return wrap(`$n = ` + Quote(name) + `
$v = @(Get-VM -Name $n | Where-Object { $_.Name -eq $n }) | Select-Object -First 1
if (-not $v) { throw "Unable to find a virtual machine with name $n" }
if ("$($v.State)" -ne 'Running') { Start-VM -Name $n }
@{ok=$true}` + toJSON + "\n"), nil
}

// ScriptVMState reads the VM power state ("" when the VM is not on this node).
func ScriptVMState(name string) (string, error) {
	if err := ValidateName(name); err != nil {
		return "", err
	}
	return wrap(`$n = ` + Quote(name) + `
$v = @(Get-VM -Name $n -ErrorAction SilentlyContinue | Where-Object { $_.Name -eq $n }) | Select-Object -First 1
if ($v) { @{found=$true; state="$($v.State)"}` + toJSON + ` } else { @{found=$false; state=''}` + toJSON + ` }
`), nil
}

// ---- parsing -----------------------------------------------------------

// Group is the result of ScriptReadGroup.
type Group struct {
	Exists    bool       `json:"exists"`
	OwnerNode string     `json:"owner_node"`
	VMID      string     `json:"vm_id"`
	Priority  int        `json:"priority"`
	Owners    StringList `json:"owners"`
}

// ParseGroup decodes ScriptReadGroup output.
func ParseGroup(stdout string) (*Group, error) {
	var g Group
	if err := ParseJSON(stdout, &g); err != nil {
		return nil, err
	}
	return &g, nil
}

// MacPool is a node's dynamic MAC range as 48-bit integers.
type MacPool struct{ Min, Max uint64 }

// ParseMacPool decodes ScriptMacPool output.
func ParseMacPool(stdout string) (MacPool, error) {
	var r struct{ Min, Max string }
	if err := ParseJSON(stdout, &r); err != nil {
		return MacPool{}, err
	}
	lo, err := ParseMAC(r.Min)
	if err != nil {
		return MacPool{}, fmt.Errorf("MacAddressMinimum: %w", err)
	}
	hi, err := ParseMAC(r.Max)
	if err != nil {
		return MacPool{}, fmt.Errorf("MacAddressMaximum: %w", err)
	}
	if hi < lo {
		return MacPool{}, fmt.Errorf("MAC pool %s-%s is inverted", r.Min, r.Max)
	}
	return MacPool{Min: lo, Max: hi}, nil
}

// ParseMAC converts a MAC in any common notation (separators optional) to a
// 48-bit integer.
func ParseMAC(s string) (uint64, error) {
	h := NormalizeMAC(s)
	if len(h) != 12 {
		return 0, fmt.Errorf("invalid MAC address %q", s)
	}
	return strconv.ParseUint(h, 16, 64)
}

// NormalizeMAC strips separators and upper-cases ("00:15:5d:35:70:00" ->
// "00155D357000"). Returns the stripped string even if it is malformed.
func NormalizeMAC(s string) string {
	r := strings.NewReplacer(":", "", "-", "", ".", "", " ", "")
	return strings.ToUpper(r.Replace(strings.TrimSpace(s)))
}

// FormatMAC renders a 48-bit integer as 12 upper-case hex digits.
func FormatMAC(v uint64) string { return fmt.Sprintf("%012X", v&0xFFFFFFFFFFFF) }

// ColonMAC renders a MAC as XX:XX:XX:XX:XX:XX; "" for an empty or all-zero MAC.
func ColonMAC(s string) string {
	h := NormalizeMAC(s)
	if len(h) != 12 || h == "000000000000" {
		return ""
	}
	parts := make([]string, 6)
	for i := range parts {
		parts[i] = h[2*i : 2*i+2]
	}
	return strings.Join(parts, ":")
}

// ParseMACList decodes ScriptNodeMACs output into normalised MACs
// (all-zero MACs of never-started dynamic NICs are dropped).
func ParseMACList(stdout string) ([]string, error) {
	var l StringList
	if err := ParseJSON(stdout, &l); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(l))
	for _, m := range l {
		n := NormalizeMAC(m)
		if n == "" || n == "000000000000" {
			continue
		}
		out = append(out, n)
	}
	return out, nil
}

// NodeInfo is the result of ScriptNodeInfo.
type NodeInfo struct {
	MemoryTotalBytes     int64 `json:"memory_total_bytes"`
	MemoryAvailableBytes int64 `json:"memory_available_bytes"`
	LogicalProcessors    int   `json:"logical_processors"`
}

// ParseNodeInfo decodes ScriptNodeInfo output.
func ParseNodeInfo(stdout string) (NodeInfo, error) {
	var n NodeInfo
	err := ParseJSON(stdout, &n)
	return n, err
}

// CSV is one cluster shared volume.
type CSV struct {
	Key       string `json:"-"`
	Name      string `json:"name"`
	Path      string `json:"path"`
	State     string `json:"state"`
	OwnerNode string `json:"owner_node"`
	SizeBytes int64  `json:"size_bytes"`
	FreeBytes int64  `json:"free_bytes"`
}

// ParseCSVs decodes ScriptListCSVs output (JSON array, or a single object when
// PowerShell unwrapped a one-element array).
func ParseCSVs(stdout string) ([]CSV, error) {
	var raw json.RawMessage
	if err := ParseJSON(stdout, &raw); err != nil {
		return nil, err
	}
	var out []CSV
	if len(raw) > 0 && raw[0] == '{' {
		var c CSV
		if err := json.Unmarshal(raw, &c); err != nil {
			return nil, err
		}
		out = []CSV{c}
	} else if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("parsing Get-ClusterSharedVolume output: %w", err)
	}
	for i := range out {
		out[i].Key = LastPathSegment(out[i].Path)
		out[i].OwnerNode = strings.ToUpper(out[i].OwnerNode)
	}
	return out, nil
}

// LastPathSegment returns the last non-empty segment of a Windows or POSIX path.
func LastPathSegment(p string) string {
	p = strings.TrimRight(strings.ReplaceAll(p, "\\", "/"), "/")
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		return p[i+1:]
	}
	return p
}

// NodeState is one Get-ClusterNode row.
type NodeState struct {
	Name  string `json:"Name"`
	State string `json:"State"`
}

// ParseNodeStates decodes ScriptListNodes output (array or single object).
func ParseNodeStates(stdout string) ([]NodeState, error) {
	var raw json.RawMessage
	if err := ParseJSON(stdout, &raw); err != nil {
		return nil, err
	}
	var out []NodeState
	if len(raw) > 0 && raw[0] == '{' {
		var n NodeState
		if err := json.Unmarshal(raw, &n); err != nil {
			return nil, err
		}
		return []NodeState{n}, nil
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("parsing Get-ClusterNode output: %w", err)
	}
	return out, nil
}

// ScriptListSwitches lists the virtual switches of the node it runs on (no
// -Cluster, no -ComputerName). net_adapter_names are the physical adapter names
// (the interface description when no adapter of that description is found).
const ScriptListSwitches = "$ErrorActionPreference='Stop';$ProgressPreference='SilentlyContinue'\n" +
	"$sw = @(Get-VMSwitch | ForEach-Object {\n" +
	"  $s = $_\n" +
	"  $nics = @(@($s.NetAdapterInterfaceDescriptions) | Where-Object { $_ } | ForEach-Object {\n" +
	"    $a = Get-NetAdapter -InterfaceDescription $_ -ErrorAction SilentlyContinue | Select-Object -First 1\n" +
	"    if ($a) { \"$($a.Name)\" } else { \"$_\" } })\n" +
	`  @{name="$($s.Name)"; switch_type="$($s.SwitchType)"; net_adapter_names=$nics; embedded_teaming_enabled=[bool]$s.EmbeddedTeamingEnabled; bandwidth_reservation_mode="$($s.BandwidthReservationMode)"; default_flow_minimum_bandwidth_absolute=[int64]$s.DefaultFlowMinimumBandwidthAbsolute; iov_enabled=[bool]$s.IovEnabled}` + "\n" +
	"})\n" +
	"ConvertTo-Json -Compress -Depth 4 -InputObject $sw\n"

// Switch is one virtual switch as one node reports it.
type Switch struct {
	Name                                string   `json:"name"`
	SwitchType                          string   `json:"switch_type"`
	NetAdapterNames                     []string `json:"-"`
	EmbeddedTeamingEnabled              bool     `json:"embedded_teaming_enabled"`
	BandwidthReservationMode            string   `json:"bandwidth_reservation_mode"`
	DefaultFlowMinimumBandwidthAbsolute int64    `json:"default_flow_minimum_bandwidth_absolute"`
	IovEnabled                          bool     `json:"iov_enabled"`
}

// ParseSwitches decodes ScriptListSwitches output: a JSON array, or a single
// object when PowerShell unwrapped a one-element array; net_adapter_names may
// likewise be a string, an array or null.
func ParseSwitches(stdout string) ([]Switch, error) {
	var raw json.RawMessage
	if err := ParseJSON(stdout, &raw); err != nil {
		return nil, err
	}
	type wire struct {
		Switch
		Nics json.RawMessage `json:"net_adapter_names"`
	}
	var ws []wire
	if len(raw) > 0 && raw[0] == '{' {
		var w wire
		if err := json.Unmarshal(raw, &w); err != nil {
			return nil, fmt.Errorf("parsing Get-VMSwitch output: %w", err)
		}
		ws = []wire{w}
	} else if err := json.Unmarshal(raw, &ws); err != nil {
		return nil, fmt.Errorf("parsing Get-VMSwitch output: %w", err)
	}
	out := make([]Switch, 0, len(ws))
	for _, w := range ws {
		sw := w.Switch
		sw.NetAdapterNames = []string{}
		if len(w.Nics) > 0 && string(w.Nics) != "null" {
			if w.Nics[0] == '"' {
				var one string
				if err := json.Unmarshal(w.Nics, &one); err != nil {
					return nil, err
				}
				sw.NetAdapterNames = []string{one}
			} else if err := json.Unmarshal(w.Nics, &sw.NetAdapterNames); err != nil {
				return nil, fmt.Errorf("parsing Get-VMSwitch adapter names: %w", err)
			}
		}
		out = append(out, sw)
	}
	return out, nil
}
