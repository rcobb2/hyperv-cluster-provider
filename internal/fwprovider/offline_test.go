package fwprovider

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/hashicorp/terraform-plugin-sdk/v2/terraform"
	"github.com/masterzen/winrm"

	"github.com/rcobb2/hyperv-cluster-provider/cluster"
	"github.com/rcobb2/hyperv-cluster-provider/clusterclient"
	sdkprovider "github.com/rcobb2/hyperv-cluster-provider/internal/provider"
)

type failRunner struct{ t *testing.T }

func (f failRunner) RunInline(_ context.Context, node, _ string) (string, string, error) {
	f.t.Errorf("host contacted inline (%s) during an offline operation", node)
	return "", "", nil
}

func (f failRunner) Client(node string) (*winrm.Client, error) {
	f.t.Errorf("client built for %s during an offline operation", node)
	return nil, nil
}

func (f failRunner) Run(_ context.Context, node, _ string) (string, string, error) {
	f.t.Errorf("host contacted (%s) during an offline operation", node)
	return "", "", nil
}

// objectOf builds an object value of type ty with the given attributes set and
// every other attribute null.
func objectOf(t *testing.T, ty tftypes.Type, set map[string]tftypes.Value) tftypes.Value {
	t.Helper()
	obj := ty.(tftypes.Object)
	vals := map[string]tftypes.Value{}
	for name, at := range obj.AttributeTypes {
		if v, ok := set[name]; ok {
			vals[name] = v
		} else {
			vals[name] = tftypes.NewValue(at, nil)
		}
	}
	return tftypes.NewValue(ty, vals)
}

func dyn(t *testing.T, v tftypes.Value) *tfprotov6.DynamicValue {
	t.Helper()
	d, err := tfprotov6.NewDynamicValue(v.Type(), v)
	if err != nil {
		t.Fatal(err)
	}
	return &d
}

// TestOfflineConfigureAndPlan: the provider configures in cluster mode and
// plans (create and update) the placement resources with zero host calls.
func TestOfflineConfigureAndPlan(t *testing.T) {
	clusterclient.ResetShared()
	old := newRunner
	defer func() { newRunner = old }()
	newRunner = func(cluster.Config) clusterclient.NodeRunner { return failRunner{t} }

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
		"tls_fingerprints": tftypes.NewValue(tftypes.Map{ElementType: str},
			map[string]tftypes.Value{"hv1.example.edu": tftypes.NewValue(str, "aa")}),
	})
	cr, err := srv.ConfigureProvider(ctx, &tfprotov6.ConfigureProviderRequest{Config: dyn(t, cfg)})
	if err != nil || len(cr.Diagnostics) > 0 {
		t.Fatalf("configure: %v %v", err, cr.Diagnostics)
	}

	list := func(v ...string) tftypes.Value {
		var vs []tftypes.Value
		for _, s := range v {
			vs = append(vs, tftypes.NewValue(str, s))
		}
		return tftypes.NewValue(tftypes.List{ElementType: str}, vs)
	}
	set := func(v ...string) tftypes.Value {
		var vs []tftypes.Value
		for _, s := range v {
			vs = append(vs, tftypes.NewValue(str, s))
		}
		return tftypes.NewValue(tftypes.Set{ElementType: str}, vs)
	}
	cases := map[string]map[string]tftypes.Value{
		"hyperv_vm_role":       {"vm_name": tftypes.NewValue(str, "vm1"), "vm_id": tftypes.NewValue(str, "11111111-1111-1111-1111-111111111111")},
		"hyperv_owner_nodes":   {"group": tftypes.NewValue(str, "vm1"), "owners": list("HV1", "HV2")},
		"hyperv_affinity_rule": {"name": tftypes.NewValue(str, "rule"), "groups": set("vm1", "vm2")},
	}
	for name, attrs := range cases {
		rs, ok := sch.ResourceSchemas[name]
		if !ok {
			t.Fatalf("no schema for %s", name)
		}
		ty := rs.ValueType()
		null := tftypes.NewValue(ty, nil)
		proposed := objectOf(t, ty, attrs)
		// create plan
		resp, err := srv.PlanResourceChange(ctx, &tfprotov6.PlanResourceChangeRequest{
			TypeName: name, PriorState: dyn(t, null), ProposedNewState: dyn(t, proposed), Config: dyn(t, proposed),
		})
		if err != nil || len(resp.Diagnostics) > 0 {
			t.Fatalf("%s create plan: %v %v", name, err, resp.Diagnostics)
		}
		// update/replace plan against an existing state (a changed required attribute)
		prior, err := resp.PlannedState.Unmarshal(ty)
		if err != nil {
			t.Fatal(err)
		}
		resp2, err := srv.PlanResourceChange(ctx, &tfprotov6.PlanResourceChangeRequest{
			TypeName: name, PriorState: dyn(t, prior), ProposedNewState: dyn(t, proposed), Config: dyn(t, proposed),
		})
		if err != nil || len(resp2.Diagnostics) > 0 {
			t.Fatalf("%s update plan: %v %v", name, err, resp2.Diagnostics)
		}
	}
}

