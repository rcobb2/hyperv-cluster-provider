package fwprovider

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/rcobb2/hyperv-cluster-provider/clusterclient"
)

// Framework data sources returning maps keyed by name (the SDKv2 data sources
// can only return lists). Cluster mode only; facts only.

var (
	_ datasource.DataSource              = (*vmsDataSource)(nil)
	_ datasource.DataSourceWithConfigure = (*vmsDataSource)(nil)
	_ datasource.DataSource              = (*affinityRulesDataSource)(nil)
	_ datasource.DataSourceWithConfigure = (*affinityRulesDataSource)(nil)
	_ datasource.DataSource              = (*clusterGroupsDataSource)(nil)
	_ datasource.DataSourceWithConfigure = (*clusterGroupsDataSource)(nil)
)

// The framework schema is served over protocol 5 (tf5muxserver), which has no
// nested attributes: a map of objects is a plain attribute with an object
// element type. Field docs live on docs/data-sources/*.md.
var (
	strT, i64T, boolT = types.StringType, types.Int64Type, types.BoolType
	strListT          = types.ListType{ElemType: types.StringType}

	vmNICObjectType = types.ObjectType{AttrTypes: map[string]attr.Type{
		"name": strT, "switch_name": strT, "mac_address": strT, "dynamic_mac_address": boolT, "vlan_id": i64T,
	}}
	vmObjectType = types.ObjectType{AttrTypes: map[string]attr.Type{
		"id": strT, "host": strT, "state": strT, "generation": i64T, "processor_count": i64T,
		"memory_startup_bytes": i64T, "dynamic_memory": boolT, "notes": strT, "clustered": boolT,
		"network_adaptors": types.ListType{ElemType: vmNICObjectType}, "hard_disk_paths": strListT,
	}}
	affinityRuleObjectType = types.ObjectType{AttrTypes: map[string]attr.Type{
		"rule_type": strT, "enabled": boolT, "soft_anti_affinity": boolT, "groups": strListT,
	}}
	clusterGroupObjectType = types.ObjectType{AttrTypes: map[string]attr.Type{
		"group_type": strT, "owner_node": strT, "state": strT, "priority": i64T, "preferred_owners": strListT,
	}}
)

func addClusterOnly(c *clusterclient.ClusterClient, what string, resp *datasource.ReadResponse) bool {
	if c == nil {
		resp.Diagnostics.AddError(what+" is only available in cluster mode",
			"Set the provider's `nodes`.")
		return false
	}
	return true
}

func configureDS(req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) *clusterclient.ClusterClient {
	return clusterFromProviderData(req.ProviderData, &resp.Diagnostics)
}

// ---- hyperv_vms ---------------------------------------------------------------

func NewVMsDataSource() datasource.DataSource { return &vmsDataSource{} }

type vmsDataSource struct{ c *clusterclient.ClusterClient }

type vmNICModel struct {
	Name       types.String `tfsdk:"name"`
	SwitchName types.String `tfsdk:"switch_name"`
	MAC        types.String `tfsdk:"mac_address"`
	DynamicMAC types.Bool   `tfsdk:"dynamic_mac_address"`
	VlanID     types.Int64  `tfsdk:"vlan_id"`
}

type vmModel struct {
	ID                 types.String `tfsdk:"id"`
	Host               types.String `tfsdk:"host"`
	State              types.String `tfsdk:"state"`
	Generation         types.Int64  `tfsdk:"generation"`
	ProcessorCount     types.Int64  `tfsdk:"processor_count"`
	MemoryStartupBytes types.Int64  `tfsdk:"memory_startup_bytes"`
	DynamicMemory      types.Bool   `tfsdk:"dynamic_memory"`
	Notes              types.String `tfsdk:"notes"`
	Clustered          types.Bool   `tfsdk:"clustered"`
	NetworkAdaptors    []vmNICModel `tfsdk:"network_adaptors"`
	HardDiskPaths      []string     `tfsdk:"hard_disk_paths"`
}

type vmsModel struct {
	NameRegex        types.String       `tfsdk:"name_regex"`
	VMs              map[string]vmModel `tfsdk:"vms"`
	UnreachableNodes []string           `tfsdk:"unreachable_nodes"`
}

