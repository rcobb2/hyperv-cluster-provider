package provider

import (
	"context"
	"fmt"
	"log"
	"path"
	"strings"
	"time"

	"github.com/hashicorp/terraform-plugin-sdk/v2/diag"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"
	"github.com/rcobb2/hyperv-cluster-provider/api"
)

const (
	ReadVhdTimeout   = 1 * time.Minute
	CreateVhdTimeout = 5 * time.Minute
	UpdateVhdTimeout = 5 * time.Minute
	DeleteVhdTimeout = 3 * time.Minute // the delete retries a held file for up to a minute
)

func resourceHyperVVhd() *schema.Resource {
	return &schema.Resource{
		Description: "This Hyper-V resource allows you to manage VHDs.",
		Timeouts: &schema.ResourceTimeout{
			Read:   schema.DefaultTimeout(ReadVhdTimeout),
			Create: schema.DefaultTimeout(CreateVhdTimeout),
			Update: schema.DefaultTimeout(UpdateVhdTimeout),
			Delete: schema.DefaultTimeout(DeleteVhdTimeout),
		},
		CustomizeDiff: warnVhdTypeIgnored,
		CreateContext: resourceHyperVVhdCreate,
		ReadContext:   resourceHyperVVhdRead,
		UpdateContext: resourceHyperVVhdUpdate,
		DeleteContext: resourceHyperVVhdDelete,
		Importer: &schema.ResourceImporter{
			StateContext: schema.ImportStatePassthroughContext,
		},
		Schema: map[string]*schema.Schema{
			"path": {
				Type:     schema.TypeString,
				Required: true,
				DiffSuppressFunc: func(k, oldValue, newValue string, d *schema.ResourceData) bool {
					extension := path.Ext(newValue)
					computedPath := strings.TrimSuffix(newValue, extension)

					// Ignore differencing
					if strings.HasPrefix(strings.ToLower(oldValue), strings.ToLower(computedPath)) && strings.HasSuffix(strings.ToLower(oldValue), strings.ToLower(extension)) {
						return true
					}

					if strings.EqualFold(oldValue, newValue) {
						return true
					}

					return false
				},
				Description: "Path to the new virtual hard disk file(s) that is being created or being copied to. If a filename or relative path is specified, the new virtual hard disk path is calculated relative to the current working directory. Depending on the source selected, the path will be used to determine where to copy source vhd/vhdx/vhds file to.",
			},
			"source": {
				Type:     schema.TypeString,
				Optional: true,
				// Create-only input: once the disk exists (it has an ID) the value is
				// never compared, so adopted/imported/cloned disks and later edits to
				// the template path never plan a change or a re-copy.
				DiffSuppressFunc: suppressWhenVhdExists,
				ConflictsWith: []string{
					"source_vm",
					"parent_path",
					"source_disk",
				},
				Description: "This field is mutually exclusive with the fields `source_vm`, `parent_path`, `source_disk`. This value can be a url or a path (including wildcards). Box, Zip and 7z files will automatically be expanded. The destination folder will be the directory portion of the path. If expanded files have a folder called `Virtual Machines`, then the `Virtual Machines` folder will be used instead of the entire archive contents. ",
			},
			"source_vm": {
				Type:     schema.TypeString,
				Optional: true,
				ConflictsWith: []string{
					"source",
					"parent_path",
					"source_disk",
				},
				Description: "This field is mutually exclusive with the fields `source`, `parent_path`, `source_disk`. This value is the name of the vm to copy the vhds from.",
			},
			"source_disk": {
				Type:     schema.TypeInt,
				Optional: true,
				ConflictsWith: []string{
					"source",
					"source_vm",
					"parent_path",
				},
				Description: "This field is mutually exclusive with the fields `source`, `source_vm`, `parent_path`. Specifies the physical disk to be used as the source for the virtual hard disk to be created.",
			},
			"vhd_type": {
				Type:             schema.TypeString,
				Optional:         true,
				Computed:         true,
				DiffSuppressFunc: suppressWhenVhdExists,
				ValidateDiagFunc: StringKeyInMap(api.VhdType_value, true),
				ConflictsWith: []string{
					"source",
					"source_vm",
				},
				Description: "This field is mutually exclusive with the fields `source`, `source_vm`, `parent_path`. Valid values to use are `Unknown`, `Fixed`, `Dynamic`, `Differencing`. Only used when the disk is created (defaults to `Dynamic`, or `Differencing` with `parent_path`). Changing it on an existing disk is never applied (the disk is not converted), so adopted Fixed disks stay Fixed; the value read from Hyper-V is kept in state.",
			},
			"parent_path": {
				Type:     schema.TypeString,
				Optional: true,
				ConflictsWith: []string{
					"source",
					"source_vm",
					"source_disk",
					"size",
				},
				DiffSuppressFunc: func(k, oldValue, newValue string, d *schema.ResourceData) bool {
					return strings.EqualFold(oldValue, newValue)
				},
				Description: "This field is mutually exclusive with the fields `source`, `source_vm`, `source_disk`, `size`. Specifies the path to the parent of the differencing disk to be created (this parameter may be specified only for the creation of a differencing disk).",
			},
			"size": {
				Type:     schema.TypeInt,
				Optional: true,
				Computed: true,
				DiffSuppressFunc: func(k, oldValue, newValue string, d *schema.ResourceData) bool {
					if newValue == "0" || newValue == "" || oldValue == newValue {
						return true
					}
					return false
				},
				ConflictsWith: []string{
					"parent_path",
				},
				ValidateDiagFunc: IsDivisibleBy(4096), // Technical it could also be 512
				Description:      "This field is mutually exclusive with the field `parent_path`. The maximum size, in bytes, of the virtual hard disk to be created. This size must be divisible by 4096 so that it fits into logical blocks.",
			},
			"block_size": {
				Type:     schema.TypeInt,
				Optional: true,
				Computed: true,
				ForceNew: true,
				DiffSuppressFunc: func(k, oldValue, newValue string, d *schema.ResourceData) bool {
					if newValue == "0" || newValue == "" || oldValue == newValue {
						return true
					}
					return false
				},
				ConflictsWith: []string{
					"source",
					"source_vm",
					"parent_path",
				},
				Description: "This field is mutually exclusive with the fields `source`, `source_vm`, `parent_path`. Specifies the block size, in bytes, of the virtual hard disk to be created.",
			},
			"logical_sector_size": {
				Type:     schema.TypeInt,
				Optional: true,
				Computed: true,
				ForceNew: true,
				DiffSuppressFunc: func(k, oldValue, newValue string, d *schema.ResourceData) bool {
					if newValue == "0" || newValue == "" || oldValue == newValue {
						return true
					}
					return false
				},
				ConflictsWith: []string{
					"source",
					"source_vm",
					"parent_path",
				},
				ValidateDiagFunc: IntInSlice([]int{0, 512, 4096}),
				Description:      "This field is mutually exclusive with the fields `source`, `source_vm`, `parent_path`. Specifies the logical sector size, in bytes, of the virtual hard disk to be created. Valid values to use are `0`, `512`, `4096`.",
			},
			"physical_sector_size": {
				Type:     schema.TypeInt,
				Optional: true,
				Computed: true,
				ForceNew: true,
				DiffSuppressFunc: func(k, oldValue, newValue string, d *schema.ResourceData) bool {
					if newValue == "0" || newValue == "" || oldValue == newValue {
						return true
					}
					return false
				},
				ConflictsWith: []string{
					"source",
					"source_vm",
					"parent_path",
				},
				ValidateDiagFunc: IntInSlice([]int{0, 512, 4096}),
				Description:      "This field is mutually exclusive with the fields	`source`, `source_vm`, `parent_path`. Specifies the physical sector size, in bytes. Valid values to use are `0`, `512`, `4096`.",
			},
			"reset_disk_identifier": {
				Type:     schema.TypeBool,
				Optional: true,
				Default:  false,
				// Create-only, like source: never compared once the disk exists, never
				// ForceNew; read never touches it and import leaves it false.
				DiffSuppressFunc: suppressWhenVhdExists,
				Description:      "When true, reset the disk identifier (`Set-VHD -ResetDiskIdentifier`) right after the disk is created, so a cloned disk (`source`) does not share its template's identifier. Create-only: ignored once the disk exists. Refused if the disk is attached to any VM (every Up cluster member is checked); a failed reset leaves the disk tainted.",
			},
			"exists": {
				Type:        schema.TypeBool,
				Computed:    true,
				Description: "Does virtual disk exist.",
			},
		},
	}
}

