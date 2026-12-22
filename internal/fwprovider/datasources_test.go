package fwprovider

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/masterzen/winrm"

	"github.com/rcobb2/hyperv-cluster-provider/cluster"
	"github.com/rcobb2/hyperv-cluster-provider/clusterclient"
)

// dsRunner answers discovery and the three facts scripts per node.
type dsRunner struct {
	mu      sync.Mutex
	vms     map[string]string // node short name -> JSON array
	groups  string
	rules   string
	vmGrp   string
	connErr map[string]bool // node short name -> connection failure for ScriptListVMs
}

func (r *dsRunner) Run(_ context.Context, node, script string) (string, string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	short := strings.SplitN(node, ".", 2)[0]
	switch script {
	case cluster.ScriptListNodes:
		return `[{"Name":"hv1","State":"Up"},{"Name":"hv2","State":"Up"}]`, "", nil
	case cluster.ScriptListVMs:
		if r.connErr[short] {
			return "", "", &cluster.ConnError{Node: node, Err: fmt.Errorf("dial timeout")}
		}
		return r.vms[short], "", nil
	case cluster.ScriptListVMGroups:
		return r.vmGrp, "", nil
	case cluster.ScriptListGroups:
		return r.groups, "", nil
	case cluster.ScriptListAffinity:
		return r.rules, "", nil
	}
	return "[]", "", nil
}
func (r *dsRunner) RunInline(ctx context.Context, node, s string) (string, string, error) {
	return r.Run(ctx, node, s)
}
func (r *dsRunner) Client(string) (*winrm.Client, error) { return nil, nil }

const dsPin = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func dsServer(t *testing.T, r clusterclient.NodeRunner) (tfprotov6.ProviderServer, *tfprotov6.GetProviderSchemaResponse) {
	t.Helper()
	clusterclient.ResetShared()
	old := newRunner
	t.Cleanup(func() { newRunner = old; clusterclient.ResetShared() })
	newRunner = func(cluster.Config) clusterclient.NodeRunner { return r }
	ctx := context.Background()
	srv := providerserver.NewProtocol6(New("test")())()
	sch, err := srv.GetProviderSchema(ctx, &tfprotov6.GetProviderSchemaRequest{})
	if err != nil {
		t.Fatal(err)
	}
	str := tftypes.String
	cfg := objectOf(t, sch.Provider.ValueType(), map[string]tftypes.Value{
		"nodes":    tftypes.NewValue(tftypes.List{ElementType: str}, []tftypes.Value{tftypes.NewValue(str, "hv1.example.edu")}),
		"user":     tftypes.NewValue(str, "u"),
		"password": tftypes.NewValue(str, "p"),
		"tls_fingerprints": tftypes.NewValue(tftypes.Map{ElementType: str}, map[string]tftypes.Value{
			"hv1.example.edu": tftypes.NewValue(str, dsPin), "hv2.example.edu": tftypes.NewValue(str, dsPin)}),
	})
	if cr, err := srv.ConfigureProvider(ctx, &tfprotov6.ConfigureProviderRequest{Config: dyn(t, cfg)}); err != nil || len(cr.Diagnostics) > 0 {
		t.Fatalf("configure: %v %v", err, cr.Diagnostics)
	}
	return srv, sch
}

func readDS(t *testing.T, srv tfprotov6.ProviderServer, sch *tfprotov6.GetProviderSchemaResponse, name string, set map[string]tftypes.Value) (map[string]tftypes.Value, []*tfprotov6.Diagnostic) {
	t.Helper()
	ty := sch.DataSourceSchemas[name].ValueType()
	cfg := objectOf(t, ty, set)
	resp, err := srv.ReadDataSource(context.Background(), &tfprotov6.ReadDataSourceRequest{TypeName: name, Config: dyn(t, cfg)})
	if err != nil {
		t.Fatal(err)
	}
	if resp.State == nil {
		return nil, resp.Diagnostics
	}
	v, err := resp.State.Unmarshal(ty)
	if err != nil {
		t.Fatal(err)
	}
	var attrs map[string]tftypes.Value
	if err := v.As(&attrs); err != nil {
		t.Fatal(err)
	}
	return attrs, resp.Diagnostics
}

