package fwprovider

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/datasource"
	"github.com/hashicorp/terraform-plugin-framework/datasource/schema"
	"github.com/hashicorp/terraform-plugin-framework/types"

	"github.com/rcobb2/hyperv-cluster-provider/rubrik"
)

var (
	_ datasource.DataSource              = (*rubrikVMDataSource)(nil)
	_ datasource.DataSourceWithConfigure = (*rubrikVMDataSource)(nil)
)

// Test seams: the environment, the credential file reader and the poll sleeper.
var (
	rubrikGetenv   = os.Getenv
	rubrikReadFile = os.ReadFile
	rubrikSleep    func(context.Context, time.Duration) // nil = real sleep
)

const defaultRubrikTimeout = 10 * time.Minute

// hyperv_rubrik_vm: the RSC object a Hyper-V VM is known by, for Rubrik's own
// provider to assign an SLA to. Facts only; the SLA choice belongs in the
// consumer. Works without cluster mode (the provider still needs its normal
// configuration).

func NewRubrikVMDataSource() datasource.DataSource { return &rubrikVMDataSource{} }

type rubrikVMDataSource struct{ rubrikCredentials string }

type rubrikVMModel struct {
	Name                   types.String `tfsdk:"name"`
	Host                   types.String `tfsdk:"host"`
	RefreshIfMissing       types.Bool   `tfsdk:"refresh_if_missing"`
	Timeout                types.String `tfsdk:"timeout"`
	ID                     types.String `tfsdk:"id"`
	RSCName                types.String `tfsdk:"rsc_name"`
	EffectiveSLADomainID   types.String `tfsdk:"effective_sla_domain_id"`
	EffectiveSLADomainName types.String `tfsdk:"effective_sla_domain_name"`
	SLAAssignment          types.String `tfsdk:"sla_assignment"`
}

func (d *rubrikVMDataSource) Metadata(_ context.Context, req datasource.MetadataRequest, resp *datasource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_rubrik_vm"
}

func (d *rubrikVMDataSource) Schema(_ context.Context, _ datasource.SchemaRequest, resp *datasource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "A Hyper-V VM's Rubrik Security Cloud object (its ID, for Polaris' polaris_sla_domain_assignment), optionally rescanning the VM's host first when RSC has not discovered it yet.",
		Attributes: map[string]schema.Attribute{
			"name":               schema.StringAttribute{Required: true, Description: "The Hyper-V VM name (matched case-insensitively and exactly)."},
			"host":               schema.StringAttribute{Optional: true, Description: "The VM's current node (short name or FQDN), e.g. hyperv_machine_instance.host. The Hyper-V server RSC rescans when the VM is not yet visible."},
			"refresh_if_missing": schema.BoolAttribute{Optional: true, Description: "Rescan `host` in RSC and wait when the VM is not found. Defaults to true."},
			"timeout":            schema.StringAttribute{Optional: true, Description: "How long to wait for the VM to appear after the rescan, as a duration string. Defaults to \"10m\"."},
			"id":                 schema.StringAttribute{Computed: true, Description: "The RSC object ID (UUID) of the VM."},
			"rsc_name":           schema.StringAttribute{Computed: true, Description: "The VM's name as RSC reports it."},
			"effective_sla_domain_id": schema.StringAttribute{Computed: true,
				Description: "ID of the SLA domain currently effective for the VM (empty when none)."},
			"effective_sla_domain_name": schema.StringAttribute{Computed: true,
				Description: "Name of the SLA domain currently effective for the VM (empty when none)."},
			"sla_assignment": schema.StringAttribute{Computed: true,
				Description: "How the effective SLA reaches the VM, as RSC reports it (Direct, Derived, Unassigned)."},
		},
	}
}

func (d *rubrikVMDataSource) Configure(_ context.Context, req datasource.ConfigureRequest, _ *datasource.ConfigureResponse) {
	// Offline: credentials are resolved at read time, only when used.
	if pd, ok := req.ProviderData.(*dataSourceData); ok {
		d.rubrikCredentials = pd.RubrikCredentials
	}
}

func (d *rubrikVMDataSource) Read(ctx context.Context, req datasource.ReadRequest, resp *datasource.ReadResponse) {
	var m rubrikVMModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &m)...)
	if resp.Diagnostics.HasError() {
		return
	}
	refresh := m.RefreshIfMissing.IsNull() || m.RefreshIfMissing.ValueBool()
	timeout := defaultRubrikTimeout
	if !m.Timeout.IsNull() {
		t, err := time.ParseDuration(m.Timeout.ValueString())
		if err != nil || t <= 0 {
			resp.Diagnostics.AddError("Invalid timeout", "timeout must be a positive duration such as \"10m\".")
			return
		}
		timeout = t
	}
	sa, err := rubrik.Resolve(d.rubrikCredentials, rubrikGetenv, rubrikReadFile)
	if err != nil {
		resp.Diagnostics.AddError("Rubrik credentials", err.Error())
		return
	}
	c, err := rubrik.Shared(sa)
	if err != nil {
		resp.Diagnostics.AddError("Rubrik credentials", err.Error())
		return
	}
	var warnings []string
	finder := &rubrik.Finder{C: c, Sleep: rubrikSleep, Warn: func(format string, args ...any) {
		warnings = append(warnings, fmt.Sprintf(format, args...))
	}}
	vm, err := finder.Find(ctx, m.Name.ValueString(), m.Host.ValueString(), refresh, timeout)
	for _, w := range warnings {
		resp.Diagnostics.AddWarning("Rubrik host rescan failed", w)
	}
	if err != nil {
		resp.Diagnostics.AddError("Rubrik VM lookup failed", err.Error())
		return
	}
	m.ID, m.RSCName = types.StringValue(vm.ID), types.StringValue(vm.Name)
	m.EffectiveSLADomainID, m.EffectiveSLADomainName = types.StringValue(vm.SLAID), types.StringValue(vm.SLAName)
	m.SLAAssignment = types.StringValue(vm.SLAAssignment)
	resp.Diagnostics.Append(resp.State.Set(ctx, &m)...)
}
