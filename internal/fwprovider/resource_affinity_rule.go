package fwprovider

import (
	"context"
	"errors"

	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/booldefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringdefault"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/rcobb2/hyperv-cluster-provider/cluster"
	"github.com/rcobb2/hyperv-cluster-provider/clusterclient"
)

var (
	_ resource.Resource                = (*affinityRuleResource)(nil)
	_ resource.ResourceWithConfigure   = (*affinityRuleResource)(nil)
	_ resource.ResourceWithImportState = (*affinityRuleResource)(nil)
)

func NewAffinityRuleResource() resource.Resource { return &affinityRuleResource{} }

type affinityRuleResource struct{ c *clusterclient.ClusterClient }

type affinityRuleModel struct {
	ID               types.String `tfsdk:"id"`
	Name             types.String `tfsdk:"name"`
	RuleType         types.String `tfsdk:"rule_type"`
	SoftAntiAffinity types.Bool   `tfsdk:"soft_anti_affinity"`
	Enabled          types.Bool   `tfsdk:"enabled"`
	Groups           types.Set    `tfsdk:"groups"`
}

func (r *affinityRuleResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_affinity_rule"
}

func (r *affinityRuleResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "A failover-cluster affinity / anti-affinity rule. An existing rule with the same name is never silently adopted; use terraform import.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{Computed: true, Description: "Rule name.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
			"name": schema.StringAttribute{Required: true, Description: "Rule name (spaces allowed).",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
				Validators:    []validator.String{stringvalidator.RegexMatches(cluster.RuleNameRE, "must match "+cluster.RuleNameRE.String())}},
			"rule_type": schema.StringAttribute{Optional: true, Computed: true, Default: stringdefault.StaticString("DifferentNode"),
				Description:   "DifferentNode (default), SameNode, DifferentFaultDomain or SameFaultDomain.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
				Validators:    []validator.String{stringvalidator.OneOf(cluster.AffinityRuleTypes...)}},
			"soft_anti_affinity": schema.BoolAttribute{Optional: true, Computed: true, Default: booldefault.StaticBool(true),
				Description: "Soft (best effort) rather than hard enforcement. Default true."},
			"enabled": schema.BoolAttribute{Optional: true, Computed: true, Default: booldefault.StaticBool(true),
				Description: "Whether the rule is enabled. Default true."},
			"groups": schema.SetAttribute{Required: true, ElementType: types.StringType,
				Description: "Cluster group (VM role) names in the rule.",
				Validators: []validator.Set{
					setvalidator.SizeAtLeast(1),
					setvalidator.ValueStringsAre(stringvalidator.RegexMatches(cluster.NameRE, "must match "+cluster.NameRE.String())),
				}},
		},
	}
}

func (r *affinityRuleResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.c = configureCluster(req, &resp.Diagnostics)
}

func (r *affinityRuleResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	defer surfaceWarnings(r.c, &resp.Diagnostics)
	var plan affinityRuleModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var groups []string
	resp.Diagnostics.Append(plan.Groups.ElementsAs(ctx, &groups, false)...)
	if resp.Diagnostics.HasError() {
		return
	}
	name := plan.Name.ValueString()
	err := r.c.CreateAffinity(ctx, name, plan.RuleType.ValueString(), groups, plan.Enabled.ValueBool(), plan.SoftAntiAffinity.ValueBool())
	if err != nil {
		var ex *cluster.ErrAffinityExists
		if errors.As(err, &ex) {
			resp.Diagnostics.AddError("Affinity rule already exists", ex.Error())
		} else {
			resp.Diagnostics.AddError("Failed to create affinity rule "+name, err.Error())
		}
		return
	}
	plan.ID = types.StringValue(name)
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

func (r *affinityRuleResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	defer surfaceWarnings(r.c, &resp.Diagnostics)
	var st affinityRuleModel
	resp.Diagnostics.Append(req.State.Get(ctx, &st)...)
	if resp.Diagnostics.HasError() {
		return
	}
	a, err := r.c.ReadAffinity(ctx, st.Name.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Failed to read affinity rule", err.Error())
		return
	}
	if a == nil {
		resp.State.RemoveResource(ctx)
		return
	}
	st.ID = st.Name
	st.RuleType = types.StringValue(a.RuleType)
	st.Enabled = types.BoolValue(a.Enabled)
	st.SoftAntiAffinity = types.BoolValue(a.Soft)
	st.Groups = stringSetFrom(ctx, a.Groups, &resp.Diagnostics)
	resp.Diagnostics.Append(resp.State.Set(ctx, st)...)
}

func (r *affinityRuleResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	defer surfaceWarnings(r.c, &resp.Diagnostics)
	var plan, st affinityRuleModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &st)...)
	if resp.Diagnostics.HasError() {
		return
	}
	var want, cur []string
	resp.Diagnostics.Append(plan.Groups.ElementsAs(ctx, &want, false)...)
	resp.Diagnostics.Append(st.Groups.ElementsAs(ctx, &cur, false)...)
	if resp.Diagnostics.HasError() {
		return
	}
	add, remove := cluster.DiffGroups(cur, want)
	u := cluster.AffinityUpdate{
		Add: add, Remove: remove,
		SetFlags: !plan.Enabled.Equal(st.Enabled) || !plan.SoftAntiAffinity.Equal(st.SoftAntiAffinity),
		Enabled:  plan.Enabled.ValueBool(), Soft: plan.SoftAntiAffinity.ValueBool(),
	}
	if err := r.c.UpdateAffinity(ctx, plan.Name.ValueString(), u); err != nil {
		resp.Diagnostics.AddError("Failed to update affinity rule "+plan.Name.ValueString(), err.Error())
		return
	}
	plan.ID = plan.Name
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

func (r *affinityRuleResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	defer surfaceWarnings(r.c, &resp.Diagnostics)
	var st affinityRuleModel
	resp.Diagnostics.Append(req.State.Get(ctx, &st)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.c.RemoveAffinity(ctx, st.Name.ValueString()); err != nil {
		resp.Diagnostics.AddError("Failed to remove affinity rule", err.Error())
	}
}

func (r *affinityRuleResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if err := cluster.ValidateRuleName(req.ID); err != nil {
		resp.Diagnostics.AddError("Invalid import ID", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("name"), req.ID)...)
}