func mapKeys(t *testing.T, v tftypes.Value) []string {
	t.Helper()
	var m map[string]tftypes.Value
	if err := v.As(&m); err != nil {
		t.Fatal(err)
	}
	var ks []string
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

func hasDiag(ds []*tfprotov6.Diagnostic, sev tfprotov6.DiagnosticSeverity, sub string) bool {
	for _, d := range ds {
		if d.Severity == sev && strings.Contains(d.Summary+d.Detail, sub) {
			return true
		}
	}
	return false
}

func vmObj(name, id string) string {
	return fmt.Sprintf(`{"id":%q,"name":%q,"state":"Running","generation":2,"processor_count":2,"memory_startup_bytes":1024,"dynamic_memory":true,"notes":null,"network_adaptors":{"name":"n","switch_name":"S","mac_address":"00155D357001","dynamic_mac_address":false,"vlan_id":3},"hard_disk_paths":"C:\\d.vhdx"}`, id, name)
}

func TestVMsDataSourceMapFilterAndUnreachable(t *testing.T) {
	r := &dsRunner{
		vms:     map[string]string{"hv1": "[" + vmObj("web01", "AA") + "," + vmObj("db01", "BB") + "]", "hv2": "[]"},
		vmGrp:   `{"name":"web01","vm_id":"aa"}`,
		connErr: map[string]bool{},
	}
	srv, sch := dsServer(t, r)
	attrs, diags := readDS(t, srv, sch, "hyperv_vms", nil)
	if len(diags) != 0 {
		t.Fatalf("%v", diags[0])
	}
	if ks := mapKeys(t, attrs["vms"]); fmt.Sprint(ks) != "[db01 web01]" {
		t.Fatalf("keys %v", ks)
	}
	var vms map[string]tftypes.Value
	_ = attrs["vms"].As(&vms)
	var web map[string]tftypes.Value
	_ = vms["web01"].As(&web)
	var clustered bool
	_ = web["clustered"].As(&clustered)
	var host, mac string
	_ = web["host"].As(&host)
	var nics []tftypes.Value
	_ = web["network_adaptors"].As(&nics)
	var nic map[string]tftypes.Value
	_ = nics[0].As(&nic)
	_ = nic["mac_address"].As(&mac)
	if !clustered || host != "HV1" || mac != "00:15:5D:35:70:01" {
		t.Fatalf("clustered=%v host=%q mac=%q", clustered, host, mac)
	}
	var unreach []tftypes.Value
	_ = attrs["unreachable_nodes"].As(&unreach)
	if len(unreach) != 0 {
		t.Fatal("no node should be unreachable")
	}

	// name_regex filters provider-side.
	attrs, _ = readDS(t, srv, sch, "hyperv_vms", map[string]tftypes.Value{"name_regex": tftypes.NewValue(tftypes.String, "^web")})
	if ks := mapKeys(t, attrs["vms"]); fmt.Sprint(ks) != "[web01]" {
		t.Fatalf("filtered keys %v", ks)
	}
	// bad regex is an error.
	if _, diags = readDS(t, srv, sch, "hyperv_vms", map[string]tftypes.Value{"name_regex": tftypes.NewValue(tftypes.String, "(")}); !hasDiag(diags, tfprotov6.DiagnosticSeverityError, "name_regex") {
		t.Fatalf("%v", diags)
	}

	// An Up member that cannot be queried: warning + listed.
	r.connErr["hv2"] = true
	clusterclient.ResetShared()
	srv, sch = dsServer(t, r)
	attrs, diags = readDS(t, srv, sch, "hyperv_vms", nil)
	if !hasDiag(diags, tfprotov6.DiagnosticSeverityWarning, "vms may be incomplete") {
		t.Fatalf("diags %v", diags)
	}
	_ = attrs["unreachable_nodes"].As(&unreach)
	var first string
	_ = unreach[0].As(&first)
	if len(unreach) != 1 || first != "HV2" {
		t.Fatalf("unreachable %v", unreach)
	}
}

func TestVMsDataSourceDuplicateNameIsError(t *testing.T) {
	r := &dsRunner{vms: map[string]string{"hv1": "[" + vmObj("dup", "AA") + "]", "hv2": "[" + vmObj("dup", "BB") + "]"}, vmGrp: "[]"}
	srv, sch := dsServer(t, r)
	_, diags := readDS(t, srv, sch, "hyperv_vms", nil)
	if !hasDiag(diags, tfprotov6.DiagnosticSeverityError, `"dup" on HV1, HV2`) {
		t.Fatalf("%v", diags)
	}
}

func TestClusterGroupsAndAffinityDataSources(t *testing.T) {
	r := &dsRunner{
		groups: `[{"name":"vm1","group_type":"VirtualMachine","owner_node":"hv2","state":"Online","priority":2000,"preferred_owners":["hv2","hv1"]},` +
			`{"name":"Cluster Group","group_type":"Cluster","owner_node":"hv1","state":"Online","priority":0,"preferred_owners":null}]`,
		rules: `{"name":"rule one","rule_type":"DifferentNode","enabled":true,"soft_anti_affinity":false,"groups":["vm2","vm1"]}`,
	}
	srv, sch := dsServer(t, r)
	attrs, diags := readDS(t, srv, sch, "hyperv_cluster_groups", nil)
	if len(diags) != 0 || fmt.Sprint(mapKeys(t, attrs["groups"])) != "[Cluster Group vm1]" {
		t.Fatalf("%v %v", diags, attrs)
	}
	attrs, _ = readDS(t, srv, sch, "hyperv_cluster_groups", map[string]tftypes.Value{"group_type": tftypes.NewValue(tftypes.String, "virtualmachine")})
	if ks := mapKeys(t, attrs["groups"]); fmt.Sprint(ks) != "[vm1]" {
		t.Fatalf("filtered %v", ks)
	}
	var gs map[string]tftypes.Value
	_ = attrs["groups"].As(&gs)
	var g map[string]tftypes.Value
	_ = gs["vm1"].As(&g)
	var owners []tftypes.Value
	_ = g["preferred_owners"].As(&owners)
	var o0, o1 string
	_ = owners[0].As(&o0)
	_ = owners[1].As(&o1)
	if o0 != "HV2" || o1 != "HV1" {
		t.Fatalf("owners keep cluster order: %s %s", o0, o1)
	}

	attrs, diags = readDS(t, srv, sch, "hyperv_affinity_rules", nil)
	if len(diags) != 0 || fmt.Sprint(mapKeys(t, attrs["rules"])) != "[rule one]" {
		t.Fatalf("%v %v", diags, attrs)
	}
	var rs map[string]tftypes.Value
	_ = attrs["rules"].As(&rs)
	var rule map[string]tftypes.Value
	_ = rs["rule one"].As(&rule)
	var groups []tftypes.Value
	_ = rule["groups"].As(&groups)
	var g0 string
	_ = groups[0].As(&g0)
	if g0 != "vm1" {
		t.Fatalf("groups sorted: %v", groups)
	}
}

// TestOfflineDataSourceValidate: validating the new data sources' config
// contacts no host.
func TestOfflineDataSourceValidate(t *testing.T) {
	srv, sch := dsServer(t, failRunner{t})
	for _, name := range []string{"hyperv_vms", "hyperv_affinity_rules", "hyperv_cluster_groups"} {
		ty := sch.DataSourceSchemas[name].ValueType()
		resp, err := srv.ValidateDataResourceConfig(context.Background(), &tfprotov6.ValidateDataResourceConfigRequest{TypeName: name, Config: dyn(t, objectOf(t, ty, nil))})
		if err != nil || len(resp.Diagnostics) > 0 {
			t.Fatalf("%s: %v %v", name, err, resp.Diagnostics)
		}
	}
}
