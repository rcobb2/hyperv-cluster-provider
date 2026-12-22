package provider

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
	"github.com/hashicorp/terraform-plugin-sdk/v2/terraform"
	"github.com/masterzen/winrm"

	"github.com/rcobb2/hyperv-cluster-provider/api"
	"github.com/rcobb2/hyperv-cluster-provider/cluster"
	"github.com/rcobb2/hyperv-cluster-provider/clusterclient"
)

func waitNIC(wait bool) map[string]interface{} {
	n := nicType("eth0", "dynamic")
	n["wait_for_ips"] = wait
	return n
}

// Read (resource and data source) must never wait for IP addresses, even when
// wait_for_ips is set; Create and Update wait only when it is.
func TestReadNeverWaitsForIps(t *testing.T) {
	r := resourceHyperVMachineInstance()
	f := &fakeCluster{vmExists: true, roleExists: true, state: api.VmState_Running}
	f.nics = []api.VmNetworkAdapter{{Name: "eth0", DynamicMacAddress: true}}
	st := upstreamMachineState(t, []interface{}{upstreamNIC("eth0", "")})
	st.ID = "vm1"
	st.Attributes["network_adaptors.0.wait_for_ips"] = "true"
	_, err := r.RefreshWithoutUpgrade(context.Background(), st, f)
	if err != nil {
		t.Fatalf("refresh: %v", err)
	}
	if f.has("WaitIps") {
		t.Fatal("resource Read waited for IPs")
	}

	ds := dataSourceHyperVMachineInstance()
	d := schema.TestResourceDataRaw(t, ds.Schema, map[string]interface{}{
		"name":             "vm1",
		"network_adaptors": []interface{}{map[string]interface{}{"name": "eth0", "wait_for_ips": true}},
	})
	if diags := ds.ReadContext(context.Background(), d, f); diags.HasError() {
		t.Fatalf("data source read: %v", diags)
	}
	if f.has("WaitIps") {
		t.Fatal("data source Read waited for IPs")
	}
}

func TestCreateAndUpdateWaitForIpsOnlyWhenConfigured(t *testing.T) {
	r := resourceHyperVMachineInstance()
	for _, wait := range []bool{true, false} {
		f := &fakeCluster{}
		cfg := vmCfg([]interface{}{waitNIC(wait)})
		if _, err := applyOnce(t, r, nil, cfg, f); err != nil {
			t.Fatal(err)
		}
		if f.has("WaitIps") != wait {
			t.Fatalf("create with wait_for_ips=%v: waited=%v (%s)", wait, f.has("WaitIps"), f.order())
		}

		f = &fakeCluster{vmExists: true, roleExists: true, state: api.VmState_Running}
		f.nics = []api.VmNetworkAdapter{{Name: "eth0", DynamicMacAddress: true}}
		f.createdNICs = f.nics
		st := upstreamMachineState(t, []interface{}{upstreamNIC("eth0", "")})
		st.Attributes["network_adaptors.0.mac_type"] = "dynamic"
		st.Attributes["clustered"] = "true"
		cfg = vmCfg([]interface{}{waitNIC(wait)})
		cfg["notes"] = "changed"
		cfg["state"] = "Running"
		if _, err := applyOnce(t, r, st, cfg, f); err != nil {
			t.Fatal(err)
		}
		if f.has("WaitIps") != wait {
			t.Fatalf("update with wait_for_ips=%v: waited=%v (%s)", wait, f.has("WaitIps"), f.order())
		}
	}
}

// failNodeRunner fails the test on any host contact.
type failNodeRunner struct {
	t     *testing.T
	calls atomic.Int32
}

func (f *failNodeRunner) hit(what string) {
	f.calls.Add(1)
	f.t.Errorf("host contacted (%s) during an offline operation", what)
}
func (f *failNodeRunner) Run(_ context.Context, node, _ string) (string, string, error) {
	f.hit("Run " + node)
	return "", "", nil
}
func (f *failNodeRunner) RunInline(_ context.Context, node, _ string) (string, string, error) {
	f.hit("RunInline " + node)
	return "", "", nil
}
func (f *failNodeRunner) Client(node string) (*winrm.Client, error) {
	f.hit("Client " + node)
	return nil, nil
}

// TestOfflineClusterConfigureAndDiff: cluster mode configures and diffs an
// existing hyperv_machine_instance (state + config) with zero runner calls, so
// `plan -refresh=false` works offline; the first operation that needs a host
// is what runs discovery (and fails here, with the error cached).
func TestOfflineClusterConfigureAndDiff(t *testing.T) {
	clusterclient.ResetShared()
	old := newClusterRunner
	defer func() { newClusterRunner = old }()
	fr := &failNodeRunner{t: t}
	newClusterRunner = func(cluster.Config) clusterclient.NodeRunner { return fr }

	p := New("test", "")()
	rc := terraform.NewResourceConfigRaw(map[string]interface{}{
		"nodes":            []interface{}{"hv1.example.edu"},
		"user":             "u",
		"password":         "p",
		"tls_fingerprints": map[string]interface{}{"hv1.example.edu": testPin},
	})
	if diags := p.Configure(context.Background(), rc); diags.HasError() {
		t.Fatalf("configure: %v", diags)
	}
	meta := p.Meta()
	if _, ok := meta.(clusterclient.Ext); !ok {
		t.Fatalf("meta is %T, want the cluster client", meta)
	}

	r := p.ResourcesMap["hyperv_machine_instance"]
	st := upstreamMachineState(t, []interface{}{upstreamNIC("eth0", "")})
	cfg := machineConfig([]interface{}{moduleNIC("eth0", "")})
	cfg["state"] = "Running"
	assertNoDiffRaw(t, r, st, cfg, meta)
	cfg["notes"] = "changed" // a real diff is still computed offline
	if d, err := diffRaw(t, r, st, cfg, meta); err != nil || d == nil || d.Empty() {
		t.Fatalf("expected a diff: %v %v", d, err)
	}
	// plan of a new VM (CustomizeDiff, no PlanCreation)
	if _, err := diffRaw(t, r, nil, cfg, meta); err != nil {
		t.Fatal(err)
	}
	if n := fr.calls.Load(); n != 0 {
		t.Fatalf("%d runner calls while offline", n)
	}
}
