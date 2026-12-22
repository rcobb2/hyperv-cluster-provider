package provider

import (
	"context"
	"fmt"
	"strings"

	"github.com/hashicorp/go-cty/cty"
	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"

	"github.com/rcobb2/hyperv-cluster-provider/api"
	"github.com/rcobb2/hyperv-cluster-provider/cluster"
	"github.com/rcobb2/hyperv-cluster-provider/clusterclient"
)

// Cluster-only parts of hyperv_machine_instance (step 4). Everything here is
// inert unless the provider runs in cluster mode (meta implements
// clusterclient.Ext); in single-host mode the new attributes are rejected when
// set and never read.

// clusterExt returns the cluster extension of the provider client, if any.
func clusterExt(meta interface{}) (clusterclient.Ext, bool) {
	e, ok := meta.(clusterclient.Ext)
	return e, ok
}

// rawConfigGetter is satisfied by *schema.ResourceData and *schema.ResourceDiff.
type rawConfigGetter interface{ GetRawConfig() cty.Value }

// cfgAttr returns the raw-config value of a top-level attribute, or
// cty.NilVal when the raw config is unavailable.
func cfgAttr(d rawConfigGetter, attr string) cty.Value {
	raw := d.GetRawConfig()
	if raw.IsNull() || !raw.IsKnown() || !raw.Type().IsObjectType() || !raw.Type().HasAttribute(attr) {
		return cty.NilVal
	}
	return raw.GetAttr(attr)
}

// cfgSet reports whether attr is set (non-null) in the configuration. When the
// raw config is unavailable it reports ok=false.
func cfgSet(d rawConfigGetter, attr string) (set, ok bool) {
	v := cfgAttr(d, attr)
	if v == cty.NilVal {
		return false, false
	}
	return !v.IsNull(), true
}

// cfgElem returns the i-th element of a list/tuple-typed raw value.
func cfgElem(v cty.Value, i int) (cty.Value, bool) {
	if v == cty.NilVal || v.IsNull() || !v.IsKnown() || !v.CanIterateElements() {
		return cty.NilVal, false
	}
	n := 0
	for it := v.ElementIterator(); it.Next(); n++ {
		if n == i {
			_, e := it.Element()
			return e, true
		}
	}
	return cty.NilVal, false
}

func objStr(v cty.Value, attr string) (string, bool) {
	if v == cty.NilVal || v.IsNull() || !v.IsKnown() || !v.Type().IsObjectType() || !v.Type().HasAttribute(attr) {
		return "", false
	}
	a := v.GetAttr(attr)
	if a.IsNull() || !a.IsKnown() || a.Type() != cty.String {
		return "", false
	}
	return a.AsString(), true
}

func objBool(v cty.Value, attr string) (val, set bool) {
	if v == cty.NilVal || v.IsNull() || !v.IsKnown() || !v.Type().IsObjectType() || !v.Type().HasAttribute(attr) {
		return false, false
	}
	a := v.GetAttr(attr)
	if a.IsNull() || !a.IsKnown() || a.Type() != cty.Bool {
		return false, false
	}
	return a.True(), true
}

// nicConfig returns the raw-config object of network_adaptors[i].
func nicConfig(d rawConfigGetter, i int) cty.Value {
	e, ok := cfgElem(cfgAttr(d, "network_adaptors"), i)
	if !ok {
		return cty.NilVal
	}
	return e
}

// explicitMacType is the mac_type written in configuration for NIC i ("" if
// unset). mac_type is Optional+Computed, so d.Get cannot tell config from
// the value read back from Hyper-V.
func explicitMacType(d rawConfigGetter, i int) string {
	s, _ := objStr(nicConfig(d, i), "mac_type")
	return s
}

// stateConfigured reports whether `state` is set in configuration. Without a
// raw config it falls back to "has a value".
func stateConfigured(d *schema.ResourceData) bool {
	if set, ok := cfgSet(d, "state"); ok {
		return set
	}
	return d.Get("state").(string) != ""
}

// clusteredWanted: unset means true in cluster mode.
func clusteredWanted(d *schema.ResourceData) bool {
	if v := cfgAttr(d, "clustered"); v != cty.NilVal && !v.IsNull() && v.IsKnown() && v.Type() == cty.Bool {
		return v.True()
	}
	return true
}

