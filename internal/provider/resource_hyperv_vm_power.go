package provider

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/hashicorp/go-cty/cty"
	"github.com/hashicorp/terraform-plugin-sdk/v2/diag"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"

	"github.com/rcobb2/hyperv-cluster-provider/cluster"
	"github.com/rcobb2/hyperv-cluster-provider/clusterclient"
)

const (
	vmPowerTimeout          = 30 * time.Minute
	defaultShutdownTimeoutS = 300
)

func errClusterOnly(what string) diag.Diagnostics {
	return diag.Errorf("%s is only available in cluster mode (set the provider's `nodes`)", what)
}

func resourceHyperVVmPower() *schema.Resource {
	return &schema.Resource{
		Description: "Power state of an existing VM (cluster mode only). Use it with a `hyperv_machine_instance` that leaves `state` unset (created Off) so that power-on can wait for other resources, for example a DHCP reservation. Destroying this resource does not change the VM's power state.",
		Timeouts: &schema.ResourceTimeout{
			Create: schema.DefaultTimeout(vmPowerTimeout),
			Read:   schema.DefaultTimeout(ReadMachineInstanceTimeout),
			Update: schema.DefaultTimeout(vmPowerTimeout),
		},
		CreateContext: resourceHyperVVmPowerCreate,
		ReadContext:   resourceHyperVVmPowerRead,
		UpdateContext: resourceHyperVVmPowerUpdate,
		DeleteContext: resourceHyperVVmPowerDelete,
		Schema: map[string]*schema.Schema{
			"vm_name": {
				Type:             schema.TypeString,
				Required:         true,
				ForceNew:         true,
				ValidateDiagFunc: vmNameValidator,
				Description:      "Name of the VM.",
			},
			"state": {
				Type:             schema.TypeString,
				Required:         true,
				ValidateDiagFunc: StringKeyInMap(map[string]int{"running": 0, "off": 0}, true),
				Description:      "Desired power state: `Running` (Start-VM) or `Off` (graceful guest shutdown, then Stop-VM -TurnOff after `shutdown_timeout_seconds`).",
			},
			"shutdown_timeout_seconds": {
				Type:        schema.TypeInt,
				Optional:    true,
				Default:     defaultShutdownTimeoutS,
				Description: "How long to wait for the guest to shut down before the VM is turned off. Default 300. Keep the provider's `timeout_seconds` comfortably above this.",
			},
		},
	}
}

func vmNameValidator(i interface{}, path cty.Path) diag.Diagnostics {
	s, _ := i.(string)
	if err := cluster.ValidateName(s); err != nil {
		return diag.Diagnostics{{Severity: diag.Error, Summary: err.Error(), AttributePath: path}}
	}
	return nil
}

func normState(s string) string {
	if strings.EqualFold(s, "running") {
		return "Running"
	}
	if strings.EqualFold(s, "off") {
		return "Off"
	}
	return s
}

func applyPower(ctx context.Context, d *schema.ResourceData, ext clusterclient.Ext) error {
	name := d.Get("vm_name").(string)
	if err := cluster.ValidateName(name); err != nil {
		return err
	}
	cur, found, err := ext.PowerState(ctx, name)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("VM %q not found on any cluster node", name)
	}
	switch want := normState(d.Get("state").(string)); want {
	case "Running":
		if cur != "Running" {
			return ext.StartVM(ctx, name)
		}
	case "Off":
		if cur != "Off" {
			return ext.StopVM(ctx, name, d.Get("shutdown_timeout_seconds").(int))
		}
	}
	return nil
}

func resourceHyperVVmPowerCreate(ctx context.Context, d *schema.ResourceData, meta interface{}) diag.Diagnostics {
	ext, ok := clusterExt(meta)
	if !ok {
		return errClusterOnly("hyperv_vm_power")
	}
	if err := applyPower(ctx, d, ext); err != nil {
		return diag.FromErr(err)
	}
	d.SetId(d.Get("vm_name").(string))
	return resourceHyperVVmPowerRead(ctx, d, meta)
}

func resourceHyperVVmPowerUpdate(ctx context.Context, d *schema.ResourceData, meta interface{}) diag.Diagnostics {
	ext, ok := clusterExt(meta)
	if !ok {
		return errClusterOnly("hyperv_vm_power")
	}
	if err := applyPower(ctx, d, ext); err != nil {
		return diag.FromErr(err)
	}
	return resourceHyperVVmPowerRead(ctx, d, meta)
}

func resourceHyperVVmPowerRead(ctx context.Context, d *schema.ResourceData, meta interface{}) diag.Diagnostics {
	ext, ok := clusterExt(meta)
	if !ok {
		return errClusterOnly("hyperv_vm_power")
	}
	name := d.Id()
	state, found, err := ext.PowerState(ctx, name)
	if err != nil {
		return diag.FromErr(err)
	}
	if !found {
		d.SetId("")
		return nil
	}
	if err := d.Set("vm_name", name); err != nil {
		return diag.FromErr(err)
	}
	return diag.FromErr(d.Set("state", state))
}

// Delete only forgets the resource: the VM keeps its power state.
func resourceHyperVVmPowerDelete(_ context.Context, d *schema.ResourceData, _ interface{}) diag.Diagnostics {
	d.SetId("")
	return nil
}