func (d *vmsDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_vms"
}

func (d *vmsDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Every VM on every Up cluster member, keyed by VM name (cluster mode only). Facts only; what a VM is for belongs in the consumer.",
		Attributes: map[string]schema.Attribute{
			"name_regex": schema.StringAttribute{Optional: true, Description: "Go regular expression; only VMs whose name matches (unanchored) are returned."},
			"vms": schema.MapAttribute{
				Computed:    true,
				ElementType: vmObjectType,
				Description: "VMs keyed by name: id, host (upper-case short node name), state, generation, processor_count, memory_startup_bytes, dynamic_memory, notes, clustered, network_adaptors (name, switch_name, mac_address, dynamic_mac_address, vlan_id) and hard_disk_paths.",
			},
			"unreachable_nodes": schema.ListAttribute{
				Computed:    true,
				ElementType: types.StringType,
				Description: "Up members that could not be queried (upper-case short names, sorted); `vms` may be incomplete when not empty.",
			},
		},
	}
}

func (d *vmsDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.c = configureDS(req, resp)
}

func (d *vmsDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	defer surfaceWarnings(d.c, &resp.Diagnostics)
	var cfg vmsModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() || !addClusterOnly(d.c, "data.hyperv_vms", resp) {
		return
	}
	var re *regexp.Regexp
	if !cfg.NameRegex.IsNull() && !cfg.NameRegex.IsUnknown() {
		var err error
		if re, err = regexp.Compile(cfg.NameRegex.ValueString()); err != nil {
			resp.Diagnostics.AddAttributeError(path.Root("name_regex"), "Invalid name_regex", err.Error())
			return
		}
	}
	rep, err := d.c.VMs(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Failed to list VMs", err.Error())
		return
	}
	if len(rep.Unreachable) > 0 {
		resp.Diagnostics.AddWarning(
			fmt.Sprintf("hyperv_vms: could not query Up node(s) %s; vms may be incomplete", strings.Join(rep.Unreachable, ", ")), "")
	}
	cfg.VMs = map[string]vmModel{}
	for _, v := range rep.VMs {
		if re != nil && !re.MatchString(v.Name) {
			continue
		}
		m := vmModel{
			ID: types.StringValue(v.ID), Host: types.StringValue(v.Host), State: types.StringValue(v.State),
			Generation: types.Int64Value(v.Generation), ProcessorCount: types.Int64Value(v.ProcessorCount),
			MemoryStartupBytes: types.Int64Value(v.MemoryStartupBytes), DynamicMemory: types.BoolValue(v.DynamicMemory),
			Notes: types.StringValue(v.Notes), Clustered: types.BoolValue(v.Clustered),
			NetworkAdaptors: []vmNICModel{}, HardDiskPaths: v.HardDiskPaths,
		}
		for _, n := range v.NICs {
			m.NetworkAdaptors = append(m.NetworkAdaptors, vmNICModel{
				Name: types.StringValue(n.Name), SwitchName: types.StringValue(n.SwitchName), MAC: types.StringValue(n.MAC),
				DynamicMAC: types.BoolValue(n.DynamicMAC), VlanID: types.Int64Value(n.VlanID),
			})
		}
		cfg.VMs[v.Name] = m
	}
	cfg.UnreachableNodes = append([]string{}, rep.Unreachable...)
	resp.Diagnostics.Append(resp.State.Set(ctx, &cfg)...)
}

// ---- hyperv_affinity_rules -----------------------------------------------------

func NewAffinityRulesDataSource() datasource.DataSource { return &affinityRulesDataSource{} }

type affinityRulesDataSource struct{ c *clusterclient.ClusterClient }

type affinityRuleRowModel struct {
	RuleType         types.String `tfsdk:"rule_type"`
	Enabled          types.Bool   `tfsdk:"enabled"`
	SoftAntiAffinity types.Bool   `tfsdk:"soft_anti_affinity"`
	Groups           []string     `tfsdk:"groups"`
}

type affinityRulesModel struct {
	Rules map[string]affinityRuleRowModel `tfsdk:"rules"`
}