// countRunner serves discovery and the owner read, counting discovery calls.
type countRunner struct {
	mu        sync.Mutex
	discovery int
}

func (c *countRunner) Run(_ context.Context, _, script string) (string, string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if script == cluster.ScriptListNodes {
		c.discovery++
		return `[{"Name":"hv1","State":"Up"},{"Name":"hv2","State":"Up"}]`, "", nil
	}
	return `{"exists":true,"owners":["HV1"]}`, "", nil
}
func (c *countRunner) RunInline(context.Context, string, string) (string, string, error) {
	return "[]", "", nil
}
func (c *countRunner) Client(string) (*winrm.Client, error) { return nil, nil }

// TestSharedClientAcrossHalves: both halves' Configure resolve to one client;
// a framework read goes through it and discovery runs once for both.
func TestSharedClientAcrossHalves(t *testing.T) {
	clusterclient.ResetShared()
	old := newRunner
	defer func() { newRunner = old }()
	cr := &countRunner{}
	newRunner = func(cluster.Config) clusterclient.NodeRunner { return cr }

	ctx := context.Background()
	srv := providerserver.NewProtocol6(New("test")())()
	sch, err := srv.GetProviderSchema(ctx, &tfprotov6.GetProviderSchemaRequest{})
	if err != nil {
		t.Fatal(err)
	}
	str := tftypes.String
	pin := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	cfg := objectOf(t, sch.Provider.ValueType(), map[string]tftypes.Value{
		"nodes":    tftypes.NewValue(tftypes.List{ElementType: str}, []tftypes.Value{tftypes.NewValue(str, "hv1.example.edu")}),
		"user":     tftypes.NewValue(str, "u"),
		"password": tftypes.NewValue(str, "p"),
		"tls_fingerprints": tftypes.NewValue(tftypes.Map{ElementType: str}, map[string]tftypes.Value{
			"hv1.example.edu": tftypes.NewValue(str, pin), "hv2.example.edu": tftypes.NewValue(str, pin)}),
	})
	if cr, err := srv.ConfigureProvider(ctx, &tfprotov6.ConfigureProviderRequest{Config: dyn(t, cfg)}); err != nil || len(cr.Diagnostics) > 0 {
		t.Fatalf("configure: %v %v", err, cr.Diagnostics)
	}
	// SDKv2 half, same effective configuration.
	sdk := sdkprovider.New("test", "")()
	rc := terraform.NewResourceConfigRaw(map[string]interface{}{
		"nodes": []interface{}{"hv1.example.edu"}, "user": "u", "password": "p",
		"tls_fingerprints": map[string]interface{}{"hv1.example.edu": pin, "hv2.example.edu": pin},
	})
	if diags := sdk.Configure(ctx, rc); diags.HasError() {
		t.Fatalf("sdk configure: %v", diags)
	}
	sdkCC, ok := sdk.Meta().(*clusterclient.ClusterClient)
	if !ok {
		t.Fatalf("sdk meta is %T", sdk.Meta())
	}
	shared := clusterclient.Shared(clusterclient.ConnConfig{
		Seeds: []string{"hv1.example.edu"}, User: "u", Password: "p", Port: 5986,
		Fingerprints: map[string]string{"hv1.example.edu": pin, "hv2.example.edu": pin}, Timeout: 120 * time.Second,
	}, nil)
	if shared != sdkCC {
		t.Fatal("SDK and framework halves must share one ClusterClient")
	}
	if cr.discovery != 0 {
		t.Fatal("configure must not contact a host")
	}

	// Framework read through the shared client.
	name := "hyperv_owner_nodes"
	ty := sch.ResourceSchemas[name].ValueType()
	state := objectOf(t, ty, map[string]tftypes.Value{"id": tftypes.NewValue(str, "vm1"), "group": tftypes.NewValue(str, "vm1"),
		"owners": tftypes.NewValue(tftypes.List{ElementType: str}, []tftypes.Value{tftypes.NewValue(str, "HV1")})})
	rr, err := srv.ReadResource(ctx, &tfprotov6.ReadResourceRequest{TypeName: name, CurrentState: dyn(t, state)})
	if err != nil || len(rr.Diagnostics) > 0 {
		t.Fatalf("read: %v %v", err, rr.Diagnostics)
	}
	// SDK half triggers nothing new.
	if m := sdkCC.Members(); m == nil || len(m.All) != 2 {
		t.Fatalf("members %+v", m)
	}
	if cr.discovery != 1 {
		t.Fatalf("discovery ran %d times, want 1", cr.discovery)
	}
}
