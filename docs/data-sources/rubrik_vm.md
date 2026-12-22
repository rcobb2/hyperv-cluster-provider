---
page_title: "hyperv_rubrik_vm Data Source - terraform-provider-hyperv"
subcategory: ""
description: |-
  A Hyper-V VM's Rubrik Security Cloud object ID, rescanning the VM's host first when RSC has not discovered it yet.
---

# hyperv_rubrik_vm (Data Source)

Looks a Hyper-V VM up in Rubrik Security Cloud (RSC) and returns its object
ID, so Rubrik's own provider can assign an SLA to it. The Polaris/RSC provider
(`rubrikinc/polaris`) cannot look up a Hyper-V VM's object ID and cannot
trigger the host rescan a brand-new VM needs; this data source does exactly
that and nothing else. Which SLA a VM gets stays in your configuration.

Reads `hypervVirtualMachines(filter: [{field: NAME_EXACT_MATCH, ...}])`. The
match is exact and case-insensitive; more than one match is an error. When the
VM is not found and `refresh_if_missing` is true, the Hyper-V server in
`hypervServersPaginated` matching `host` (short name or FQDN, either side,
case-insensitive) gets `refreshHypervServer`, and the lookup is repeated with
backoff (5s doubling to 60s) until the VM appears or `timeout` passes. Without
`host` there is nothing to rescan and a missing VM is an error immediately.

A data source that reads a VM created in the same apply (for instance one that
references `hyperv_machine_instance.x.host`) is evaluated **at apply time**,
after the VM exists, so a single apply can create the VM, wait for RSC to
discover it and assign the SLA.

The RSC GraphQL queries are ported from `scripts/rubrik_assign_sla.py` and have
not been verified live from Go.

## Credentials

The same service-account JSON the Polaris provider takes
(`client_id`, `client_secret`, `name`, `access_token_uri`); the RSC base URL is
derived from `access_token_uri` (`https://<tenant>.my.rubrik.com/api/client_token`
→ `https://<tenant>.my.rubrik.com`). In order of precedence:

1. the provider's `rubrik_credentials` attribute (the JSON content, or a path to the JSON file),
2. `RUBRIK_POLARIS_SERVICEACCOUNT_CREDENTIALS` (the JSON content),
3. `RUBRIK_POLARIS_SERVICEACCOUNT_FILE` (path to the JSON file).

Credentials are only needed when this data source is used: configuring the
provider never touches Rubrik, and missing credentials fail the read. One
token exchange is made per run, however many VMs are read in parallel.

## Example Usage

```terraform
provider "hyperv" {
  nodes = ["hv-node02.example.com"]
  # ...
  # rubrik_credentials = file("rsc-service-account.json") # or the RUBRIK_POLARIS_* env vars
}

provider "polaris" {} # reads the same RUBRIK_POLARIS_SERVICEACCOUNT_* variables

locals {
  # VM name -> SLA domain name; null means do not protect
  vm_sla = {
    web01 = "Gold"
    web02 = "Gold"
    db01  = "Silver"
    scratch01 = null
  }
  slas = toset([for sla in values(local.vm_sla) : sla if sla != null])
}

data "hyperv_rubrik_vm" "vm" {
  for_each = local.vm_sla

  name = each.key
  host = hyperv_machine_instance.vm[each.key].host # rescans this node if RSC has not seen the VM yet
  # refresh_if_missing = true
  # timeout            = "10m"
}

data "polaris_sla_domain" "sla" {
  for_each = local.slas
  name     = each.key
}

# One assignment per SLA, covering every VM that uses it.
resource "polaris_sla_domain_assignment" "sla" {
  for_each = local.slas

  sla_domain_id = data.polaris_sla_domain.sla[each.key].id
  object_ids    = [for vm, sla in local.vm_sla : data.hyperv_rubrik_vm.vm[vm].id if sla == each.key]
}

# VMs that must not be protected.
resource "polaris_sla_domain_assignment" "unprotected" {
  assignment_type = "doNotProtect"
  object_ids      = [for vm, sla in local.vm_sla : data.hyperv_rubrik_vm.vm[vm].id if sla == null]
}
```

## Schema

### Required

- `name` (String) The Hyper-V VM name, matched exactly and case-insensitively.

### Optional

- `host` (String) The VM's current node, short name or FQDN (for example `hyperv_machine_instance.host`). The Hyper-V server RSC rescans when the VM is not yet visible.
- `refresh_if_missing` (Boolean) Rescan `host` in RSC and wait when the VM is not found. Defaults to `true`.
- `timeout` (String) How long to wait for the VM to appear after the rescan, as a duration string. Defaults to `"10m"`.

### Read-Only

- `id` (String) The RSC object ID (UUID) of the VM.
- `rsc_name` (String) The VM's name as RSC reports it.
- `effective_sla_domain_id` (String) ID of the SLA domain currently effective for the VM; empty when none.
- `effective_sla_domain_name` (String) Name of that SLA domain; empty when none.
- `sla_assignment` (String) How the effective SLA reaches the VM, as RSC reports it (`Direct`, `Derived`, `Unassigned`).
