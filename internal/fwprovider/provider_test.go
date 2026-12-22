package fwprovider

import (
	"context"
	"testing"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-go/tfprotov5"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-mux/tf5muxserver"

	sdkprovider "github.com/rcobb2/hyperv-cluster-provider/internal/provider"
)

func TestProviderServerAndSchemas(t *testing.T) {
	srv := providerserver.NewProtocol6(New("test")())()
	resp, err := srv.GetProviderSchema(context.Background(), &tfprotov6.GetProviderSchemaRequest{})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range resp.Diagnostics {
		t.Errorf("schema diagnostic: %s: %s", d.Summary, d.Detail)
	}
	for _, name := range []string{"hyperv_vm_role", "hyperv_owner_nodes", "hyperv_affinity_rule"} {
		if _, ok := resp.ResourceSchemas[name]; !ok {
			t.Errorf("missing resource %s", name)
		}
	}
}

func TestResourceSchemasValidate(t *testing.T) {
	for _, f := range []func() resource.Resource{NewVMRoleResource, NewOwnerNodesResource, NewAffinityRuleResource} {
		r := f()
		var resp resource.SchemaResponse
		r.Schema(context.Background(), resource.SchemaRequest{}, &resp)
		if d := resp.Schema.ValidateImplementation(context.Background()); d.HasError() {
			t.Errorf("%T: %v", r, d)
		}
	}
}

// TestMuxedSchemasIdentical proves the framework and SDKv2 provider-level
// schemas match (required by tf5muxserver) and that no resource or data
// source name collides.
func TestMuxedServer(t *testing.T) {
	ctx := context.Background()
	mux, err := tf5muxserver.NewMuxServer(ctx,
		func() tfprotov5.ProviderServer { return sdkprovider.New("test", "")().GRPCProvider() },
		providerserver.NewProtocol5(New("test")()),
	)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := mux.ProviderServer().GetProviderSchema(ctx, &tfprotov5.GetProviderSchemaRequest{})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range resp.Diagnostics {
		t.Errorf("mux diagnostic: %s: %s", d.Summary, d.Detail)
	}
	for _, name := range []string{"hyperv_vm_role", "hyperv_owner_nodes", "hyperv_affinity_rule", "hyperv_machine_instance", "hyperv_vhd"} {
		if _, ok := resp.ResourceSchemas[name]; !ok {
			t.Errorf("missing resource %s", name)
		}
	}
}
