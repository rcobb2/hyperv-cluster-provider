package provider

import (
	"context"
	"fmt"
	"strings"

	"github.com/hashicorp/terraform-plugin-sdk/v2/diag"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
)

func dataSourceHyperVSwitches() *schema.Resource {
	return &schema.Resource{
		Description: "Virtual switches as each Up cluster node reports them (cluster mode only): one row per (node, switch), plus the switches missing on some node. Facts only; checks belong in the module. SDKv2 cannot express a map of objects, so the outputs are lists.",
		ReadContext: dataSourceHyperVSwitchesRead,
		Schema: map[string]*schema.Schema{
			"names": {
				Type:        schema.TypeList,
				Optional:    true,
				Description: "Switch names to include (case-insensitive). Empty means every switch.",
				Elem:        &schema.Schema{Type: schema.TypeString},
			},
			"switches": {
				Type:        schema.TypeList,
				Computed:    true,
				Description: "One entry per (node, switch) seen on a reachable Up member, sorted by name then node.",
				Elem: &schema.Resource{Schema: map[string]*schema.Schema{
					"node":                       {Type: schema.TypeString, Computed: true, Description: "Short node name, upper case."},
					"name":                       {Type: schema.TypeString, Computed: true, Description: "Switch name."},
					"switch_type":                {Type: schema.TypeString, Computed: true, Description: "External, Internal or Private."},
					"net_adapter_names":          {Type: schema.TypeList, Computed: true, Elem: &schema.Schema{Type: schema.TypeString}, Description: "Physical adapters behind the switch."},
					"embedded_teaming_enabled":   {Type: schema.TypeBool, Computed: true, Description: "Switch Embedded Teaming."},
					"bandwidth_reservation_mode": {Type: schema.TypeString, Computed: true, Description: "Default, Weight, Absolute or None."},
					"default_flow_minimum_bandwidth_absolute": {Type: schema.TypeInt, Computed: true, Description: "Default flow minimum bandwidth (bits per second)."},
					"iov_enabled": {Type: schema.TypeBool, Computed: true, Description: "SR-IOV enabled on the switch."},
				}},
			},
			"missing": {
				Type:        schema.TypeList,
				Computed:    true,
				Description: "Every switch name (from `names`, or seen anywhere) that is absent on at least one Up, reachable member. May be incomplete when `unreachable_nodes` is not empty.",
				Elem: &schema.Resource{Schema: map[string]*schema.Schema{
					"name":          {Type: schema.TypeString, Computed: true, Description: "Switch name."},
					"nodes_missing": {Type: schema.TypeList, Computed: true, Elem: &schema.Schema{Type: schema.TypeString}, Description: "Up, reachable nodes without that switch."},
				}},
			},
			"unreachable_nodes": {
				Type:        schema.TypeList,
				Computed:    true,
				Elem:        &schema.Schema{Type: schema.TypeString},
				Description: "Up members that could not be queried; `missing` does not cover them.",
			},
		},
	}
}

func dataSourceHyperVSwitchesRead(ctx context.Context, d *schema.ResourceData, meta interface{}) diag.Diagnostics {
	ext, ok := clusterExt(meta)
	if !ok {
		return errClusterOnly("data.hyperv_switches")
	}
	var names []string
	for _, n := range d.Get("names").([]interface{}) {
		if s, ok := n.(string); ok && s != "" {
			names = append(names, s)
		}
	}
	rep, err := ext.Switches(ctx, names)
	if err != nil {
		return diag.FromErr(err)
	}
	var diags diag.Diagnostics
	if len(rep.Unreachable) > 0 {
		diags = append(diags, diag.Diagnostic{
			Severity: diag.Warning,
			Summary:  fmt.Sprintf("hyperv_switches: could not query Up node(s) %s; `missing` may be incomplete", strings.Join(rep.Unreachable, ", ")),
		})
	}
	rows := make([]interface{}, 0, len(rep.Rows))
	for _, r := range rep.Rows {
		nics := make([]interface{}, 0, len(r.NetAdapterNames))
		for _, n := range r.NetAdapterNames {
			nics = append(nics, n)
		}
		rows = append(rows, map[string]interface{}{
			"node":                       r.Node,
			"name":                       r.Name,
			"switch_type":                r.SwitchType,
			"net_adapter_names":          nics,
			"embedded_teaming_enabled":   r.EmbeddedTeamingEnabled,
			"bandwidth_reservation_mode": r.BandwidthReservationMode,
			"default_flow_minimum_bandwidth_absolute": int(r.DefaultFlowMinimumBandwidthAbsolute),
			"iov_enabled": r.IovEnabled,
		})
	}
	missing := make([]interface{}, 0, len(rep.Missing))
	for _, m := range rep.Missing {
		nodes := make([]interface{}, 0, len(m.NodesMissing))
		for _, n := range m.NodesMissing {
			nodes = append(nodes, n)
		}
		missing = append(missing, map[string]interface{}{"name": m.Name, "nodes_missing": nodes})
	}
	unreach := make([]interface{}, 0, len(rep.Unreachable))
	for _, n := range rep.Unreachable {
		unreach = append(unreach, n)
	}
	for k, v := range map[string]interface{}{"switches": rows, "missing": missing, "unreachable_nodes": unreach} {
		if err := d.Set(k, v); err != nil {
			return append(diags, diag.FromErr(err)...)
		}
	}
	d.SetId("hyperv_switches")
	return diags
}
