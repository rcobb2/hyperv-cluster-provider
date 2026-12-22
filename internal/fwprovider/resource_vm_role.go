package fwprovider

import (
	"context"
	"strings"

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
	_ resource.Resource                = (*vmRoleResource)(nil)
	_ resource.ResourceWithConfigure   = (*vmRoleResource)(nil)
	_ resource.ResourceWithImportState = (*vmRoleResource)(nil)
)

func NewVMRoleResource() resource.Resource { return &vmRoleResource{} }

type vmRoleResource struct{ c *clusterclient.ClusterClient }

type vmRoleModel struct {
	ID        types.String `tfsdk:"id"`
	VMName    types.String `tfsdk:"vm_name"`
	VMID      types.String `tfsdk:"vm_id"`
	OwnerNode types.String `tfsdk:"owner_node"`
}

func (r *vmRoleResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_vm_role"
}

func (r *vmRoleResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "A VM's failover-cluster role (cluster group). Deleting it removes only the role, never the VM.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{Computed: true, Description: "Cluster group name (= vm_name).",
				PlanModifiers: []planmodifier.String{stringplanmodifier.UseStateForUnknown()}},
			"vm_name": schema.StringAttribute{Required: true, Description: "VM name; also the cluster group name.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
				Validators:    []validator.String{stringvalidator.RegexMatches(cluster.NameRE, "must match "+cluster.NameRE.String())}},
			"vm_id": schema.StringAttribute{Required: true, Description: "Hyper-V VM GUID. A role whose VM resource has a different VmId is stale and is replaced.",
				PlanModifiers: []planmodifier.String{stringplanmodifier.RequiresReplace()},
				Validators:    []validator.String{stringvalidator.RegexMatches(cluster.GUIDRE, "must be a GUID")}},
			"owner_node": schema.StringAttribute{Computed: true, Description: "Current owner node (uppercase short name)."},
		},
	}
}

func (r *vmRoleResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	r.c = configureCluster(req, &resp.Diagnostics)
}

func (r *vmRoleResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	defer surfaceWarnings(r.c, &resp.Diagnostics)
	var plan vmRoleModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}
	name, id := plan.VMName.ValueString(), plan.VMID.ValueString()
	if _, err := r.c.EnsureVMRole(ctx, name, id); err != nil {
		resp.Diagnostics.AddError("Failed to ensure cluster role for "+name, err.Error())
		return
	}
	role, err := r.c.ReadVMRole(ctx, name)
	if err != nil {
		resp.Diagnostics.AddError("Failed to read cluster role "+name, err.Error())
		return
	}
	if role == nil {
		resp.Diagnostics.AddError("Cluster role missing after create", "Group "+name+" was not found after creation.")
		return
	}
	plan.ID = types.StringValue(name)
	plan.OwnerNode = types.StringValue(role.OwnerNode)
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

func (r *vmRoleResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	defer surfaceWarnings(r.c, &resp.Diagnostics)
	var st vmRoleModel
	resp.Diagnostics.Append(req.State.Get(ctx, &st)...)
	if resp.Diagnostics.HasError() {
		return
	}
	role, err := r.c.ReadVMRole(ctx, st.VMName.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Failed to read cluster role", err.Error())
		return
	}
	if role == nil {
		resp.State.RemoveResource(ctx)
		return
	}
	if !st.VMID.IsNull() && !strings.EqualFold(role.VMID, st.VMID.ValueString()) {
		// Stale role for a different VM: drop from state so it is recreated.
		resp.State.RemoveResource(ctx)
		return
	}
	if st.VMID.IsNull() {
		st.VMID = types.StringValue(strings.ToLower(role.VMID))
	}
	st.ID = types.StringValue(st.VMName.ValueString())
	st.OwnerNode = types.StringValue(role.OwnerNode)
	resp.Diagnostics.Append(resp.State.Set(ctx, st)...)
}

// Update is never reached with changes (every configurable attribute forces
// replacement); it just persists the plan.
func (r *vmRoleResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	defer surfaceWarnings(r.c, &resp.Diagnostics)
	var plan vmRoleModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(resp.State.Set(ctx, plan)...)
}

func (r *vmRoleResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	defer surfaceWarnings(r.c, &resp.Diagnostics)
	var st vmRoleModel
	resp.Diagnostics.Append(req.State.Get(ctx, &st)...)
	if resp.Diagnostics.HasError() {
		return
	}
	if err := r.c.RemoveVMRole(ctx, st.VMName.ValueString(), st.VMID.ValueString()); err != nil {
		resp.Diagnostics.AddError("Failed to remove cluster role", err.Error())
	}
}

func (r *vmRoleResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	if err := cluster.ValidateName(req.ID); err != nil {
		resp.Diagnostics.AddError("Invalid import ID", err.Error())
		return
	}
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), req.ID)...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("vm_name"), req.ID)...)
}