// suppressWhenVhdExists suppresses every diff once the disk has been created or
// imported (ID set). Used for create-only inputs.
func suppressWhenVhdExists(k, oldValue, newValue string, d *schema.ResourceData) bool {
	return d.Id() != ""
}

// resolveVhdType returns the VHD type to create with. vhd_type is
// Optional+Computed, so unset arrives as an empty string; fall back to what
// upstream's schema Default produced (Dynamic, or Differencing for a child).
func resolveVhdType(vhdType, parentPath string) api.VhdType {
	if vhdType == "" {
		if parentPath != "" {
			return api.VhdType_Differencing
		}
		return api.VhdType_Dynamic
	}
	return api.ToVhdType(vhdType)
}

func resourceHyperVVhdCreate(ctx context.Context, d *schema.ResourceData, meta interface{}) diag.Diagnostics {
	log.Printf("[INFO][hyperv][create] creating hyperv vhd: %#v", d)
	c := meta.(api.Client)

	path := ""

	if v, ok := d.GetOk("path"); ok {
		path = v.(string)
	} else {
		return diag.Errorf("[ERROR][hyperv][create] path argument is required")
	}

	if d.IsNewResource() {
		existing, err := c.VhdExists(ctx, path)
		if err != nil {
			return diag.FromErr(fmt.Errorf("checking for existing %s: %+v", path, err))
		}

		if existing.Exists {
			return diag.FromErr(fmt.Errorf("a resource with the ID %q already exists - to be managed via Terraform this resource needs to be imported into the State. Please see the resource documentation for %q for more information.\n terraform import %s.<resource name> %s", path, "hyperv_vhd", "hyperv_vhd", path))
		}
	}

	source := (d.Get("source")).(string)
	sourceVm := (d.Get("source_vm")).(string)
	sourceDisk := (d.Get("source_disk")).(int)
	parentPath := (d.Get("parent_path")).(string)
	vhdType := resolveVhdType((d.Get("vhd_type")).(string), parentPath)
	size := uint64((d.Get("size")).(int))
	blockSize := uint32((d.Get("block_size")).(int))
	logicalSectorSize := uint32((d.Get("logical_sector_size")).(int))
	physicalSectorSize := uint32((d.Get("physical_sector_size")).(int))

	err := c.CreateOrUpdateVhd(ctx, path, source, sourceVm, sourceDisk, vhdType, parentPath, size, blockSize, logicalSectorSize, physicalSectorSize)

	if err != nil {
		return diag.FromErr(err)
	}

	// Record the disk in state as soon as it exists so a failed resize or reset
	// taints it instead of orphaning it.
	d.SetId(path)

	if size > 0 && parentPath == "" {
		// Update vhd size
		err = c.ResizeVhd(ctx, path, size)

		if err != nil {
			return diag.FromErr(err)
		}
	}

	if d.Get("reset_disk_identifier").(bool) {
		if err := guardVhdUnattached(ctx, meta, path, "reset the disk identifier of"); err != nil {
			return diag.FromErr(err)
		}
		if err := c.ResetVhdDiskIdentifier(ctx, path); err != nil {
			return diag.FromErr(err)
		}
	}
	log.Printf("[INFO][hyperv][create] created hyperv vhd: %#v", d)

	return resourceHyperVVhdRead(ctx, d, meta)
}

