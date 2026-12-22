---
page_title: "hyperv_affinity_rules Data Source - terraform-provider-hyperv"
subcategory: ""
description: |-
  Every cluster affinity rule, keyed by rule name (cluster mode only).
---

# hyperv_affinity_rules (Data Source)

Every cluster affinity rule, keyed by rule name (cluster mode only), read with
`Get-ClusterAffinityRule` on any Up member. Includes rules this provider does
not manage; see the `hyperv_affinity_rule` resource for managing one.

## Example Usage

```terraform
data "hyperv_affinity_rules" "all" {}

# Groups that are in at least one enabled anti-affinity rule
output "anti_affinity_groups" {
  value = sort(distinct(flatten([
    for n, r in data.hyperv_affinity_rules.all.rules : r.groups
    if r.enabled && r.rule_type == "DifferentNode"
  ])))
}
```

## Schema

### Read-Only

- `rules` (Map of Object) Rules keyed by name:
  - `rule_type` (String) `DifferentNode`, `SameNode`, `DifferentFaultDomain` or `SameFaultDomain`.
  - `enabled` (Boolean)
  - `soft_anti_affinity` (Boolean)
  - `groups` (List of String) Cluster group names, sorted.
