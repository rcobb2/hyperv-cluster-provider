---
page_title: "hyperv_vms Data Source - terraform-provider-hyperv"
subcategory: ""
description: |-
  Every VM on every Up cluster member, keyed by VM name (cluster mode only).
---

# hyperv_vms (Data Source)

Every VM on every Up cluster member, keyed by VM name (cluster mode only). Each
member is queried in parallel with `Get-VM`, `Get-VMNetworkAdapter` and
`Get-VMHardDiskDrive`. Facts only: what a VM is for belongs in the consumer.

The same VM name on two members is an error. Up members that cannot be queried
are listed in `unreachable_nodes` and raise a warning, because `vms` may then be
incomplete.

## Example Usage

```terraform
data "hyperv_vms" "all" {}

locals {
  managed = [for k, v in var.vms : lower(k)]
}

# VMs on the cluster that Terraform does not manage
output "unmanaged_vms" {
  value = [for n, v in data.hyperv_vms.all.vms : n if !contains(local.managed, lower(n))]
}

# Only some VMs
data "hyperv_vms" "web" {
  name_regex = "^web"
}
```

## Schema

### Optional

- `name_regex` (String) Go regular expression; only VMs whose name matches (unanchored) are returned.

### Read-Only

- `vms` (Map of Object) VMs keyed by name:
  - `id` (String) Hyper-V VM GUID, lower case.
  - `host` (String) Short name of the hosting node, upper case.
  - `state` (String) Power state (`Running`, `Off`, `Saved`, `Paused`, ...).
  - `generation` (Number)
  - `processor_count` (Number)
  - `memory_startup_bytes` (Number)
  - `dynamic_memory` (Boolean)
  - `notes` (String)
  - `clustered` (Boolean) The VM has a cluster group of type `VirtualMachine` (matched on the group's VM resource `VmId`, or on the group name when no `VmId` is available).
  - `network_adaptors` (List of Object, Hyper-V order):
    - `name` (String)
    - `switch_name` (String)
    - `mac_address` (String) `XX:XX:XX:XX:XX:XX`, empty until a dynamic MAC is assigned.
    - `dynamic_mac_address` (Boolean)
    - `vlan_id` (Number) Access VLAN id; 0 when untagged or not in access mode.
  - `hard_disk_paths` (List of String) Attached virtual hard disk paths, in controller order.
- `unreachable_nodes` (List of String) Up members that could not be queried (upper-case short names, sorted).