func resourceHyperVVhdRead(ctx context.Context, d *schema.ResourceData, meta interface{}) diag.Diagnostics {
	log.Printf("[INFO][hyperv][read] reading hyperv vhd: %#v", d)
	c := meta.(api.Client)

	path := d.Id()

	vhd, err := c.GetVhd(ctx, path)
	if err != nil {
		return diag.FromErr(err)
	}

	log.Printf("[INFO][hyperv][read] retrieved vhd: %+v", vhd)

	if err := d.Set("path", vhd.Path); err != nil {
		return diag.FromErr(err)
	}

	if vhd.Path == "" {
		log.Printf("[INFO][hyperv][read] unable to retrieved vhd: %+v", path)
		if err := d.Set("exists", false); err != nil {
			return diag.FromErr(err)
		}
	} else {
		log.Printf("[INFO][hyperv][read] retrieved vhd: %+v", path)
		if err := d.Set("exists", true); err != nil {
			return diag.FromErr(err)
		}
	}

	if err := d.Set("vhd_type", api.VhdType_name[vhd.VhdType]); err != nil {
		return diag.FromErr(err)
	}

	if vhd.VhdType == api.VhdType_Differencing {
		if err := d.Set("parent_path", vhd.ParentPath); err != nil {
			return diag.FromErr(err)
		}
	} else {
		if err := d.Set("size", vhd.Size); err != nil {
			return diag.FromErr(err)
		}

		if err := d.Set("block_size", vhd.BlockSize); err != nil {
			return diag.FromErr(err)
		}

		if err := d.Set("logical_sector_size", vhd.LogicalSectorSize); err != nil {
			return diag.FromErr(err)
		}

		if err := d.Set("physical_sector_size", vhd.PhysicalSectorSize); err != nil {
			return diag.FromErr(err)
		}
	}

	log.Printf("[INFO][hyperv][read] read hyperv vhd: %#v", d)

	return nil
}

