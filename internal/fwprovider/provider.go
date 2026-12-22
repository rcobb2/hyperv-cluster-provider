// Package fwprovider implements the terraform-plugin-framework half of the
// rcobb2/hyperv provider (cluster placement resources). It is muxed with the
// upstream SDKv2 provider in internal/provider.
package fwprovider

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/provider"
	"github.com/hashicorp/terraform-plugin-framework/provider/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-log/tflog"
	sdkschema "github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"

	"github.com/rcobb2/hyperv-cluster-provider/cluster"
	"github.com/rcobb2/hyperv-cluster-provider/clusterclient"
	sdkprovider "github.com/rcobb2/hyperv-cluster-provider/internal/provider"
)

var _ provider.Provider = (*hypervClusterProvider)(nil)

type hypervClusterProvider struct{ version string }

// New returns the provider factory.
func New(version string) func() provider.Provider {
	return func() provider.Provider { return &hypervClusterProvider{version: version} }
}

func (p *hypervClusterProvider) Metadata(_ context.Context, _ provider.MetadataRequest, resp *provider.MetadataResponse) {
	resp.TypeName = "hyperv"
	resp.Version = p.version
}

// Schema mirrors the SDKv2 provider schema exactly (tf5muxserver requires the
// provider-level schemas to be identical). It is generated from the SDKv2
// schema so the two cannot drift.
func (p *hypervClusterProvider) Schema(_ context.Context, _ provider.SchemaRequest, resp *provider.SchemaResponse) {
	attrs := map[string]schema.Attribute{}
	for name, s := range sdkprovider.New(p.version, "")().Schema {
		attrs[name] = mirrorAttribute(name, s)
	}
	resp.Schema = schema.Schema{Attributes: attrs}
}

func mirrorAttribute(name string, s *sdkschema.Schema) schema.Attribute {
	switch s.Type {
	case sdkschema.TypeString:
		return schema.StringAttribute{DeprecationMessage: s.Deprecated, Optional: s.Optional, Required: s.Required, Sensitive: s.Sensitive, MarkdownDescription: s.Description}
	case sdkschema.TypeInt:
		return schema.Int64Attribute{DeprecationMessage: s.Deprecated, Optional: s.Optional, Required: s.Required, Sensitive: s.Sensitive, MarkdownDescription: s.Description}
	case sdkschema.TypeBool:
		return schema.BoolAttribute{DeprecationMessage: s.Deprecated, Optional: s.Optional, Required: s.Required, Sensitive: s.Sensitive, MarkdownDescription: s.Description}
	case sdkschema.TypeList:
		return schema.ListAttribute{ElementType: types.StringType, DeprecationMessage: s.Deprecated, Optional: s.Optional, Required: s.Required, Sensitive: s.Sensitive, MarkdownDescription: s.Description}
	case sdkschema.TypeMap:
		return schema.MapAttribute{ElementType: types.StringType, DeprecationMessage: s.Deprecated, Optional: s.Optional, Required: s.Required, Sensitive: s.Sensitive, MarkdownDescription: s.Description}
	}
	panic(fmt.Sprintf("fwprovider: unsupported SDKv2 provider attribute type for %q", name))
}

// newRunner builds the pinned WinRM transport. Construction opens no
// connection (Configure stays offline); a variable so tests can inject a
// runner that fails on any call.
var newRunner = func(cfg cluster.Config) clusterclient.NodeRunner { return cluster.NewWinRMRunner(cfg) }

func firstEnv(keys ...string) string {
	for _, k := range keys {
		if v := os.Getenv(k); v != "" {
			return v
		}
	}
	return ""
}

