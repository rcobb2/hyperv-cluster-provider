// Package cluster holds the PowerShell scripts, JSON parsing and WinRM
// transport used by the hyperv provider.
//
// Every script here deliberately omits -Cluster: the cluster cmdlets act on
// the cluster of the node they run on, and passing -Cluster <name> causes a
// Kerberos double hop that fails under NTLM-over-HTTPS (no CredSSP).
package cluster

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode/utf16"
)

var (
	// NameRE validates VM names and cluster group names.
	NameRE = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
	// RuleNameRE validates affinity rule names (spaces allowed, not first).
	RuleNameRE = regexp.MustCompile(`^[A-Za-z0-9_.-][A-Za-z0-9 _.-]*$`)
	// NodeNameRE validates cluster node short names.
	NodeNameRE = regexp.MustCompile(`^[A-Za-z0-9-]+$`)
	// GUIDRE validates a GUID string.
	GUIDRE = regexp.MustCompile(`^[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12}$`)
	// HostRE validates a node host name / FQDN for dialing.
	HostRE = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?$`)
)

// AffinityRuleTypes are the accepted rule types.
var AffinityRuleTypes = []string{"DifferentNode", "SameNode", "DifferentFaultDomain", "SameFaultDomain"}

func validate(kind string, re *regexp.Regexp, s string) error {
	if !re.MatchString(s) {
		return fmt.Errorf("invalid %s %q (must match %s)", kind, s, re.String())
	}
	return nil
}

func ValidateName(s string) error     { return validate("name", NameRE, s) }
func ValidateRuleName(s string) error { return validate("rule name", RuleNameRE, s) }
func ValidateNodeName(s string) error { return validate("node name", NodeNameRE, s) }
func ValidateGUID(s string) error     { return validate("GUID", GUIDRE, s) }

// Quote renders s as a PowerShell single-quoted literal. PowerShell treats
// the typographic single quotes U+2018..U+201B as quote characters too, so
// all of them are doubled.
func Quote(s string) string {
	var b strings.Builder
	b.WriteByte('\'')
	for _, r := range s {
		switch r {
		case '\'', '‘', '’', '‚', '‛':
			b.WriteRune(r)
			b.WriteRune(r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('\'')
	return b.String()
}

// QuoteList renders items as a PowerShell array literal: @('a','b').
func QuoteList(items []string) string {
	q := make([]string, len(items))
	for i, it := range items {
		q[i] = Quote(it)
	}
	return "@(" + strings.Join(q, ",") + ")"
}

// MaxScriptBytes bounds the script size: the encoded command line must stay
// under cmd.exe's 8191 character limit (UTF-16LE + base64 is ~2.67x).
const MaxScriptBytes = 2900

// EncodeCommand returns the base64 of the UTF-16LE encoding of script.
func EncodeCommand(script string) string {
	u := utf16.Encode([]rune(script))
	buf := make([]byte, 0, len(u)*2)
	for _, c := range u {
		buf = append(buf, byte(c), byte(c>>8))
	}
	return base64.StdEncoding.EncodeToString(buf)
}

// CommandLine builds the remote command line for a script.
func CommandLine(script string) string {
	return "powershell.exe -NoProfile -NonInteractive -EncodedCommand " + EncodeCommand(script)
}

// InlineBootstrap is the tiny script passed via -EncodedCommand for inline
// execution. The real script travels on stdin as ONE line of base64 (UTF-8
// script bytes), so:
//   - the 8191-char command-line limit does not apply to the script;
//   - ReadLine is enough: WinRM (masterzen RunWithContextWithInput) never
//     signals end-of-stream on stdin, so ReadToEnd hangs until timeout (seen
//     live on hv-node12);
//   - base64 is ASCII, so the console input code page cannot mangle it.
const InlineBootstrap = "$ErrorActionPreference='Stop'; $ProgressPreference='SilentlyContinue'; $s=[System.Text.Encoding]::UTF8.GetString([System.Convert]::FromBase64String([Console]::In.ReadLine())); & ([scriptblock]::Create($s))"

// InlineStdin is what RunInline writes to stdin for script.
func InlineStdin(script string) string {
	return base64.StdEncoding.EncodeToString([]byte(script)) + "\r\n"
}

// InlineCommandLine is the fixed command line for stdin-fed execution.
func InlineCommandLine() string { return CommandLine(InlineBootstrap) }

const prelude = "$ErrorActionPreference='Stop';$ProgressPreference='SilentlyContinue'\n"

func wrap(body string) string { return prelude + body }

const toJSON = " | ConvertTo-Json -Compress -Depth 5"

// ---- VM role ----------------------------------------------------------

// ScriptFindVM reports whether Get-VM -Id finds the VM on the local node.
func ScriptFindVM(vmID string) (string, error) {
	if err := ValidateGUID(vmID); err != nil {
		return "", err
	}
	return wrap(`$v = Get-VM -Id ` + Quote(vmID) + ` -ErrorAction SilentlyContinue
if ($v) { @{found=$true; name="$($v.Name)"}` + toJSON + ` } else { @{found=$false; name=''}` + toJSON + ` }
`), nil
}

// ScriptEnsureVMRole mirrors cluster_role.py cmd_ensure. Must run on the node
// that hosts the VM.
func ScriptEnsureVMRole(name, vmID string) (string, error) {
	if err := ValidateName(name); err != nil {
		return "", err
	}
	if err := ValidateGUID(vmID); err != nil {
		return "", err
	}
	return wrap(`$name = ` + Quote(name) + `
$id = ` + Quote(vmID) + `
$action = 'added'
$g = Get-ClusterGroup -Name $name -ErrorAction SilentlyContinue
if ($g) {
  $res = @(Get-ClusterResource | Where-Object { $_.OwnerGroup.Name -eq $name -and $_.ResourceType -eq 'Virtual Machine' }) | Select-Object -First 1
  $cur = ''
  if ($res) { $cur = "$((Get-ClusterParameter -InputObject $res -Name VmId).Value)" }
  if ($cur -ieq $id) { $action = 'noop' } else {
    Remove-ClusterGroup -Name $name -RemoveResources -Force
    $action = 'replaced'
  }
}
if ($action -ne 'noop') { Add-ClusterVirtualMachineRole -VMId $id -Name $name | Out-Null }
@{action=$action}` + toJSON + "\n"), nil
}

// ScriptReadVMRole reads the role's owner node and VM resource VmId.
func ScriptReadVMRole(name string) (string, error) {
	if err := ValidateName(name); err != nil {
		return "", err
	}
	return wrap(`$name = ` + Quote(name) + `
$g = Get-ClusterGroup -Name $name -ErrorAction SilentlyContinue
if (-not $g) { @{exists=$false; owner_node=''; vm_id=''}` + toJSON + `; return }
$res = @(Get-ClusterResource | Where-Object { $_.OwnerGroup.Name -eq $name -and $_.ResourceType -eq 'Virtual Machine' }) | Select-Object -First 1
$vmid = ''
if ($res) { $vmid = "$((Get-ClusterParameter -InputObject $res -Name VmId).Value)" }
@{exists=$true; owner_node="$($g.OwnerNode.Name)".ToUpper(); vm_id=$vmid}` + toJSON + "\n"), nil
}

// ScriptRemoveVMRole removes the cluster role named name (never the VM), but
// only if it is vmID's role: a group with that name whose "Virtual Machine"
// resource points at a DIFFERENT VM is left alone and the script fails. Role
// names and VM names can diverge (a NetBIOS rename left proxytest01
// with role proxy-test01), so a by-name removal could otherwise
// unregister another VM's role. A group with no VM resource is stale and is
// removed.
func ScriptRemoveVMRole(name, vmID string) (string, error) {
	if err := ValidateName(name); err != nil {
		return "", err
	}
	if err := ValidateGUID(vmID); err != nil {
		return "", err
	}
	return wrap(`$name = ` + Quote(name) + `
$id = ` + Quote(vmID) + `
if (-not (Get-ClusterGroup -Name $name -ErrorAction SilentlyContinue)) { @{removed=$false}` + toJSON + `; return }
$res = @(Get-ClusterResource | Where-Object { $_.OwnerGroup.Name -eq $name -and $_.ResourceType -eq 'Virtual Machine' }) | Select-Object -First 1
if ($res) {
  $cur = "$((Get-ClusterParameter -InputObject $res -Name VmId).Value)"
  if ($cur -ine $id) { throw "cluster role $name belongs to VM $cur, not $id; refusing to remove it" }
}
Remove-ClusterGroup -Name $name -RemoveResources -Force
@{removed=$true}` + toJSON + "\n"), nil
}

// ---- Owner nodes ------------------------------------------------------

// ScriptReadOwners reads the preferred owners of a group, uppercased, in order.
func ScriptReadOwners(group string) (string, error) {
	if err := ValidateName(group); err != nil {
		return "", err
	}
	return wrap(`$grp = ` + Quote(group) + `
if (-not (Get-ClusterGroup -Name $grp -ErrorAction SilentlyContinue)) { @{exists=$false; owners=@()}` + toJSON + `; return }
$o = @((Get-ClusterOwnerNode -Group $grp).OwnerNodes | ForEach-Object { $_.Name.ToUpper() })
@{exists=$true; owners=$o}` + toJSON + "\n"), nil
}

// ScriptSetOwners sets preferred owners (never possible owners / failback),
// skipping the write when the current order already matches.
func ScriptSetOwners(group string, owners []string) (string, error) {
	if err := ValidateName(group); err != nil {
		return "", err
	}
	up := make([]string, len(owners))
	for i, o := range owners {
		if err := ValidateNodeName(o); err != nil {
			return "", err
		}
		up[i] = strings.ToUpper(o)
	}
	return wrap(`$grp = ` + Quote(group) + `
$want = ` + QuoteList(up) + `
$cur = @((Get-ClusterOwnerNode -Group $grp).OwnerNodes | ForEach-Object { $_.Name.ToUpper() })
if (($cur -join ',') -eq ($want -join ',')) { @{changed=$false}` + toJSON + `; return }
Set-ClusterOwnerNode -Group $grp -Owners $want | Out-Null
@{changed=$true}` + toJSON + "\n"), nil
}

// ScriptResetOwners clears preferred owners. Verified live on hv-cluster01:
// -Owners ” clears the list; -Owners @() ("empty collection") and
// -Owners $null ("argument is null") are both rejected by parameter binding.
func ScriptResetOwners(group string) (string, error) {
	if err := ValidateName(group); err != nil {
		return "", err
	}
	return wrap(`$grp = ` + Quote(group) + `
if (-not (Get-ClusterGroup -Name $grp -ErrorAction SilentlyContinue)) { @{exists=$false}` + toJSON + `; return }
Set-ClusterOwnerNode -Group $grp -Owners '' | Out-Null
@{exists=$true}` + toJSON + "\n"), nil
}

// ---- Affinity rules ---------------------------------------------------

func boolInt(b bool) string {
	if b {
		return "1"
	}
	return "0"
}

// ScriptReadAffinity reads a rule. These cmdlets have no -Cluster parameter.
func ScriptReadAffinity(name string) (string, error) {
	if err := ValidateRuleName(name); err != nil {
		return "", err
	}
	return wrap(`$r = Get-ClusterAffinityRule -Name ` + Quote(name) + ` -ErrorAction SilentlyContinue
if (-not $r) { @{exists=$false; rule_type=''; enabled=$false; soft=$false; groups=@()}` + toJSON + `; return }
@{exists=$true; rule_type="$($r.RuleType)"; enabled=[bool]$r.Enabled; soft=[bool]$r.SoftAntiAffinity; groups=@($r.Groups | ForEach-Object { "$_" })}` + toJSON + "\n"), nil
}

// ScriptCreateAffinity creates a rule, adds groups and sets flags. If the rule
// already exists nothing is changed and {"exists":true} is reported. On a
// failure after creation the half-built rule is removed.
func ScriptCreateAffinity(name, ruleType string, groups []string, enabled, soft bool) (string, error) {
	if err := ValidateRuleName(name); err != nil {
		return "", err
	}
	ok := false
	for _, t := range AffinityRuleTypes {
		if t == ruleType {
			ok = true
		}
	}
	if !ok {
		return "", fmt.Errorf("invalid rule_type %q", ruleType)
	}
	if len(groups) == 0 {
		return "", errors.New("at least one group is required")
	}
	for _, g := range groups {
		if err := ValidateName(g); err != nil {
			return "", err
		}
	}
	return wrap(`$n = ` + Quote(name) + `
if (Get-ClusterAffinityRule -Name $n -ErrorAction SilentlyContinue) { @{exists=$true}` + toJSON + `; return }
New-ClusterAffinityRule -Name $n -RuleType ` + ruleType + ` | Out-Null
try {
  Add-ClusterGroupToAffinityRule -Name $n -Groups ` + QuoteList(groups) + ` | Out-Null
  Set-ClusterAffinityRule -Name $n -Enabled ` + boolInt(enabled) + ` -SoftAntiAffinity ` + boolInt(soft) + ` | Out-Null
} catch {
  Remove-ClusterAffinityRule -Name $n -ErrorAction SilentlyContinue | Out-Null
  throw
}
@{exists=$false}` + toJSON + "\n"), nil
}

// AffinityUpdate describes an in-place rule update.
type AffinityUpdate struct {
	Add, Remove []string
	// SetFlags, when true, applies Enabled/Soft via Set-ClusterAffinityRule.
	SetFlags      bool
	Enabled, Soft bool
}

// ScriptUpdateAffinity adds before removing (so a rule is never emptied
// mid-update), then applies flags if requested.
func ScriptUpdateAffinity(name string, u AffinityUpdate) (string, error) {
	if err := ValidateRuleName(name); err != nil {
		return "", err
	}
	for _, g := range append(append([]string{}, u.Add...), u.Remove...) {
		if err := ValidateName(g); err != nil {
			return "", err
		}
	}
	var b strings.Builder
	b.WriteString("$n = " + Quote(name) + "\n")
	if len(u.Add) > 0 {
		b.WriteString("Add-ClusterGroupToAffinityRule -Name $n -Groups " + QuoteList(u.Add) + " | Out-Null\n")
	}
	if len(u.Remove) > 0 {
		b.WriteString("Remove-ClusterGroupFromAffinityRule -Name $n -Groups " + QuoteList(u.Remove) + " | Out-Null\n")
	}
	if u.SetFlags {
		b.WriteString("Set-ClusterAffinityRule -Name $n -Enabled " + boolInt(u.Enabled) + " -SoftAntiAffinity " + boolInt(u.Soft) + " | Out-Null\n")
	}
	b.WriteString("@{ok=$true}" + toJSON + "\n")
	return wrap(b.String()), nil
}

// ScriptRemoveAffinity removes a rule if present.
func ScriptRemoveAffinity(name string) (string, error) {
	if err := ValidateRuleName(name); err != nil {
		return "", err
	}
	return wrap(`$n = ` + Quote(name) + `
if (Get-ClusterAffinityRule -Name $n -ErrorAction SilentlyContinue) {
  Remove-ClusterAffinityRule -Name $n
  @{removed=$true}` + toJSON + `
} else { @{removed=$false}` + toJSON + ` }
`), nil
}

// DiffGroups returns the sorted groups to add and remove to go from cur to want.
func DiffGroups(cur, want []string) (add, remove []string) {
	c := map[string]bool{}
	w := map[string]bool{}
	for _, g := range cur {
		c[g] = true
	}
	for _, g := range want {
		w[g] = true
	}
	for g := range w {
		if !c[g] {
			add = append(add, g)
		}
	}
	for g := range c {
		if !w[g] {
			remove = append(remove, g)
		}
	}
	slices.Sort(add)
	slices.Sort(remove)
	return
}

// ---- JSON parsing -----------------------------------------------------

// StringList unmarshals null, a bare string (what ConvertTo-Json emits for a
// single-element pipeline) or an array of strings.
type StringList []string

func (s *StringList) UnmarshalJSON(b []byte) error {
	t := strings.TrimSpace(string(b))
	if t == "null" || t == "" {
		*s = nil
		return nil
	}
	if strings.HasPrefix(t, "[") {
		var a []string
		if err := json.Unmarshal(b, &a); err != nil {
			return err
		}
		*s = a
		return nil
	}
	var one string
	if err := json.Unmarshal(b, &one); err != nil {
		return err
	}
	*s = []string{one}
	return nil
}

// ParseJSON decodes the last non-empty stdout line into v.
func ParseJSON(stdout string, v any) error {
	lines := strings.Split(strings.ReplaceAll(stdout, "\r", ""), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		l := strings.TrimSpace(lines[i])
		if l == "" {
			continue
		}
		if err := json.Unmarshal([]byte(l), v); err != nil {
			return fmt.Errorf("parsing PowerShell JSON output %q: %w", truncate(l, 200), err)
		}
		return nil
	}
	return errors.New("PowerShell produced no output")
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

type findVMResult struct {
	Found bool   `json:"found"`
	Name  string `json:"name"`
}
type ensureResult struct {
	Action string `json:"action"`
}
type vmRoleResult struct {
	Exists    bool   `json:"exists"`
	OwnerNode string `json:"owner_node"`
	VMID      string `json:"vm_id"`
}
type ownersResult struct {
	Exists bool       `json:"exists"`
	Owners StringList `json:"owners"`
}
type changedResult struct {
	Changed bool `json:"changed"`
}
type existsResult struct {
	Exists bool `json:"exists"`
}
type removedResult struct {
	Removed bool `json:"removed"`
}
type affinityResult struct {
	Exists   bool       `json:"exists"`
	RuleType string     `json:"rule_type"`
	Enabled  bool       `json:"enabled"`
	Soft     bool       `json:"soft"`
	Groups   StringList `json:"groups"`
}

var (
	faultCodeRE = regexp.MustCompile(`WSManFault[^>]*Code="(\d+)"`)
	faultMsgRE  = regexp.MustCompile(`(?s)<f:Message>(.*?)</f:Message>`)
	faultTextRE = regexp.MustCompile(`(?s)<s:Text[^>]*>(.*?)</s:Text>`)
	tagRE       = regexp.MustCompile(`<[^>]+>`)
)

// faultSummary pulls the WSMan fault code and message out of a SOAP fault
// body; the envelope's first few hundred bytes are only namespace noise.
func faultSummary(body string) string {
	var parts []string
	if m := faultCodeRE.FindStringSubmatch(body); m != nil {
		parts = append(parts, "WSManFault "+m[1])
	}
	for _, re := range []*regexp.Regexp{faultMsgRE, faultTextRE} {
		if m := re.FindStringSubmatch(body); m != nil {
			if t := strings.Join(strings.Fields(tagRE.ReplaceAllString(m[1], " ")), " "); t != "" {
				parts = append(parts, t)
				break
			}
		}
	}
	if len(parts) == 0 {
		return truncate(body, 300)
	}
	return truncate(strings.Join(parts, ": "), 1000)
}