func resourceHyperVVhdUpdate(ctx context.Context, d *schema.ResourceData, meta interface{}) diag.Diagnostics {
	log.Printf("[INFO][hyperv][update] updating hyperv vhd: %#v", d)
	c := meta.(api.Client)

	path := d.Id()

	source := (d.Get("source")).(string)
	sourceVm := (d.Get("source_vm")).(string)
	sourceDisk := (d.Get("source_disk")).(int)
	parentPath := (d.Get("parent_path")).(string)
	vhdType := resolveVhdType((d.Get("vhd_type")).(string), parentPath)
	size := uint64((d.Get("size")).(int))
	blockSize := uint32((d.Get("block_size")).(int))
	logicalSectorSize := uint32((d.Get("logical_sector_size")).(int))
	physicalSectorSize := uint32((d.Get("physical_sector_size")).(int))

	exists := (d.Get("exists")).(bool)

	if !exists || d.HasChange("path") || d.HasChange("source") || d.HasChange("source_vm") || d.HasChange("source_disk") || d.HasChange("parent_path") {
		// delete it as its changed
		err := c.CreateOrUpdateVhd(ctx, path, source, sourceVm, sourceDisk, vhdType, parentPath, size, blockSize, logicalSectorSize, physicalSectorSize)

		if err != nil {
			return diag.FromErr(err)
		}
	}

	if size > 0 && parentPath == "" {
		if !exists || d.HasChange("size") {
			// Update vhd size
			err := c.ResizeVhd(ctx, path, size)

			if err != nil {
				return diag.FromErr(err)
			}
		}
	}

	log.Printf("[INFO][hyperv][update] updated hyperv vhd: %#v", d)

	return resourceHyperVVhdRead(ctx, d, meta)
}

func resourceHyperVVhdDelete(ctx context.Context, d *schema.ResourceData, meta interface{}) diag.Diagnostics {
	log.Printf("[INFO][hyperv][delete] deleting hyperv vhd: %#v", d)

	c := meta.(api.Client)

	path := d.Id()

	if err := guardVhdUnattached(ctx, meta, path, "delete"); err != nil {
		return diag.FromErr(err)
	}

	err := c.DeleteVhd(ctx, path)

	if err != nil {
		return diag.FromErr(err)
	}

	log.Printf("[INFO][hyperv][delete] deleted hyperv vhd: %#v", d)
	return nil
}

// warnVhdTypeIgnored logs when the configured vhd_type differs from the disk's
// actual type. SDKv2's CustomizeDiff cannot return warnings, so this goes to
// the provider log only; the diff itself is suppressed (see vhd_type).
func warnVhdTypeIgnored(ctx context.Context, d *schema.ResourceDiff, meta interface{}) error {
	if d.Id() == "" {
		return nil
	}
	raw := d.GetRawConfig()
	if raw.IsNull() || !raw.IsKnown() || !raw.Type().IsObjectType() {
		return nil
	}
	cfg := raw.GetAttr("vhd_type")
	if cfg.IsNull() || !cfg.IsKnown() {
		return nil
	}
	if actual, ok := d.Get("vhd_type").(string); ok && !strings.EqualFold(actual, cfg.AsString()) {
		log.Printf("[WARN][hyperv] vhd_type %q configured for existing disk %s but it is %q; vhd_type is create-only and the disk will not be converted", cfg.AsString(), d.Id(), actual)
	}
	return nil
}