func (p *hypervClusterProvider) Configure(ctx context.Context, req provider.ConfigureRequest, resp *provider.ConfigureResponse) {
	var (
		user, password, host types.String
		port, timeoutSeconds types.Int64
		https, insecure      types.Bool
		nodesList            types.List
		pinsMap              types.Map
		rubrikCreds          types.String
		caPath               types.String
	)
	for _, g := range []struct {
		name string
		dst  any
	}{
		{"user", &user}, {"password", &password}, {"host", &host}, {"port", &port},
		{"https", &https}, {"insecure", &insecure}, {"nodes", &nodesList},
		{"tls_fingerprints", &pinsMap}, {"timeout_seconds", &timeoutSeconds},
		{"rubrik_credentials", &rubrikCreds}, {"cacert_path", &caPath},
	} {
		resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root(g.name), g.dst)...)
	}
	if resp.Diagnostics.HasError() {
		return
	}
	// Unknown values: defer configuration.
	if nodesList.IsUnknown() || host.IsUnknown() || user.IsUnknown() || password.IsUnknown() || pinsMap.IsUnknown() || rubrikCreds.IsUnknown() {
		resp.Diagnostics.AddError("Unknown provider configuration",
			"nodes, host, user, password, tls_fingerprints and rubrik_credentials must be known when the provider is configured.")
		return
	}

	var nodes []string
	if !nodesList.IsNull() {
		resp.Diagnostics.Append(nodesList.ElementsAs(ctx, &nodes, false)...)
	}
	pins := map[string]string{}
	if !pinsMap.IsNull() {
		resp.Diagnostics.Append(pinsMap.ElementsAs(ctx, &pins, false)...)
	}
	if resp.Diagnostics.HasError() {
		return
	}
	if len(nodes) == 0 {
		// Single seed node from the shared upstream `host` attribute.
		h := host.ValueString()
		if h == "" {
			h = os.Getenv("HYPERV_HOST")
		}
		if h == "" {
			resp.Diagnostics.AddError("Missing cluster nodes", "Set `nodes`, or `host` (or HYPERV_HOST) as the single seed node.")
			return
		}
		nodes = []string{h}
	}
	for _, n := range nodes {
		if !cluster.HostRE.MatchString(n) {
			resp.Diagnostics.AddError("Invalid node", fmt.Sprintf("%q must be a host name", n))
		}
	}
	if resp.Diagnostics.HasError() {
		return
	}
	if !https.IsNull() && !https.ValueBool() {
		resp.Diagnostics.AddError("Unsupported setting", "The cluster resources only support WinRM over HTTPS; `https = false` is not supported.")
		return
	}

	u := user.ValueString()
	if u == "" {
		u = firstEnv("HYPERV_USER", "TF_VAR_hyperv_user")
	}
	pw := password.ValueString()
	if pw == "" {
		pw = firstEnv("HYPERV_PASSWORD", "TF_VAR_hyperv_password")
	}
	if u == "" || pw == "" {
		resp.Diagnostics.AddError("Missing credentials",
			"Set user/password, or HYPERV_USER/HYPERV_PASSWORD (or TF_VAR_hyperv_user/TF_VAR_hyperv_password).")
		return
	}

	prt := 5986
	if !port.IsNull() {
		prt = int(port.ValueInt64())
	} else if v := os.Getenv("HYPERV_PORT"); v != "" {
		var n int
		if _, err := fmt.Sscanf(v, "%d", &n); err == nil && n > 0 {
			prt = n
		}
	}
	timeout := 120 * time.Second
	if !timeoutSeconds.IsNull() && timeoutSeconds.ValueInt64() > 0 {
		timeout = time.Duration(timeoutSeconds.ValueInt64()) * time.Second
	}
	ins := insecure.ValueBool()
	if insecure.IsNull() {
		ins = os.Getenv("HYPERV_INSECURE") == "true"
	}
	pins, ca, err := clusterclient.ResolveTrust(pins, caPath.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Invalid TLS trust configuration", err.Error())
		return
	}

	// One lazy client per effective configuration, shared with the SDKv2 half
	// of the muxed provider: discovery, the VM inventory and dead-node memory
	// run once per plugin process and no host is contacted here.
	c := clusterclient.Shared(clusterclient.ConnConfig{
		Seeds: nodes, User: u, Password: pw, Port: prt,
		Insecure: ins, Fingerprints: pins, CACertPEM: ca, Timeout: timeout,
	}, newRunner)
	tflog.Debug(ctx, "configured hyperv cluster provider", map[string]any{"nodes": nodes, "port": prt, "insecure": ins, "pins": len(pins), "ca": len(ca) > 0})
	resp.ResourceData = c
	resp.DataSourceData = &dataSourceData{Cluster: c, RubrikCredentials: rubrikCreds.ValueString()}
}

func (p *hypervClusterProvider) Resources(context.Context) []func() resource.Resource {
	return []func() resource.Resource{NewVMRoleResource, NewOwnerNodesResource, NewAffinityRuleResource}
}

func (p *hypervClusterProvider) DataSources(context.Context) []func() datasource.DataSource {
	return []func() datasource.DataSource{NewVMsDataSource, NewAffinityRulesDataSource, NewClusterGroupsDataSource, NewRubrikVMDataSource}
}
