package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-sdk/v2/diag"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
)

func dataSourceHyperVNodes() *schema.Resource {
	return &schema.Resource{
		Description: "Cluster nodes with their state and capacity (cluster mode only). SDKv2 cannot express a map of objects, so `nodes` is a list sorted by name; build the map with `{ for n in data.hyperv_nodes.this.nodes : n.name => n }`. Nodes that cannot be reached are still listed, with their state and zero capacity, and a warning.",
		ReadContext: dataSourceHyperVNodesRead,
		Schema: map[string]*schema.Schema{
			"nodes": {
				Type:        schema.TypeList,
				Computed:    true,
				Description: "One entry per cluster node, sorted by name.",
				Elem: &schema.Resource{Schema: map[string]*schema.Schema{
					"name":                   {Type: schema.TypeString, Computed: true, Description: "Short node name as Get-ClusterNode reports it."},
					"state":                  {Type: schema.TypeString, Computed: true, Description: "Cluster node state (Up, Down, Paused, ...)."},
					"memory_total_bytes":     {Type: schema.TypeInt, Computed: true, Description: "Physical memory (Get-VMHost MemoryCapacity); 0 if unknown."},
					"memory_available_bytes": {Type: schema.TypeInt, Computed: true, Description: "Free physical memory; 0 if unknown."},
					"logical_processors":     {Type: schema.TypeInt, Computed: true, Description: "Logical processors (Get-VMHost); 0 if unknown."},
				}},
			},
		},
	}
}

func dataSourceHyperVNodesRead(ctx context.Context, d *schema.ResourceData, meta interface{}) diag.Diagnostics {
	ext, ok := clusterExt(meta)
	if !ok {
		return errClusterOnly("data.hyperv_nodes")
	}
	facts, warns, err := ext.Nodes(ctx)
	if err != nil {
		return diag.FromErr(err)
	}
	var diags diag.Diagnostics
	for _, w := range warns {
		diags = append(diags, diag.Diagnostic{Severity: diag.Warning, Summary: w})
	}
	list := make([]interface{}, 0, len(facts))
	for _, f := range facts {
		list = append(list, map[string]interface{}{
			"name":                   f.Name,
			"state":                  f.State,
			"memory_total_bytes":     int(f.MemoryTotalBytes),
			"memory_available_bytes": int(f.MemoryAvailableBytes),
			"logical_processors":     f.LogicalProcessors,
		})
	}
	if err := d.Set("nodes", list); err != nil {
		return append(diags, diag.FromErr(err)...)
	}
	d.SetId("hyperv_nodes")
	return diags
}
