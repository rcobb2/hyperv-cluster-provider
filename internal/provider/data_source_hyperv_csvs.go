package provider

import (
	"context"

	"github.com/hashicorp/terraform-plugin-sdk/v2/diag"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
)

func dataSourceHyperVCsvs() *schema.Resource {
	return &schema.Resource{
		Description: "Cluster shared volumes (Get-ClusterSharedVolume, cluster mode only). SDKv2 cannot express a map of objects, so `csvs` is a list; build the map with `{ for c in data.hyperv_csvs.this.csvs : c.key => c }`.",
		ReadContext: dataSourceHyperVCsvsRead,
		Schema: map[string]*schema.Schema{
			"csvs": {
				Type:        schema.TypeList,
				Computed:    true,
				Description: "One entry per CSV, in the order the cluster reports them.",
				Elem: &schema.Resource{Schema: map[string]*schema.Schema{
					"key":        {Type: schema.TypeString, Computed: true, Description: "Last segment of the CSV path, e.g. `Volume2`."},
					"name":       {Type: schema.TypeString, Computed: true, Description: "Cluster resource name."},
					"path":       {Type: schema.TypeString, Computed: true, Description: "Friendly volume path, e.g. `C:\\ClusterStorage\\Volume2`."},
					"state":      {Type: schema.TypeString, Computed: true, Description: "Cluster resource state."},
					"owner_node": {Type: schema.TypeString, Computed: true, Description: "Coordinator node (upper-case short name)."},
					"size_bytes": {Type: schema.TypeInt, Computed: true, Description: "Partition size in bytes."},
					"free_bytes": {Type: schema.TypeInt, Computed: true, Description: "Free space in bytes."},
				}},
			},
		},
	}
}

func dataSourceHyperVCsvsRead(ctx context.Context, d *schema.ResourceData, meta interface{}) diag.Diagnostics {
	ext, ok := clusterExt(meta)
	if !ok {
		return errClusterOnly("data.hyperv_csvs")
	}
	csvs, err := ext.CSVs(ctx)
	if err != nil {
		return diag.FromErr(err)
	}
	list := make([]interface{}, 0, len(csvs))
	for _, c := range csvs {
		list = append(list, map[string]interface{}{
			"key": c.Key, "name": c.Name, "path": c.Path, "state": c.State, "owner_node": c.OwnerNode,
			"size_bytes": int(c.SizeBytes), "free_bytes": int(c.FreeBytes),
		})
	}
	if err := d.Set("csvs", list); err != nil {
		return diag.FromErr(err)
	}
	d.SetId("hyperv_csvs")
	return nil
}
