package cluster

import (
	"encoding/base64"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"unicode/utf16"
)

var clusterParam = regexp.MustCompile(`(?i)\s-Cluster\s`)

const guid = "6f1c2f9e-1a2b-4c3d-8e9f-0123456789ab"

func TestQuote(t *testing.T) {
	cases := map[string]string{
		"abc":        "'abc'",
		"it's":       "'it''s'",
		"a\u2019b":   "'a\u2019\u2019b'",
		"'; calc; '": "'''; calc; '''",
		"":           "''",
	}
	for in, want := range cases {
		if got := Quote(in); got != want {
			t.Errorf("Quote(%q)=%q want %q", in, got, want)
		}
	}
	if got := QuoteList([]string{"A", "B'C"}); got != "@('A','B''C')" {
		t.Errorf("QuoteList=%s", got)
	}
	if got := QuoteList(nil); got != "@()" {
		t.Errorf("QuoteList(nil)=%s", got)
	}
}

func TestValidation(t *testing.T) {
	ok := func(err error) bool { return err == nil }
	if !ok(ValidateName("vm-01_a.b")) || ok(ValidateName("a b")) || ok(ValidateName("a'b")) || ok(ValidateName("")) {
		t.Error("name validation")
	}
	if !ok(ValidateRuleName("Zabbix Test Split")) || ok(ValidateRuleName(" lead")) || ok(ValidateRuleName("a;b")) {
		t.Error("rule validation")
	}
	if !ok(ValidateNodeName("HV-NODE02")) || ok(ValidateNodeName("hv.case")) || ok(ValidateNodeName("a b")) {
		t.Error("node validation")
	}
	if !ok(ValidateGUID(guid)) || ok(ValidateGUID("nope")) || ok(ValidateGUID(guid+"'")) {
		t.Error("guid validation")
	}
}

func TestEncodeCommand(t *testing.T) {
	raw, err := base64.StdEncoding.DecodeString(EncodeCommand("Get-VM é"))
	if err != nil {
		t.Fatal(err)
	}
	u := make([]uint16, len(raw)/2)
	for i := range u {
		u[i] = uint16(raw[2*i]) | uint16(raw[2*i+1])<<8
	}
	if got := string(utf16.Decode(u)); got != "Get-VM é" {
		t.Errorf("round trip: %q", got)
	}
	cl := CommandLine("x")
	if !strings.HasPrefix(cl, "powershell.exe -NoProfile -NonInteractive -EncodedCommand ") {
		t.Errorf("command line: %s", cl)
	}
}

func allScripts(t *testing.T) map[string]string {
	t.Helper()
	m := map[string]string{}
	add := func(k string, s string, err error) {
		if err != nil {
			t.Fatalf("%s: %v", k, err)
		}
		m[k] = s
	}
	s, err := ScriptFindVM(guid)
	add("find", s, err)
	s, err = ScriptEnsureVMRole("vm01", guid)
	add("ensure", s, err)
	s, err = ScriptReadVMRole("vm01")
	add("readrole", s, err)
	s, err = ScriptRemoveVMRole("vm01", "b82be597-3315-463b-83f8-a78b8320bfed")
	add("removerole", s, err)
	s, err = ScriptReadOwners("vm01")
	add("readowners", s, err)
	s, err = ScriptSetOwners("vm01", []string{"hv-node02", "HV-NODE11"})
	add("setowners", s, err)
	s, err = ScriptResetOwners("vm01")
	add("reset", s, err)
	s, err = ScriptReadAffinity("Zabbix Test Split")
	add("readaff", s, err)
	s, err = ScriptCreateAffinity("Zabbix Test Split", "DifferentNode", []string{"a", "b"}, true, true)
	add("createaff", s, err)
	s, err = ScriptUpdateAffinity("r", AffinityUpdate{Add: []string{"c"}, Remove: []string{"a"}, SetFlags: true, Enabled: false, Soft: true})
	add("updateaff", s, err)
	s, err = ScriptRemoveAffinity("r")
	add("removeaff", s, err)
	return m
}

func TestScriptsNeverUseClusterParam(t *testing.T) {
	for k, s := range allScripts(t) {
		if clusterParam.MatchString(s) {
			t.Errorf("%s uses -Cluster:\n%s", k, s)
		}
		if !strings.HasPrefix(s, "$ErrorActionPreference='Stop'") {
			t.Errorf("%s lacks ErrorActionPreference", k)
		}
		if len(s) > MaxScriptBytes {
			t.Errorf("%s too large: %d", k, len(s))
		}
		if strings.Contains(s, "Enable-ClusterAffinityRule") {
			t.Errorf("%s uses Enable-ClusterAffinityRule", k)
		}
	}
}

