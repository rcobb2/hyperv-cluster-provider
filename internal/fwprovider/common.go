package fwprovider

import (
	"context"
	"fmt"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/rcobb2/hyperv-cluster-provider/clusterclient"
)

// configureCluster extracts the shared *clusterclient.ClusterClient provider
// data.
func configureCluster(req resource.ConfigureRequest, diags *diag.Diagnostics) *clusterclient.ClusterClient {
	return clusterFromProviderData(req.ProviderData, diags)
}

// dataSourceData is what the provider hands to data sources: the shared
// cluster client plus the provider-level Rubrik credentials attribute.
type dataSourceData struct {
	Cluster           *clusterclient.ClusterClient
	RubrikCredentials string
}

func clusterFromProviderData(data any, diags *diag.Diagnostics) *clusterclient.ClusterClient {
	if data == nil {
		return nil
	}
	if d, ok := data.(*dataSourceData); ok {
		return d.Cluster
	}
	c, ok := data.(*clusterclient.ClusterClient)
	if !ok {
		diags.AddError("Unexpected provider data", fmt.Sprintf("expected *clusterclient.ClusterClient, got %T", data))
		return nil
	}
	return c
}

// surfaceWarnings attaches the member-discovery warnings (once per process,
// to whichever operation, in either half of the provider, triggered
// discovery) as warning diagnostics.
func surfaceWarnings(c *clusterclient.ClusterClient, diags *diag.Diagnostics) {
	if c == nil {
		return
	}
	for _, w := range c.TakeWarnings() {
		diags.AddWarning(w, "")
	}
}

func stringSetFrom(ctx context.Context, in []string, diags *diag.Diagnostics) types.Set {
	s, d := types.SetValueFrom(ctx, types.StringType, in)
	diags.Append(d...)
	return s
}

func stringListFrom(ctx context.Context, in []string, diags *diag.Diagnostics) types.List {
	if in == nil {
		in = []string{}
	}
	l, d := types.ListValueFrom(ctx, types.StringType, in)
	diags.Append(d...)
	return l
}
