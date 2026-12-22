package clusterclient

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/rcobb2/hyperv-cluster-provider/cluster"
)

func vmJSON(name, id string) string {
	return fmt.Sprintf(`{"id":%q,"name":%q,"state":"Running","generation":2,"processor_count":2,"memory_startup_bytes":1073741824,"dynamic_memory":false,"notes":"n",`+
		`"network_adaptors":[{"name":"nic","switch_name":"S","mac_address":"00155D357001","dynamic_mac_address":false,"vlan_id":5},{"name":"nic2","switch_name":"S","mac_address":"000000000000","dynamic_mac_address":true,"vlan_id":0}],"hard_disk_paths":[%q]}`,
		id, name, `C:\`+name+`.vhdx`)
}

func vmEnv(t *testing.T, perNode map[string][]string, groups string, conn ...string) *ClusterClient {
	t.Helper()
	cc, _, _ := newExtEnv(t, func(r *scriptedRunner, o *Options) {
		for _, n := range conn {
			r.conn[n+".test"] = true
		}
		r.extra = func(node, script string) (string, bool) {
			switch script {
			case cluster.ScriptListVMs:
				return "[" + strings.Join(perNode[strings.TrimSuffix(node, ".test")], ",") + "]", true
			case cluster.ScriptListVMGroups:
				return groups, true
			}
			return "", false
		}
	})
	return cc
}

func TestVMsFactsClusteredAndOrder(t *testing.T) {
	cc := vmEnv(t, map[string][]string{
		"hv1": {vmJSON("zeta", "AAAAAAAA-0000-0000-0000-000000000001")},
		"hv2": {vmJSON("alpha", "AAAAAAAA-0000-0000-0000-000000000002"), vmJSON("beta", "AAAAAAAA-0000-0000-0000-000000000003")},
		"hv3": {},
	}, `[{"name":"role-for-alpha","vm_id":"aaaaaaaa-0000-0000-0000-000000000002"},{"name":"beta","vm_id":""}]`)
	rep, err := cc.VMs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, v := range rep.VMs {
		names = append(names, v.Name)
	}
	if !reflect.DeepEqual(names, []string{"alpha", "beta", "zeta"}) || len(rep.Unreachable) != 0 {
		t.Fatalf("%v %v", names, rep.Unreachable)
	}
	a, b, z := rep.VMs[0], rep.VMs[1], rep.VMs[2]
	if a.Host != "HV2" || !a.Clustered || !b.Clustered || z.Clustered || z.Host != "HV1" {
		t.Fatalf("%+v %+v %+v", a, b, z)
	}
	if a.ID != "aaaaaaaa-0000-0000-0000-000000000002" || len(a.NICs) != 2 || a.NICs[0].MAC != "00:15:5D:35:70:01" || a.NICs[1].MAC != "" || !a.NICs[1].DynamicMAC || a.NICs[0].VlanID != 5 {
		t.Fatalf("%+v", a)
	}
	if !reflect.DeepEqual(a.HardDiskPaths, []string{`C:\alpha.vhdx`}) {
		t.Fatalf("%v", a.HardDiskPaths)
	}
}

func TestVMsUnreachableMemberListed(t *testing.T) {
	cc := vmEnv(t, map[string][]string{"hv1": {vmJSON("a", "1")}, "hv3": {vmJSON("c", "3")}}, "[]", "hv2")
	rep, err := cc.VMs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(rep.Unreachable, []string{"HV2"}) || len(rep.VMs) != 2 {
		t.Fatalf("%+v", rep)
	}
}

func TestVMsDuplicateNameIsError(t *testing.T) {
	cc := vmEnv(t, map[string][]string{"hv1": {vmJSON("dup", "1")}, "hv2": {vmJSON("dup", "2")}}, "[]")
	_, err := cc.VMs(ctx)
	if err == nil || !strings.Contains(err.Error(), `"dup" on HV1, HV2`) {
		t.Fatalf("%v", err)
	}
}

func TestGroupsAndAffinityViaAnyMember(t *testing.T) {
	cc, run, _ := newExtEnv(t, func(r *scriptedRunner, _ *Options) {
		r.extra = func(_, script string) (string, bool) {
			switch script {
			case cluster.ScriptListGroups:
				return `[{"name":"b","group_type":"VirtualMachine","owner_node":"hv2","state":"Online","priority":3000,"preferred_owners":["hv2","hv1"]},{"name":"a","group_type":"ClusterStorage","owner_node":"hv1","state":"Online","priority":0,"preferred_owners":null}]`, true
			case cluster.ScriptListAffinity:
				return `{"name":"r","rule_type":"DifferentNode","enabled":true,"soft_anti_affinity":true,"groups":["y","x"]}`, true
			}
			return "", false
		}
	})
	gs, err := cc.ClusterGroups(ctx)
	if err != nil || len(gs) != 2 || gs[0].Name != "a" || !reflect.DeepEqual([]string(gs[1].PreferredOwners), []string{"HV2", "HV1"}) || len(gs[0].PreferredOwners) != 0 {
		t.Fatalf("%+v %v", gs, err)
	}
	rs, err := cc.AffinityRules(ctx)
	if err != nil || len(rs) != 1 || !reflect.DeepEqual([]string(rs[0].Groups), []string{"x", "y"}) {
		t.Fatalf("%+v %v", rs, err)
	}
	// one call each, to a single member
	if n := len(run.find(cluster.ScriptListGroups)); n != 1 {
		t.Fatalf("%d group scripts", n)
	}
}