func TestScriptContents(t *testing.T) {
	m := allScripts(t)
	mustContain := map[string][]string{
		"find":       {"Get-VM -Id '" + guid + "'"},
		"ensure":     {"Add-ClusterVirtualMachineRole -VMId $id -Name $name", "Remove-ClusterGroup -Name $name -RemoveResources -Force", "'Virtual Machine'"},
		"removerole": {"Remove-ClusterGroup -Name $name -RemoveResources -Force"},
		"setowners":  {"@('HV-NODE02','HV-NODE11')", "Set-ClusterOwnerNode -Group $grp -Owners $want"},
		"reset":      {"-Owners ''"},
		"readaff":    {"Get-ClusterAffinityRule -Name 'Zabbix Test Split'"},
		"createaff":  {"New-ClusterAffinityRule -Name $n -RuleType DifferentNode", "Add-ClusterGroupToAffinityRule -Name $n -Groups @('a','b')", "Set-ClusterAffinityRule -Name $n -Enabled 1 -SoftAntiAffinity 1"},
		"updateaff":  {"Add-ClusterGroupToAffinityRule -Name $n -Groups @('c')", "Remove-ClusterGroupFromAffinityRule -Name $n -Groups @('a')", "-Enabled 0 -SoftAntiAffinity 1"},
		"removeaff":  {"Remove-ClusterAffinityRule -Name $n"},
	}
	for k, subs := range mustContain {
		for _, sub := range subs {
			if !strings.Contains(m[k], sub) {
				t.Errorf("%s missing %q:\n%s", k, sub, m[k])
			}
		}
	}
	// Add must precede Remove in updates.
	if strings.Index(m["updateaff"], "Add-Cluster") > strings.Index(m["updateaff"], "Remove-Cluster") {
		t.Error("update should add before remove")
	}
	// Owner scripts must never touch possible owners or failback.
	for k, s := range m {
		if strings.Contains(s, "PossibleOwner") || strings.Contains(s, "AutoFailback") {
			t.Errorf("%s touches possible owners/failback", k)
		}
	}
}

func TestScriptsRejectBadInput(t *testing.T) {
	if _, err := ScriptEnsureVMRole("a'; Remove-VM *; '", guid); err == nil {
		t.Error("injection in name accepted")
	}
	if _, err := ScriptEnsureVMRole("ok", "not-a-guid"); err == nil {
		t.Error("bad guid accepted")
	}
	if _, err := ScriptSetOwners("g", []string{"a;b"}); err == nil {
		t.Error("bad node accepted")
	}
	if _, err := ScriptCreateAffinity("r", "Bogus", []string{"a"}, true, true); err == nil {
		t.Error("bad rule type accepted")
	}
	if _, err := ScriptCreateAffinity("r", "DifferentNode", nil, true, true); err == nil {
		t.Error("empty groups accepted")
	}
	if _, err := ScriptCreateAffinity("r", "DifferentNode", []string{"a b"}, true, true); err == nil {
		t.Error("bad group accepted")
	}
}

func TestParseOwners(t *testing.T) {
	cases := map[string][]string{
		`{"exists":true,"owners":[]}`:                  {},
		`{"exists":true,"owners":null}`:                {},
		`{"exists":true,"owners":"HV-NODE02"}`:         {"HV-NODE02"},
		`{"exists":true,"owners":["HV-NODE02"]}`:       {"HV-NODE02"},
		`{"exists":true,"owners":["B","A","C"]}`:       {"B", "A", "C"},
		"\r\n{\"exists\":true,\"owners\":[\"X\"]}\r\n": {"X"},
	}
	for in, want := range cases {
		var r ownersResult
		if err := ParseJSON(in, &r); err != nil {
			t.Fatalf("%q: %v", in, err)
		}
		got := []string(r.Owners)
		if len(got) == 0 && len(want) == 0 {
			continue
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%q: got %v want %v", in, got, want)
		}
	}
	var r ownersResult
	if err := ParseJSON("", &r); err == nil {
		t.Error("empty output should error")
	}
	if err := ParseJSON("garbage", &r); err == nil {
		t.Error("garbage should error")
	}
}

func TestParseAffinity(t *testing.T) {
	var r affinityResult
	if err := ParseJSON(`{"exists":true,"rule_type":"DifferentNode","enabled":true,"soft":false,"groups":"vm1"}`, &r); err != nil {
		t.Fatal(err)
	}
	if !r.Exists || r.RuleType != "DifferentNode" || !r.Enabled || r.Soft || !reflect.DeepEqual([]string(r.Groups), []string{"vm1"}) {
		t.Errorf("%+v", r)
	}
}

func TestDiffGroups(t *testing.T) {
	add, rm := DiffGroups([]string{"a", "b", "c"}, []string{"c", "d", "b", "e"})
	if !reflect.DeepEqual(add, []string{"d", "e"}) || !reflect.DeepEqual(rm, []string{"a"}) {
		t.Errorf("add=%v rm=%v", add, rm)
	}
	add, rm = DiffGroups([]string{"a"}, []string{"a"})
	if len(add) != 0 || len(rm) != 0 {
		t.Errorf("expected no diff, got %v %v", add, rm)
	}
}

func TestOwnersEqualFold(t *testing.T) {
	if !OwnersEqualFold([]string{"a", "B"}, []string{"A", "b"}) || OwnersEqualFold([]string{"a", "b"}, []string{"b", "a"}) {
		t.Error("OwnersEqualFold")
	}
}
