package fwprovider

import (
	"context"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework-validators/listvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/rcobb2/hyperv-cluster-provider/cluster"
	"github.com/rcobb2/hyperv-cluster-provider/clusterclient"
)

var (
	_ resource.Resource                = (*ownerNodesResource)(nil)
	_ resource.ResourceWithConfigure   = (*ownerNodesResource)(nil)
	_ resource.ResourceWithImportState = (*ownerNodesResource)(nil)
)

func NewOwnerNodesResource() resource.Resource { return &ownerNodesResource{} }

type ownerNodesResource struct{ c *clusterclient.ClusterClient }

type ownerNodesModel struct {
	ID     types.String `tfsdk:"id"`
	Group  types.String `tfsdk:"group"`
	Owners types.List   `tfsdk:"owners"`
}

func (r *ownerNodesResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_owner_nodes"
}

func (r *ownerNodesResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Preferred owner nodes of a cluster group. Only preferred owners are managed; possible owners and AutoFailback are never touched. Destroy resets the preference list.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{Computed: true, Description: "Group name.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
			"group": schema.StringAttribute{Required: true, Description: "Cluster group (VM role) name.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
				Validators:    []validator.String{stringvalidator.RegexMatches(cluster.NameRE, "must match "+cluster.NameRE.String())}},
			"owners": schema.ListAttribute{Required: true, ElementType: types.StringType,
				Description: "Ordered preferred owner node short names. Compared case-insensitively; the cluster reports them uppercase.",
				Validators: []validator.List{
					listvalidator.SizeAtLeast(1),
					listvalidator.ValueStringsAre(stringvalidator.RegexMatches(cluster.NodeNameRE, "must match "+cluster.NodeNameRE.String())),
				}},
		},
	}
}

func (r *ownerNodesResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.c = configureCluster(req, &resp.Diagnostics)
}

func (r *ownerNodesResource) apply(ctx context.Context, plan *ownerNodesModel, diags interface {
	AddError(string, string)
}) bool {
	var owners []string
	if d := plan.Owners.ElementsAs(ctx, &owners, false); d.HasError() {
		diags.AddError("Invalid owners", "could not read owners list")
		return false
	}
	if _, err := r.c.SetGroupOwners(ctx, plan.Group.ValueString(), owners); err != nil {
		diags.AddError("Failed to set preferred owners for "+plan.Group.ValueString(), err.Error())
		return false
	}
	plan.ID = plan.Group
	return true
}

func (r *ownerNodesResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	defer surfaceWarnings(r.c, &resp.Diagnostics)
	var plan ownerNodesModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() || !r.apply(ctx, &plan, &resp.Diagnostics) {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

func (r *ownerNodesResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	defer surfaceWarnings(r.c, &resp.Diagnostics)
	var plan ownerNodesModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() || !r.apply(ctx, &plan, &resp.Diagnostics) {
		return
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

func (r *ownerNodesResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	defer surfaceWarnings(r.c, &resp.Diagnostics)
	var st ownerNodesModel
	resp.Diagnostics.Append(req.State.Get(ctx, &st)...)
	if resp.Diagnostics.HasError() {
		return
	}
	owners, exists, err := r.c.ReadGroupOwners(ctx, st.Group.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Failed to read preferred owners", err.Error())
		return
	}
	if !exists {
		resp.State.RemoveResource(ctx)
		return
	}
	// Keep the user's casing when it matches the cluster case-insensitively,
	// so config like "hv-node02" does not show perpetual drift.
	var prior []string
	if !st.Owners.IsNull() {
		st.Owners.ElementsAs(ctx, &prior, false)
	}
	if prior != nil && cluster.OwnersEqualFold(prior, owners) {
		owners = prior
	} else {
		for i := range owners {
			owners[i] = strings.ToUpper(owners[i])
		}
	}
	st.Owners = stringListFrom(ctx, owners, &resp.Diagnostics)
	st.ID = st.Group
	resp.Diagnostics.Append(resp.State.Set(ctx, st)...)
}

func (r *ownerNodesResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	defer surfaceWarnings(r.c, &resp.Diagnostics)
	var st ownerNodesModel
	resp.Diagnostics.Append(req.State.Get(ctx, &st)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.c.ResetGroupOwners(ctx, st.Group.ValueString()); err != nil {
		resp.Diagnostics.AddError("Failed to reset preferred owners for "+st.Group.ValueString(), err.Error())
	}
}

func (r *ownerNodesResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if err := cluster.ValidateName(req.ID); err != nil {
		resp.Diagnostics.AddError("Invalid import ID", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("group"), req.ID)...)
}
