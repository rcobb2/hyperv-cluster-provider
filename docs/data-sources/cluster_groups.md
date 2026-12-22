---
page_title: "hyperv_cluster_groups Data Source - terraform-provider-hyperv"
subcategory: ""
description: |-
  Cluster groups (roles), keyed by group name, with their preferred owners (cluster mode only).
---

# hyperv_cluster_groups (Data Source)

Cluster groups (roles), keyed by group name (cluster mode only), read with
`Get-ClusterGroup` and `Get-ClusterOwnerNode` on any Up member, in one call.

## Example Usage

```terraform
data "hyperv_cluster_groups" "vms" {
  group_type = "VirtualMachine"
}

# VMs whose current owner is not their first preferred owner
output "off_preferred" {
  value = [
    for n, g in data.hyperv_cluster_groups.vms.groups : n
    if length(g.preferred_owners) > 0 && g.owner_node != g.preferred_owners[0]
  ]
}
```

## Schema

### Optional

- `group_type` (String) Only groups of this type (case-insensitive), e.g. `VirtualMachine`.

### Read-Only

- `groups` (Map of Object) Groups keyed by name:
  - `group_type` (String) E.g. `VirtualMachine`, `ClusterStorage`, `AvailableStorage`.
  - `owner_node` (String) Current owner, upper-case short name.
  - `state` (String) `Online`, `Offline`, `Failed`, `PartialOnline`, ...
  - `priority` (Number) Failover priority: 3000 High, 2000 Medium, 1000 Low, 0 NoAutoStart.
  - `preferred_owners` (List of String) Preferred owners, upper case, in cluster order.
