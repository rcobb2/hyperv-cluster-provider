package clusterclient

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/rcobb2/hyperv-cluster-provider/api"
	"github.com/rcobb2/hyperv-cluster-provider/cluster"
)

func swJSON(name string, bw int) string {
	return fmt.Sprintf(`{"name":%q,"switch_type":"External","net_adapter_names":["NIC1","NIC2"],"embedded_teaming_enabled":true,"bandwidth_reservation_mode":"Absolute","default_flow_minimum_bandwidth_absolute":%d,"iov_enabled":false}`, name, bw)
}

func TestParseSwitchesSingleObjectAndArray(t *testing.T) {
	one := `{"name":"A","switch_type":"Internal","net_adapter_names":"Ethernet 1","embedded_teaming_enabled":false,"bandwidth_reservation_mode":"Default","default_flow_minimum_bandwidth_absolute":0,"iov_enabled":true}`
	got, err := cluster.ParseSwitches(one)
	if err != nil || len(got) != 1 || !reflect.DeepEqual(got[0].NetAdapterNames, []string{"Ethernet 1"}) || !got[0].IovEnabled {
		t.Fatalf("%+v %v", got, err)
	}
	got, err = cluster.ParseSwitches("[" + swJSON("A", 5) + "," + swJSON("B", 7) + "]")
	if err != nil || len(got) != 2 || got[1].DefaultFlowMinimumBandwidthAbsolute != 7 || len(got[0].NetAdapterNames) != 2 {
		t.Fatalf("%+v %v", got, err)
	}
	got, err = cluster.ParseSwitches("[]")
	if err != nil || len(got) != 0 {
		t.Fatalf("%v %v", got, err)
	}
	if strings.Contains(cluster.ScriptListSwitches, "-Cluster ") || strings.Contains(cluster.ScriptListSwitches, "-ComputerName") {
		t.Fatal("script must be local")
	}
}

// sixNodes builds 6 Up members (plus optional Down ones) with per-node switch output.
func switchEnv(t *testing.T, up int, down []string, out func(node string) string, conn ...string) *ClusterClient {
	t.Helper()
	cc, _, _ := newExtEnv(t, func(r *scriptedRunner, o *Options) {
		o.Members.All = nil
		o.Clients = map[string]api.Client{}
		for i := 1; i <= up; i++ {
			n := fmt.Sprintf("hv%d", i)
			o.Members.All = append(o.Members.All, cluster.Member{Name: strings.ToUpper(n), FQDN: n + ".test", Up: true})
			o.Clients[n+".test"] = &fakeNode{name: n + ".test", rec: &recorder{}}
		}
		for _, n := range down {
			o.Members.All = append(o.Members.All, cluster.Member{Name: strings.ToUpper(n), FQDN: n + ".test", Up: false})
			o.Clients[n+".test"] = &fakeNode{name: n + ".test", rec: &recorder{}}
		}
		for _, n := range conn {
			r.conn[n+".test"] = true
		}
		r.extra = func(node, script string) (string, bool) {
			if script == cluster.ScriptListSwitches {
				return out(strings.TrimSuffix(node, ".test")), true
			}
			return "", false
		}
	})
	return cc
}

func TestSwitchesMissingOnFiveOfSixDownNotCounted(t *testing.T) {
	cc := switchEnv(t, 6, []string{"hv7"}, func(node string) string {
		if node == "hv4" {
			return "[" + swJSON("Mgmt", 1) + "]" // single element; no VM Traffic Switch
		}
		return "[" + swJSON("VM Traffic Switch", 10) + "," + swJSON("Mgmt", 1) + "]"
	})
	rep, err := cc.Switches(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Rows) != 11 || len(rep.Unreachable) != 0 {
		t.Fatalf("%d rows, unreachable %v", len(rep.Rows), rep.Unreachable)
	}
	if len(rep.Missing) != 1 || rep.Missing[0].Name != "VM Traffic Switch" || !reflect.DeepEqual(rep.Missing[0].NodesMissing, []string{"HV4"}) {
		t.Fatalf("%+v", rep.Missing)
	}
	// sorted by name then node, node upper case
	if rep.Rows[0].Name != "Mgmt" || rep.Rows[0].Node != "HV1" || rep.Rows[5].Node != "HV6" || rep.Rows[6].Name != "VM Traffic Switch" || rep.Rows[6].Node != "HV1" {
		t.Fatalf("%+v", rep.Rows)
	}
}

func TestSwitchesNamesFilter(t *testing.T) {
	cc := switchEnv(t, 3, nil, func(node string) string {
		if node == "hv2" {
			return "[" + swJSON("Mgmt", 1) + "]"
		}
		return "[" + swJSON("Other", 1) + "," + swJSON("Mgmt", 1) + "]"
	})
	rep, _ := cc.Switches(ctx, []string{"mgmt", "Ghost"})
	for _, r := range rep.Rows {
		if r.Name != "Mgmt" {
			t.Fatalf("filter leaked %+v", r)
		}
	}
	if len(rep.Rows) != 3 {
		t.Fatalf("%+v", rep.Rows)
	}
	// Ghost was asked for and exists nowhere: missing on every queried node.
	if len(rep.Missing) != 1 || rep.Missing[0].Name != "Ghost" || len(rep.Missing[0].NodesMissing) != 3 {
		t.Fatalf("%+v", rep.Missing)
	}
}

func TestSwitchesUnreachableUpNodeReported(t *testing.T) {
	cc := switchEnv(t, 3, nil, func(string) string { return "[" + swJSON("S", 1) + "]" }, "hv2")
	rep, err := cc.Switches(ctx, []string{"S"})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(rep.Unreachable, []string{"HV2"}) || len(rep.Rows) != 2 || len(rep.Missing) != 0 {
		t.Fatalf("%+v", rep)
	}
}