func stringList(v interface{}) []string {
	l, _ := v.([]interface{})
	out := make([]string, 0, len(l))
	for _, x := range l {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func upperAll(in []string) []string {
	out := make([]string, len(in))
	for i, s := range in {
		out[i] = strings.ToUpper(s)
	}
	return out
}

// ---- diff handling -----------------------------------------------------------

// macTypeFromDynamic is the mac_type implied by a NIC's dynamic_mac_address.
func macTypeFromDynamic(dynamic bool) string {
	if dynamic {
		return "dynamic"
	}
	return "static"
}

func nicPrefix(key, attr string) string { return strings.TrimSuffix(key, attr) }

// diffSuppressMacType: unset config never diffs, and neither does a NIC that
// already exists (create-only like its MAC: switching a live NIC between
// dynamic and static needs the VM Off and, for static, a new MAC, so config
// never does it; seen offline on ~17 adopted VMs whose tfvars MAC hides a
// dynamic NIC). For a new NIC, state written before mac_type existed (empty)
// matches whatever type the stored dynamic_mac_address implies; otherwise
// compare case-insensitively.
func diffSuppressMacType(key, old, new string, d *schema.ResourceData) bool {
	if new == "" || existingNIC(key, d) {
		return true
	}
	if old == "" {
		if d.Id() == "" {
			return false
		}
		oldDyn, _ := d.GetChange(nicPrefix(key, "mac_type") + "dynamic_mac_address")
		dyn, _ := oldDyn.(bool)
		return macTypeFromDynamic(dyn) == strings.ToLower(new)
	}
	return strings.EqualFold(old, new)
}

// diffSuppressDynamicWithMacType: when the NIC sets mac_type, the legacy
// dynamic_mac_address flag is derived from it and never diffs on its own.
func diffSuppressDynamicWithMacType(key string, d *schema.ResourceData) bool {
	prefix := nicPrefix(key, "dynamic_mac_address")
	idx, ok := nicIndex(prefix)
	if !ok {
		return false
	}
	return explicitMacType(d, idx) != ""
}

// nicIndex parses the index out of "network_adaptors.N.".
func nicIndex(prefix string) (int, bool) {
	p := strings.TrimPrefix(prefix, "network_adaptors.")
	p = strings.TrimSuffix(p, ".")
	var n int
	if _, err := fmt.Sscanf(p, "%d", &n); err != nil {
		return 0, false
	}
	return n, true
}

// diffSuppressOwners is the list-level suppressor of preferred_owners. The
// attribute cannot be Optional+Computed: SDKv2 plans a "known after apply"
// count for a Computed list that is absent from state (state written before
// the attribute existed). Instead the value is read back, and an unset config
// means "not managed", so the read-back never shows as a diff; an explicit
// empty list ([]) is a config value and does clear the owners. Elements
// compare case-insensitively (the cluster reports upper case).
func diffSuppressOwners(k, old, new string, d *schema.ResourceData) bool {
	if set, ok := cfgSet(d, "preferred_owners"); ok {
		if !set {
			return true
		}
	} else if new == "" || new == "0" { // no raw config (unit tests): treat "nothing configured" as unset
		return true
	}
	return !strings.HasSuffix(k, ".#") && strings.EqualFold(old, new)
}

// machineInstanceCustomizeDiff validates the cluster-only attributes and
// keeps a few Computed attributes honest.
func machineInstanceCustomizeDiff(_ context.Context, d *schema.ResourceDiff, meta interface{}) error {
	_, clusterMode := clusterExt(meta)
	raw := d.GetRawConfig()
	haveRaw := !raw.IsNull() && raw.IsKnown()

	if haveRaw {
		if !clusterMode {
			if err := rejectClusterOnly(d); err != nil {
				return err
			}
		}
		if err := validateMacConfig(d); err != nil {
			return err
		}
		if cl, ok := objBool(raw, "clustered"); ok && !cl {
			for _, a := range []string{"preferred_owners", "cluster_priority"} {
				if set, _ := cfgSet(d, a); set {
					return fmt.Errorf("%s requires the VM to have a cluster role, but clustered = false", a)
				}
			}
		}
	}

	if !clusterMode {
		// Single-host mode keeps upstream's behaviour: state defaults to Running.
		if set, ok := cfgSet(d, "state"); ok && !set {
			if err := d.SetNew("state", "Running"); err != nil {
				return err
			}
		}
		return nil
	}

	// A VM that lost its cluster role plans an update that re-adds it, unless
	// config says clustered = false. Only when the state really records
	// false: state from before this attribute existed has no value.
	if d.Id() != "" && haveRaw {
		if set, _ := cfgSet(d, "clustered"); !set {
			if v, exists := d.GetOkExists("clustered"); exists {
				if b, _ := v.(bool); !b {
					return d.SetNew("clustered", true)
				}
			}
		}
	}
	return nil
}

func rejectClusterOnly(d *schema.ResourceDiff) error {
	var bad []string
	for _, a := range []string{"preferred_owners", "avoid_hosts_of", "clustered", "cluster_priority"} {
		if set, _ := cfgSet(d, a); set {
			bad = append(bad, a)
		}
	}
	if e, ok := cfgElem(cfgAttr(d, "vm_processor"), 0); ok {
		if _, set := objStr(e, "compatibility_mode"); set {
			bad = append(bad, "vm_processor.compatibility_mode")
		}
	}
	for i := 0; ; i++ {
		n, ok := cfgElem(cfgAttr(d, "network_adaptors"), i)
		if !ok {
			break
		}
		if _, set := objStr(n, "mac_type"); set {
			bad = append(bad, fmt.Sprintf("network_adaptors[%d].mac_type", i))
		}
	}
	if len(bad) > 0 {
		return fmt.Errorf("%s only work in cluster mode (set the provider's `nodes`); single-host mode does not support them", strings.Join(bad, ", "))
	}
	return nil
}

func validateMacConfig(d *schema.ResourceDiff) error {
	for i := 0; ; i++ {
		n, ok := cfgElem(cfgAttr(d, "network_adaptors"), i)
		if !ok {
			return nil
		}
		mt, set := objStr(n, "mac_type")
		if !set {
			continue
		}
		if s, ok := objStr(n, "static_mac_address"); ok && s != "" {
			return fmt.Errorf("network_adaptors[%d]: mac_type conflicts with static_mac_address (deprecated); remove static_mac_address", i)
		}
		if dyn, ok := objBool(n, "dynamic_mac_address"); ok && dyn != (strings.EqualFold(mt, "dynamic")) {
			return fmt.Errorf("network_adaptors[%d]: dynamic_mac_address = %t contradicts mac_type = %q; remove dynamic_mac_address", i, dyn, mt)
		}
	}
}

// ---- NIC MAC handling ----------------------------------------------------

// applyMacTypes resolves mac_type for every NIC that configures it, filling
// the static MAC to apply:
//   - dynamic: DynamicMacAddress = true.
//   - static, NIC already static on the VM: keep its MAC.
//   - static, new NIC: allocate from the pool of allocHost (the creation
//     host on create, the current host for a NIC added on update).
//
// NICs without an explicit mac_type, and NICs that already exist on the VM
// (mac_type is create-only, see diffSuppressMacType), are left as the legacy
// attributes set them: for an existing NIC those are the suppressed, i.e.
// stored, values. allocated lists MACs handed out, so a failed create can release them.
func applyMacTypes(ctx context.Context, d *schema.ResourceData, ext clusterclient.Ext, vm, allocHost string, nics []api.VmNetworkAdapter) (allocated []string, err error) {
	for i := range nics {
		mt := strings.ToLower(explicitMacType(d, i))
		if mt == "" || existingNIC(fmt.Sprintf("network_adaptors.%d.mac_type", i), d) {
			continue
		}
		switch mt {
		case "dynamic":
			nics[i].DynamicMacAddress = true
			nics[i].StaticMacAddress = ""
		case "static":
			mac, aerr := ext.AllocateMAC(ctx, allocHost, vm)
			if aerr != nil {
				return allocated, fmt.Errorf("network_adaptors[%d]: %w", i, aerr)
			}
			allocated = append(allocated, mac)
			nics[i].DynamicMacAddress = false
			nics[i].StaticMacAddress = mac
		default:
			return allocated, fmt.Errorf("network_adaptors[%d]: invalid mac_type %q", i, mt)
		}
	}
	return allocated, nil
}

// flattenClusterNics adds the read-back cluster fields to flattened NICs and
// returns the primary NIC's MAC for the top-level mac_address.
func flattenClusterNics(flat []interface{}, nics []api.VmNetworkAdapter) string {
	primary := ""
	for i, n := range nics {
		if i >= len(flat) {
			break
		}
		m, ok := flat[i].(map[string]interface{})
		if !ok {
			continue
		}
		m["mac_type"] = macTypeFromDynamic(n.DynamicMacAddress)
		m["mac_address"] = cluster.ColonMAC(n.StaticMacAddress)
		if i == 0 {
			primary = m["mac_address"].(string)
		}
	}
	return primary
}

// readClusterAttrs fills the cluster-only attributes that need no other
// flattened data: host, clustered, preferred_owners, cluster_priority.
func readClusterAttrs(ctx context.Context, d *schema.ResourceData, ext clusterclient.Ext, name string) error {
	host, found, err := ext.HostOf(ctx, name)
	if err != nil {
		return err
	}
	if found {
		if err := d.Set("host", host); err != nil {
			return err
		}
	}
	g, err := ext.ReadGroup(ctx, name)
	if err != nil {
		return err
	}
	if err := d.Set("clustered", g.Exists); err != nil {
		return err
	}
	owners, prio := []string{}, ""
	if g.Exists {
		owners = upperAll([]string(g.Owners))
		prio = cluster.PriorityName(g.Priority)
	}
	if err := d.Set("preferred_owners", owners); err != nil {
		return err
	}
	return d.Set("cluster_priority", prio)
}

// applyClusterGroup registers the VM role (when wanted) and applies the
// configured preferred owners and priority. force re-applies owners and
// priority even without a change (a freshly added role starts with defaults).
func applyClusterGroup(ctx context.Context, d *schema.ResourceData, ext clusterclient.Ext, name string, create bool) error {
	wantRole := clusteredWanted(d)
	if !wantRole {
		if !create && d.HasChange("clustered") {
			return ext.RemoveRole(ctx, name)
		}
		return nil
	}
	readded := create
	if !create && d.HasChange("clustered") {
		readded = true
	}
	if readded || d.HasChange("preferred_owners") || d.HasChange("cluster_priority") {
		if _, err := ext.EnsureRole(ctx, name); err != nil {
			return fmt.Errorf("adding the cluster role for %s: %w", name, err)
		}
	}
	owners := upperAll(stringList(d.Get("preferred_owners")))
	ownersSet, ok := cfgSet(d, "preferred_owners")
	if !ok {
		ownersSet = len(owners) > 0
	}
	if ownersSet && (readded || d.HasChange("preferred_owners")) {
		if err := ext.SetOwners(ctx, name, owners); err != nil {
			return fmt.Errorf("setting preferred owners for %s: %w", name, err)
		}
	}
	if p, _ := d.Get("cluster_priority").(string); p != "" {
		if set, ok := cfgSet(d, "cluster_priority"); (set || !ok) && (readded || d.HasChange("cluster_priority")) {
			if err := ext.SetPriority(ctx, name, p); err != nil {
				return fmt.Errorf("setting cluster_priority for %s: %w", name, err)
			}
		}
	}
	return nil
}

// processorMode returns compatibility_mode of vm_processor[0] to apply, if it
// is one of the accepted values.
func processorMode(d *schema.ResourceData) string {
	m, _ := d.Get("vm_processor.0.compatibility_mode").(string)
	for _, ok := range cluster.ProcessorModes {
		if m == ok {
			return m
		}
	}
	return ""
}

// suppressWhenOmitted is the DiffSuppressFunc for settings blocks (vm_firmware,
// vm_processor, integration_services): on an existing VM, a block that is
// absent from config means "leave what Hyper-V reports", not "remove it".
// SDKv2 applies a block's DiffSuppressFunc to every key under it. Seen live: a
// config without vm_firmware planned removal of the Gen 2 firmware.
// (Optional+Computed was rejected: an absent block becomes "known after
// apply", so e.g. every migrated Gen 1 VM would diff.)
func suppressWhenOmitted(block string) schema.SchemaDiffSuppressFunc {
	return func(_, _, _ string, d *schema.ResourceData) bool {
		if d.Id() == "" {
			return false
		}
		raw := d.GetRawConfig()
		if raw.IsNull() || !raw.IsKnown() || !raw.Type().IsObjectType() || !raw.Type().HasAttribute(block) {
			return false
		}
		v := raw.GetAttr(block)
		return v.IsNull() || (v.IsKnown() && v.CanIterateElements() && v.LengthInt() == 0)
	}
}

// createOnlyPath is the DiffSuppressFunc for smart_paging_file_path and
// snapshot_file_location: compared (case/separator-insensitively) only when
// creating; on an existing VM a different location is never applied, the
// same rule as `path`.
func createOnlyPath(k, o, n string, d *schema.ResourceData) bool {
	if d != nil && d.Id() != "" {
		return true
	}
	return api.DiffSuppressPath(k, o, n, d)
}

// createOnly suppresses every diff once the resource exists.
func createOnly(_, _, _ string, d *schema.ResourceData) bool {
	return d != nil && d.Id() != ""
}

// existingNIC reports whether key (network_adaptors.N.<attr>) belongs to a NIC
// that already exists on an existing VM. Its MAC settings are create-only: a
// static MAC never changes after creation, so a config that disagrees with
// the VM's real MAC is not applied (seen offline: five VMs whose tfvars MAC
// differs from the VM's, hidden until now by ignore_changes). A NIC added to
// an existing VM still gets its configured MAC.
func existingNIC(key string, d *schema.ResourceData) bool {
	if d == nil || d.Id() == "" {
		return false
	}
	i := strings.Index(key, "network_adaptors.")
	if i < 0 {
		return false
	}
	rest := key[i+len("network_adaptors."):]
	j := strings.Index(rest, ".")
	if j < 0 {
		return false
	}
	o, _ := d.GetChange("network_adaptors." + rest[:j] + ".name")
	return o != nil && o.(string) != ""
}