func (d *affinityRulesDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_affinity_rules"
}

func (d *affinityRulesDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Every cluster affinity rule, keyed by rule name (cluster mode only).",
		Attributes: map[string]schema.Attribute{
			"rules": schema.MapAttribute{
				Computed:    true,
				ElementType: affinityRuleObjectType,
				Description: "Rules keyed by name: rule_type, enabled, soft_anti_affinity and groups (cluster group names, sorted).",
			},
		},
	}
}

func (d *affinityRulesDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.c = configureDS(req, resp)
}

func (d *affinityRulesDataSource) Read(ctx context.Context, _ datasource.ReadRequest, resp *datasource.ReadResponse) {
	defer surfaceWarnings(d.c, &resp.Diagnostics)
	if !addClusterOnly(d.c, "data.hyperv_affinity_rules", resp) {
		return
	}
	rules, err := d.c.AffinityRules(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Failed to list affinity rules", err.Error())
		return
	}
	out := affinityRulesModel{Rules: map[string]affinityRuleRowModel{}}
	for _, r := range rules {
		out.Rules[r.Name] = affinityRuleRowModel{
			RuleType: types.StringValue(r.RuleType), Enabled: types.BoolValue(r.Enabled),
			SoftAntiAffinity: types.BoolValue(r.SoftAntiAffinity), Groups: append([]string{}, r.Groups...),
		}
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &out)...)
}

// ---- hyperv_cluster_groups -----------------------------------------------------

func NewClusterGroupsDataSource() datasource.DataSource { return &clusterGroupsDataSource{} }

type clusterGroupsDataSource struct{ c *clusterclient.ClusterClient }

type clusterGroupModel struct {
	GroupType       types.String `tfsdk:"group_type"`
	OwnerNode       types.String `tfsdk:"owner_node"`
	State           types.String `tfsdk:"state"`
	Priority        types.Int64  `tfsdk:"priority"`
	PreferredOwners []string     `tfsdk:"preferred_owners"`
}

type clusterGroupsModel struct {
	GroupType types.String                 `tfsdk:"group_type"`
	Groups    map[string]clusterGroupModel `tfsdk:"groups"`
}

func (d *clusterGroupsDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_cluster_groups"
}

func (d *clusterGroupsDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Cluster groups (roles), keyed by group name, with their preferred owners (cluster mode only).",
		Attributes: map[string]schema.Attribute{
			"group_type": schema.StringAttribute{Optional: true, Description: "Only groups of this type (case-insensitive), e.g. `VirtualMachine`."},
			"groups": schema.MapAttribute{
				Computed:    true,
				ElementType: clusterGroupObjectType,
				Description: "Groups keyed by name: group_type, owner_node (upper-case short name), state, priority (3000 High, 2000 Medium, 1000 Low, 0 NoAutoStart) and preferred_owners (upper case, cluster order).",
			},
		},
	}
}

func (d *clusterGroupsDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, resp *datasource.ConfigureResponse) {
	d.c = configureDS(req, resp)
}

func (d *clusterGroupsDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	defer surfaceWarnings(d.c, &resp.Diagnostics)
	var cfg clusterGroupsModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &cfg)...)
	if resp.Diagnostics.HasError() || !addClusterOnly(d.c, "data.hyperv_cluster_groups", resp) {
		return
	}
	groups, err := d.c.ClusterGroups(ctx)
	if err != nil {
		resp.Diagnostics.AddError("Failed to list cluster groups", err.Error())
		return
	}
	cfg.Groups = map[string]clusterGroupModel{}
	for _, g := range groups {
		if !cfg.GroupType.IsNull() && !cfg.GroupType.IsUnknown() && !strings.EqualFold(g.GroupType, cfg.GroupType.ValueString()) {
			continue
		}
		cfg.Groups[g.Name] = clusterGroupModel{
			GroupType: types.StringValue(g.GroupType), OwnerNode: types.StringValue(g.OwnerNode),
			State: types.StringValue(g.State), Priority: types.Int64Value(g.Priority),
			PreferredOwners: append([]string{}, g.PreferredOwners...),
		}
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &cfg)...)
}
