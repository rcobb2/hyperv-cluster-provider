# Example: three VMs in one anti-affinity group with site-split preferred owners.
# All IDs below are placeholders.
terraform {
  required_providers {
    hyperv = {
      source = "registry.terraform.io/rcobb2/hyperv"
    }
  }
}

variable "hyperv_user" {
  type = string
}
variable "hyperv_password" {
  type      = string
  sensitive = true
}

provider "hyperv" {
  nodes    = ["hv-node02.example.com", "hv-node01.example.com", "hv-node11.example.com"]
  user     = var.hyperv_user # e.g. EXAMPLE\svc-hyperv (or env HYPERV_USER)
  password = var.hyperv_password

  # sha256 of each node's leaf certificate DER, lowercase hex. Placeholder values.
  tls_fingerprints = {
    "hv-node02.example.com" = "0000000000000000000000000000000000000000000000000000000000000000"
    "hv-node01.example.com" = "1111111111111111111111111111111111111111111111111111111111111111"
    "hv-node11.example.com" = "2222222222222222222222222222222222222222222222222222222222222222"
  }
}

locals {
  vms = {
    afftest01 = { id = "00000000-0000-0000-0000-000000000001", owners = ["HV-NODE02", "HV-NODE01"] }
    afftest02 = { id = "00000000-0000-0000-0000-000000000002", owners = ["HV-NODE11", "HV-NODE12"] }
    afftest03 = { id = "00000000-0000-0000-0000-000000000003", owners = ["HV-NODE01", "HV-NODE02"] }
  }
}

resource "hyperv_vm_role" "vm" {
  for_each = local.vms
  vm_name  = each.key
  vm_id    = each.value.id # in real use: the Hyper-V VM's id attribute
}

resource "hyperv_owner_nodes" "vm" {
  for_each = local.vms
  group    = hyperv_vm_role.vm[each.key].id
  owners   = each.value.owners
}

resource "hyperv_affinity_rule" "split" {
  name               = "tf-afftest-split"
  rule_type          = "DifferentNode"
  soft_anti_affinity = true
  enabled            = true
  groups             = [for r in hyperv_vm_role.vm : r.id]
}
