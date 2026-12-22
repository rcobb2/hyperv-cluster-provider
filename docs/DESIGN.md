# rcobb2/hyperv: a cluster-aware fork of taliesins/hyperv

Status: agreed 2026-12-03. The fork is being started now.

## Problem

`taliesins/hyperv` reaches **one** Hyper-V host per provider block. On a
failover cluster, VMs move constantly: the cluster's automatic load balancer
is set to `AutoBalancerMode=2` / `AutoBalancerLevel=3`, and failover moves
them too. So every terraform-hyperv environment needs:

- 6 provider aliases and 6 copies of the VM module;
- a pre-plan step that reads live VM ownership and writes
  `vm_host_assignments.auto.tfvars.json`;
- `terraform state mv` whenever a VM has moved.

It also carries long `ignore_changes` lists to hide the provider's spurious
diffs.

## Approach

Fork `taliesins/terraform-provider-hyperv` (MPL-2.0; last release v1.2.1,
March 2024) and make it cluster-aware. The resources keep their **type names**
(`hyperv_machine_instance`, `hyperv_vhd`, ...), so existing state moves over
with no import:

```
terraform state replace-provider registry.terraform.io/taliesins/hyperv registry.terraform.io/rcobb2/hyperv
+ moved { from = module.vm_node_hv_case02["x"]  to = module.vm["x"] }   (x6 hosts)
```

The first plan after migration must show **no changes**.

**Licence.** Upstream files stay MPL-2.0 with their notices. Changes to those files are shared
under MPL-2.0. New files are ours.

**Upstream merges are not a goal** once the quirk fixes land.

## Repo layout

- **Module path:** `github.com/rcobb2/hyperv-cluster-provider`
  (repo to be created; the local dir is still `terraform-provider-hypervcluster`).
- **Upstream code:** `api/`, `api/hyperv-winrm`, `api/winrm-helper`,
  `powershell/`, `internal/provider` (SDKv2).
- **Our framework code:** `internal/fwprovider` for the placement resources
  and data sources (terraform-plugin-framework), and `cluster` for
  the cluster client, node discovery and TLS pinning.
- **`main.go`:** serves both through `terraform-plugin-mux` (tf5muxserver,
  protocol 5).

## Cluster client

`api.Client` (upstream) is the single interface every resource uses. Its
methods are keyed by VM name or VHD path. `ClusterClient` implements it by
routing calls:

| Call | Goes to |
|---|---|
| VM-scoped (`GetVm*`, `CreateOrUpdateVm*`, `DeleteVm*`, status) | The node currently hosting the VM: its cluster group owner, cached per run, with a fallback scan of members by name |
| `CreateVm` | The creation host (see placement) |
| VHD (path on a CSV) | Any reachable member |
| Switch reads | Every member, so a switch missing on one node is an error |

**Transport:** WinRM over HTTPS 5986, NTLM, per-node certificate pinning
(`tls_fingerprints`).

**Discovery:**
- Members come from `Get-ClusterNode` through the seed `endpoints`.
- Cluster cmdlets run without `-Cluster`, on the node's own cluster, so no
  CredSSP or double hop is needed.
- Unreachable nodes are remembered for the run, with a 5s dial timeout:
  hv-node03 drops 5986 traffic.

```hcl
provider "hyperv" {
  endpoints        = ["hv-node02.example.com", "hv-node12.example.com"]
  user             = "..."   # env HYPERV_USER
  password         = "..."   # env HYPERV_PASSWORD
  tls_fingerprints = { ... }
}
```

## Scope: facts in the provider, meaning in the consumer

The provider reports and manages what the cluster **is**: nodes, CSVs, VMs,
disks, roles, owners and rules. One organisation's interpretation stays out:

- sites (which data center each node is in);
- virt-who / RHEL licensing hosts;
- which CSVs may hold VM disks;
- capacity thresholds.

In our setup that layer is a `modules/cluster` Terraform module. It merges the
data sources with site-specific labels and outputs `hosts`, `virt_who_hosts`,
`site_hosts`, `up_hosts`, `vm_volumes` and `vm_volumes_by_free`. It warns
about unlabelled nodes or CSVs, and validates storage roots.

The provider has **no site concept**. Preferred owners are plain host lists,
built by `placement.tf` from `modules/cluster`. Today the cluster has one
site fault domain (`Example-Site`); a later move to two real sites only
changes `modules/cluster`.

## Additions to `hyperv_machine_instance`

- **`preferred_owners`** (host list) and **`host`** (computed, the current
  owner; never a diff).
- **Creation host:** the first preferred owner that is Up and not hosting a
  VM in the same anti-affinity rule. With no preferred owners, a stable hash
  of the name chooses among Up members.
- **Cluster role:** registered on create (`Add-ClusterVirtualMachineRole`);
  removed (`Remove-ClusterGroup -RemoveResources`) before the VM is deleted.
- **`network_adaptors[].mac_type = "static" | "dynamic"`** and computed
  **`mac_address`**. There is no MAC input for new VMs.
  - `static`: at create, picks a free MAC from the **creation host's** pool
    (`Get-VMHost` MacAddressMinimum/Maximum), checks it against the live NICs
    on every member, and sets it as static. It never changes afterwards.
  - `dynamic`: Hyper-V assigns the MAC. It can be empty before first start
    and can change after a restart on another host.
  - The provider never talks to IPAM. Consumers reference `mac_address`.
  - The existing `static_mac_address` / `dynamic_mac_address` stay readable,
    and are deprecated for new configs. Imported/migrated VMs keep their MACs.
- **Processor `compatibility_mode`:** `CommonClusterFeatureSet` /
  `MinimumFeatureSet` (Windows Server 2025). The live cluster mixes Xeon 6338
  and 6430 hosts; 59 VMs are on the restrictive Minimum set and 3 have
  compatibility off.
- **Failover `priority`:** High / Medium / Low / NoAutoStart, on the cluster
  group.
- Already upstream and to be exposed by our module: dynamic memory minimum
  and maximum, automatic stop action, integration services.
  - All 18 dynamic-memory VMs today have the upstream defaults of 512 MB
    minimum and **1 TB maximum**.

## New resources and data sources

| Name | Kind | Notes |
|---|---|---|
| `hyperv_vm_power` | resource | `vm_name`, `state`. VMs are created Off, so power-on can `depends_on` outside things such as the DHCP reservation. |
| `hyperv_vm_role` | resource | Built and live-tested as `hypervcluster_vm_role`; renamed. |
| `hyperv_owner_nodes` | resource | Built and live-tested; renamed. |
| `hyperv_affinity_rule` | resource | Built and live-tested; renamed. |
| `hyperv_nodes` | data | Keyed by short name: `{ name, state, memory_total_bytes, memory_available_bytes, logical_processors }` (a list in the SDKv2 schema, see step 4). |
| `hyperv_csvs` | data | Keyed by last path segment: `{ name, path, state, owner_node, size_bytes, free_bytes }` (a list in the SDKv2 schema, see step 4). |

`hyperv_machine_instance` now covers the cluster role and preferred owners of
the VMs it manages. `hyperv_vm_role` and `hyperv_owner_nodes` are for VMs this
provider does not manage; `hyperv_affinity_rule` stays the way to express
anti-affinity.
| `hyperv_switches` | data | One row per (node, switch): `node`, `name`, `switch_type`, `net_adapter_names`, `embedded_teaming_enabled`, `bandwidth_reservation_mode`, `default_flow_minimum_bandwidth_absolute`, `iov_enabled`; plus per switch name `nodes_missing` (Up members lacking it). Facts only; `modules/cluster` asserts "VM switches exist on every Up node with the same type" (error) and flags reservation drift (warning). Seen live: hv-node04 reserves 5 Gbps vs 2.5 Gbps elsewhere. |
| `hyperv_vms` | data | Framework data source (map keyed by VM name): `{ id, host, state, generation, processor_count, memory_startup_bytes, dynamic_memory, notes, clustered, network_adaptors[{ name, switch_name, mac_address, dynamic_mac_address, vlan_id }], hard_disk_paths }`, plus `unreachable_nodes`; optional `name_regex`. One `Get-VM` script per Up member in parallel; `clustered` from one `Get-ClusterGroup` call. Duplicate name across members is an error. Written from cmdlet docs, not verified live. |
| `hyperv_affinity_rules` | data | Framework data source (map keyed by rule name): `{ rule_type, enabled, soft_anti_affinity, groups }` from `Get-ClusterAffinityRule` on the any-member. Written from cmdlet docs, not verified live. |
| `hyperv_cluster_groups` | data | Framework data source (map keyed by group name): `{ group_type, owner_node, state, priority, preferred_owners }` from `Get-ClusterGroup` + `Get-ClusterOwnerNode` in one script on the any-member; optional `group_type` filter. Written from cmdlet docs, not verified live. |
| `hyperv_vhd` | data | `Get-VHD` facts for a template, e.g. its actual size. Replaces the hand-kept `min_disk_gb`. |

## Quirk fixes (round 1)

**Goal:** terraform-hyperv's VM module needs **no `ignore_changes`**.

**Constraint:** change behaviour, never remove attributes, so migrated state
loads unchanged. Renames and removals come later via deprecation + state
upgraders.

| Quirk | Fix |
|---|---|
| NIC fields never set by config diff (`allow_teaming`, `iov_*`, `vmmq_enabled`, `mandatory_feature_id`, `packet_direct_*`, `resource_pool_name`, `is_legacy`) | Optional + Computed. Unset means accept what Hyper-V reports. |
| MAC format and static/dynamic flip-flop | Normalise; `mac_type` + computed `mac_address`. |
| `path`, `smart_paging_file_path`, `snapshot_file_location` diffs | Compare ignoring case and trailing `\`. |
| `generation` and `notes` diffs | Create-only / read back correctly. |
| Processor NUMA limits diff | Optional + Computed. |
| `hyperv_vhd.source` / `vhd_type` diffs on adopted or cloned disks | `source` is create-only and never compared; `vhd_type` is Optional + Computed. |
| Every call uploads a `.ps1` in chunks, runs it, deletes it; optional scheduled-task "elevated" mode | Inline `-EncodedCommand` (stdin for large scripts); drop elevated mode. |
| TLS is insecure or CA-file only | Per-node certificate pinning. |
| Only CLIXML-unaware error handling | Fail only on non-zero exit or CLIXML `Error` records; warnings are not failures. |

## Known cluster behaviour (verified live)

- `Set-ClusterOwnerNode -Owners ''` clears preferred owners. `@()` and `$null`
  are rejected.
- `Add-ClusterVirtualMachineRole` writes a CLIXML warning for powered-off VMs
  and exits 0.
- Removing a VM's cluster role also removes it from every affinity rule and
  clears its preferred owners.
- hv-node03 has no 5986 listener and drops the traffic.
- `Get-ClusterAffinityRule` and related cmdlets have no `-Cluster` parameter.

## Build order

1. **Fork import.** Merge upstream history with `--allow-unrelated-histories`,
   then:
   - rewrite the module path;
   - move our framework code to `internal/fwprovider`;
   - rename our resources to `hyperv_*`;
   - mux in `main.go`.

   Done when it builds, upstream and our tests pass, and there is no
   behaviour change.
2. **`ClusterClient`** plus discovery, pinning and inline execution.
3. **Quirk fixes**, round 1.
4. **Cluster additions** to `hyperv_machine_instance`, plus `hyperv_vm_power`
   and the data sources.
5. **Live tests on afftest** with new throwaway VMs:
   - create, update, each power-sensitive change;
   - live-migrate then plan (must be empty);
   - destroy, import.
6. **Migrate afftest** with `replace-provider` + `moved` (no changes), then
   the other environments in batches.
7. **Delete the old glue:**
   - `vm_host_assignments`, `reconcile_vm_host_state`,
     `move_legacy_vm_state_to_host`;
   - the MAC preflight and `lib/placement.py` host choice;
   - `add_hypervisor.py`;
   - the per-host aliases and module copies.

## Implementation notes

### Step 1: fork import

- **Provider schema under mux.** `tf5muxserver` (terraform-plugin-mux v0.23.1)
  still requires the provider-level (`provider "hyperv" {}`) schemas of all
  muxed servers to be identical; it does not merge them. The two schemas are
  kept identical by construction:
  - our three attributes (`nodes`, `tls_fingerprints`, `timeout_seconds`) were
    added to the SDKv2 provider schema in `internal/provider/provider.go` as
    Optional and are ignored by the SDKv2 `configure`;
  - the framework provider's `Schema` (`internal/fwprovider/provider.go`) is
    generated from the SDKv2 schema (`provider.New(...)().Schema`: type,
    optional/required, sensitive, markdown description), so the two cannot drift.
    `TestMuxedServer` checks this by building the mux server.
  - Our old `username` attribute is now the upstream `user`; `nodes` is Optional.
- **Framework `Configure`.** It cannot see SDKv2 `DefaultFunc` values, so it
  re-applies the env defaults itself (`HYPERV_USER`, `HYPERV_PASSWORD`,
  `HYPERV_HOST`, `HYPERV_PORT`, `HYPERV_INSECURE`, plus the older
  `TF_VAR_hyperv_*` fallbacks). `nodes` wins; if unset, `host` (or
  `HYPERV_HOST`) is the single seed node. `user`/`password` are the
  credentials, `port` (default 5986), `insecure`, `tls_fingerprints`,
  `timeout_seconds` are used as before. `https = false` is rejected by the
  cluster resources (HTTPS only). Other upstream attributes (kerberos, cert
  paths, `use_ntlm`, ...) are accepted but ignored by the framework side.
- **Layout.** Upstream SDKv2 code stays at `internal/provider`; ours moved to
  `internal/fwprovider` (package `fwprovider`); `cluster` is unchanged.
  Resource names: `hyperv_vm_role`, `hyperv_owner_nodes`, `hyperv_affinity_rule`;
  none collide with upstream's `hyperv_machine_instance`, `hyperv_vhd`,
  `hyperv_network_switch`, `hyperv_iso_image` (data sources: machine_instance,
  vhd, network_switch).
- **Dependencies.** Module path rewritten; `go 1.26.1`; the SDKv2 dependency was
  upgraded (v2.33.0 -> v2.41.1) because the old SDK does not implement the
  protocol 5 server interface required by the current plugin-go.
- **Build files.** `GNUmakefile` was folded into `Makefile` (GNU make would
  otherwise prefer `GNUmakefile`); `testacc` is kept.

### Step 2: ClusterClient, discovery, inline execution

- **Layout.**
  - `api/winrm-helper/executor.go`: `Executor` interface behind
    `RunScriptWithResult`/`RunFireAndForgetScript` (signatures unchanged).
    `legacyExecutor` is the old upload-run-delete path (used when
    `ClientConfig.Executor` is nil, i.e. single-host mode, unchanged).
    `InlineExecutor` is the cluster-mode one.
  - `cluster`: `WinRMRunner.RunInline`, `InlineBootstrap`,
    `ConnError` (transport failure, drives failover/dead-node marking, vs
    `PSError`), `discovery.go` (`Discover`, `ParseMembers`).
  - `clusterclient` (ours, hence not under `api/`): `ClusterClient`,
    inventory, routing helpers, `Setup`. `methods.go` has one explicit method
    per `api.Client` method plus `routingKinds`; `TestEveryMethodRouted`
    reflects over `api.Client` and drives each method through fakes.
  - `internal/provider/config.go`: `ClusterClient()`, used when `nodes` is set.
- **Inline execution.** Command line is
  `powershell.exe -NoProfile -NonInteractive -EncodedCommand <b64 UTF-16LE bootstrap>`;
  the bootstrap reads stdin and runs it as a scriptblock. The rendered script
  travels on stdin via masterzen/winrm `RunWithContextWithInput` (present in
  the pinned version), so there is no upload and no 8191-char limit. Exit != 0
  or CLIXML `Error` records fail; warnings do not. Elevation is not used in
  cluster mode; `script_path` is now Deprecated and ignored there (there was
  no separate elevation attribute: upstream elevated whenever `user` was set).
  Known gap: stdin text encoding for non-ASCII scripts is unverified live.
- **Discovery.** `Get-ClusterNode` (no `-Cluster`) via the first reachable
  seed; FQDN = short name + the first seed FQDN's domain suffix (a seed with
  the same short name is used verbatim). Members without a pin are skipped
  with a warning unless `insecure`. Non-Up members are scanned for inventory
  but never used for creation or "any".
- **Routing as built.**

| Group | Methods | Goes to |
|---|---|---|
| owner | all VM-scoped (DVD, firmware, HDD, integration services, NIC, processor, status, `UpdateVm`) | node hosting the VM; not-found error: rescan once, retry once |
| owner, absent OK | `GetVm` | owner; absent VM gives an empty result, like upstream |
| inventory | `VmExists` | per-run inventory only (no node call) |
| create | `CreateVm` | `Options.CreationNode`, default first reachable Up member; added to cache |
| owner, delete | `DeleteVm` | owner (absent VM is success), then dropped from cache |
| any | VHD, ISO, `RemoteFile*` | sticky "any" member, fails over on connection errors; `CreateOrUpdateVhd` with `sourceVm` goes to that VM's owner |
| pure | `GetNoVmFirmwares` | local, no I/O |
| all, compare | `VMSwitchExists`, `GetVMSwitch` | every reachable member; disagreement is an error listing each node |
| unsupported | Create/Update/DeleteVMSwitch | error "not supported in cluster mode" |

- **Inventory.** One `Get-VM | Select Name, Id` per member in parallel, cached
  name to node for the run; concurrent misses share one scan. Same name on two
  members is a hard error. Absence is only reported if every Up member was
  readable; otherwise an error (the VM might be on the unreadable node).
- **Framework side: shared.** Both halves of the muxed provider call
  `clusterclient.Shared(ConnConfig, runnerFactory)` from Configure and get the
  same lazy `*ClusterClient` for the same effective configuration, so
  discovery, the per-run VM inventory, dead-node memory and the discovery
  warnings exist once per plugin process. The registry key is a SHA-256 over a
  length-prefixed encoding of seeds (ordered, lower-cased), user, SHA-256 of
  the password (never the clear text), port, insecure, pins (sorted, node
  lower-cased, fingerprint normalised) and timeout; unset port/timeout are
  normalised to the runner defaults (5986, 120s). Different provider blocks or
  aliases with different settings get separate instances; entries live for the
  process (`ResetShared` is for tests). The first caller's runner factory
  builds the transport (no host contacted). The framework resources
  (`vm_role`, `owner_nodes`, `affinity_rule`) hold the `*ClusterClient`
  (`fwops.go`): cluster-wide calls run the unchanged `cluster` scripts
  on the sticky any-member (with failover) over the discovered Up members, and
  `vm_role` finds the VM's host from the inventory (falling back to asking the
  members by VM ID). Discovery warnings are taken once per process via
  `TakeWarnings` by whichever half triggers discovery first; the framework CRUD
  methods attach them as warning diagnostics. Without `nodes`, the framework
  side still uses `host` as a single seed (unchanged); the SDKv2 side keeps the
  single-host client and does not use the registry.

### Live smoke test fixes (2026-12-03, read-only against hv-cluster01)

- **Inline stdin is one base64 line read with `ReadLine()`.** WinRM (masterzen
  `RunWithContextWithInput`) never closes stdin, so `ReadToEnd()` hung until
  timeout.
- **Up to 4 connections per node.** With `MaxConnsPerHost: 1`, the long-poll
  Receive could hold the only connection while the stdin Send waited, a
  deadlock that hit about half of runs. After the fix, 15 of 15 runs passed.
- **Members skipped for a missing pin are kept as `Members.Unusable`.** An Up
  unusable member blocks a "VM not found" verdict. Before the fix, a VM on
  hv-node03 (no pin) read as absent, which would have planned a recreate.
- **hv-node03 needs a 5986 listener before any migration.** VMs hosted there
  cannot be read in cluster mode until it has one, and it hosts about 59 VMs.

### Step 3: quirk fixes, round 1

No attribute, block or type was removed or changed, and there is no
SchemaVersion bump: state written by upstream v1.2.1 loads and plans empty.
`internal/provider/quirks_round1_test.go` builds upstream-shaped state and the
module's config (including a 3-NIC case) and asserts an empty diff.

| Attribute | Fix |
|---|---|
| `network_adaptors[*]` `allow_teaming`, `iov_interrupt_moderation`, `iov_weight`, `is_legacy`, `mandatory_feature_id`, `packet_direct_moderation_count`, `packet_direct_moderation_interval`, `vmmq_enabled` | Optional + Computed, Default removed. Applies to every list index. |
| `network_adaptors[*].resource_pool_name` | Optional + Computed, Default removed; `""` and `Primordial` compare equal. |
| `network_adaptors[*].static_mac_address` | Diff suppressed when MACs match ignoring case and `:` `-` `.`. |
| `network_adaptors[*].dynamic_mac_address` | Diff suppressed when the configured static MAC equals the one Hyper-V reports (no flip-flop). Default `true` kept. |
| `path`, `smart_paging_file_path`, `snapshot_file_location` | `api.DiffSuppressPath`: ignore case, `/` vs `\`, trailing separators. `path` keeps its "VM name appended" rule. |
| `generation` | Optional + Computed (Default removed), still ForceNew. Unset on a new VM creates generation 2 (kept in code); unset on an existing VM keeps what Hyper-V reports, so an adopted Gen 1 VM no longer plans a replacement. Read-back was already correct. |
| `notes` | Optional + Computed (Default removed): a note set outside Terraform is kept. Limit of SDKv2: an explicit `notes = ""` is treated as unset. |
| `vm_processor` `maximum_count_per_numa_node`, `maximum_count_per_numa_socket`, `hw_thread_count_per_core`, `reserve` | Optional + Computed, Default removed. |
| `hyperv_vhd.source` | Create-only: every diff suppressed once the disk has an ID. Not ForceNew. |
| `hyperv_vhd.vhd_type` | Optional + Computed, Default removed; create-only like `source` (never converts an existing disk). When unset at create: `Dynamic`, or `Differencing` with `parent_path` (same as before). A mismatch is only logged (`[WARN]`), because SDKv2 `CustomizeDiff` cannot return warnings. |

**Removed schema Defaults** (no behaviour change for new VMs): the schema
Default is gone so existing state never diffs, but the expander
(`api.ExpandNetworkAdapters`, used by create and update) re-applies upstream's
old value in code when the attribute is unknown in the plan, i.e. unset on a
new NIC. Existing NICs keep what Hyper-V reports.

| Attribute | Old Default | New VM, attribute unset |
|---|---|---|
| NIC `allow_teaming` | `On` | `On` (code) |
| NIC `iov_weight` | 100 | 100 (code) |
| NIC `iov_interrupt_moderation` | `Off` | `Off` (code) |
| NIC `is_legacy`, `vmmq_enabled` | false | false (zero value) |
| NIC `packet_direct_moderation_count` / `_interval` | 0 | 0 |
| NIC `resource_pool_name` | `""` | `""` |
| NIC `mandatory_feature_id` | none | none |
| `vm_processor` `hw_thread_count_per_core`, `reserve`, `maximum_count_per_numa_node`, `maximum_count_per_numa_socket` | 0 | 0 (inherit host / dynamic) |
| `generation` | 2 | 2 (code fallback) |
| `notes` | `""` | `""` |
| `hyperv_vhd.vhd_type` | `Dynamic` | `Dynamic` / `Differencing` (code fallback) |

Left alone because zero is not Hyper-V's default (Computed would create them
wrongly) and the module never needed them ignored: NIC `vmq_weight` (100),
`iov_queue_pairs_requested` (1), `ipsec_offload_maximum_security_association`
(512), `vrss_enabled` (true), `vmmq_queue_pairs` (16); processor `maximum` (100)
and `relative_weight` (100). `smart_paging_file_path` and `snapshot_file_location`
keep their Defaults (only a diff suppressor was added).

**Not fixable provider-side:** if config sets a value that differs from what
Hyper-V reports (the module's NUMA `32` / `2`), that is a real diff. The module
must drop those lines.

### Step 4: cluster additions

Everything below applies only in cluster mode (provider `nodes` set, the
client is a `ClusterClient`). In single-host mode the new attributes are
rejected at plan time ("only work in cluster mode") and the new resource and
data sources return the same error. No attribute, block or type was removed or
changed and there is no SchemaVersion bump. Every new attribute is Optional +
Computed (or Computed, or Optional with a diff suppressor, see `preferred_owners`)
and is read back, so state written by upstream v1.2.1 plans empty.
`internal/provider/step4_test.go` has the migration test: upstream-shaped state
with today's module config (`static_mac_address`, `state` set, none of the new
attributes) plans empty, and so does the same state with the config switched to
`mac_type = "static"` / `"dynamic"` with `static_mac_address` and
`dynamic_mac_address` dropped.

- **Layout.**
  - `cluster/ps_step4.go`: the new scripts and parsers (group read,
    priority, MAC pool, NIC MACs, node facts, CSVs, processor mode, VM state, start,
    stop). The owner, role-ensure and role-remove scripts are the ones the
    framework resources already use, not copies.
  - `clusterclient`: `ext.go` (the `Ext` interface that `*ClusterClient`
    implements; single-host clients do not, which is how the SDKv2 side detects
    the mode), `placement.go` (`ChooseNode`, `StableHash`), `macpool.go`
    (`MacAllocator`).
  - `internal/provider`: `machine_instance_cluster.go` (diff handling, CustomizeDiff,
    read/apply helpers), `resource_hyperv_vm_power.go`,
    `data_source_hyperv_nodes.go`, `data_source_hyperv_csvs.go`.
  - Cluster cmdlets run through `Cluster.Any`/`On` with no `-Cluster`.
- **`hyperv_switches`** (data, cluster mode only) follows the same pattern as
  `hyperv_nodes`: `Ext.Switches(names)` queries every Up member in parallel with
  a local `Get-VMSwitch | ForEach-Object { ... }` (no `-Cluster`, no
  `-ComputerName`) and reports per node, unlike `routeSwitchRead`, which merges.
  Outputs are lists (`switches`, `missing`, `unreachable_nodes`). `missing` only
  counts Up, reachable members (Down nodes are not missing anything); Up members
  that could not be queried are in `unreachable_nodes` and raise a warning, so a
  consumer knows `missing` may be incomplete.
- **Creation host.** `ClusterClient.PlanCreation(vm, preferred_owners, avoid_hosts_of)`
  picks the node and pins it for the following `CreateVm` (the `CreationNode`
  hook: `Options.CreationNode` still wins if set, then the pinned node, then the
  same rule with no preferences). Candidates are Up members not marked dead.
  `avoid_hosts_of` peers are located through the per-run inventory; a peer that
  does not exist is ignored, a peer whose location cannot be established safely
  (an Up member could not be read) is an error. Rule:
  1. the first `preferred_owners` entry (case-insensitive) that is a candidate
     and not hosting an avoided VM;
  2. otherwise the **name hash** over the candidates not hosting an avoided VM:
     FNV-1a 32-bit of the lower-cased VM name, modulo the number of such
     candidates, with the candidates sorted by upper-case short name (so the
     result does not depend on discovery order or name case). A VM whose
     preferred owners are all unavailable also falls to this rule;
  3. if every candidate hosts an avoided VM: the first preferred entry that is a
     candidate, else the first candidate in member order, with a `[WARN]` log.
- **Cluster role.** After the VM is created and configured (and before any
  power-on) `EnsureRole` runs the vm_role ensure script on the node that hosts
  the VM (`Add-ClusterVirtualMachineRole -VMId -Name`; a CLIXML warning with exit
  0 is success), then preferred owners and priority are applied. Delete runs
  `Remove-ClusterGroup -RemoveResources -Force` (if the group exists) first,
  then upstream's power-off and delete. `clustered` (Optional + Computed bool):
  unset behaves as true; Read sets it from the group's existence; when the state
  says false and config does not set it, CustomizeDiff plans `false -> true`
  so Update re-adds the role (and re-applies configured owners and priority,
  since a new group starts with defaults). `clustered = false` does not register,
  and removes an existing role; it conflicts with `preferred_owners` and
  `cluster_priority`. State from before the attribute existed (no value) plans
  nothing.
- **`preferred_owners`** is an Optional list, deliberately not Computed: SDKv2
  plans a "known after apply" count for a Computed list that is absent from
  state, which would break the empty first plan. Instead the cluster's owners are
  read back (upper case), and a list-level suppressor hides all diffs while the
  config leaves the attribute unset (not managed) and compares elements
  case-insensitively. Order matters; an explicit `[]` is a config value and
  clears the owners (`Set-ClusterOwnerNode -Owners ''`). `avoid_hosts_of` is
  create-only: every diff is suppressed once the VM exists.
- **`host`** is Computed only, set from the inventory on every Read; it can never
  diff. **`cluster_priority`** is Optional + Computed: High/Medium/Low/NoAutoStart
  = 3000/2000/1000/0; a group with another value reads back as "".
- **`vm_processor.compatibility_mode`** is Optional + Computed. It is applied with
  `Set-VMProcessor -CompatibilityForMigrationMode` right after upstream's processor
  call (which resets the legacy flags), whenever the `vm_processor` block changed;
  the block change already forces the VM Off through upstream's
  `hasChangesThatRequireVmToBeOff`. Read uses `Get-VMProcessor` (empty when the
  property does not exist). It is a separate owner-run script, not a change to the
  upstream `CreateOrUpdateVmProcessors` signature.
- **`state`** is now Optional + Computed with no schema Default.
  - Cluster mode, unset: created Off, power never managed; Read reports the
    current state. An update that has to stop the VM puts it back the way it
    was (restarts it if it was Running).
  - Single-host mode, unset: still `Running` (applied in code at create, and
    CustomizeDiff plans `Running` for an unset value, so plans are as before).
- **MAC allocation** (`mac_type = "static"`).
  - Scan: `Get-VM | Get-VMNetworkAdapter` on every Up member in parallel, once
    per provider run; the MACs are cached with those handed out in the run, under
    a mutex (concurrent creates in one apply cannot collide). If any Up member
    cannot be scanned (connection failure, or skipped for a missing pin) the
    allocation is an error and is retried on the next call.
  - Pool: `Get-VMHost` `MacAddressMinimum`..`MacAddressMaximum` of the creation
    host (the host the VM is on, for an update), cached per node.
  - Pick: start at `Min + StableHash(vm name) mod size` and walk forward, wrapping
    once, to the first MAC that is neither scanned nor allocated. The hash start
    spreads allocations so they rarely sit where Hyper-V's own sequential dynamic
    allocator will walk next. `mac_type` only applies to a NIC
    when it is created (see "Create-only identity"): an existing NIC keeps its
    type and MAC whatever config says; a static NIC added to an existing VM
    allocates from the current host's pool. MACs are set in the same NIC call as the rest of
    the NIC. A failed create releases its allocations.
  - Read: `mac_type` from `DynamicMacAddressEnabled`, `mac_address` the current MAC
    as `XX:XX:XX:XX:XX:XX` ("" for 000000000000); the top-level `mac_address` is
    NIC 0.
- **`mac_type` vs the legacy attributes.** `mac_type` set together with a
  non-empty `static_mac_address` is a plan error, as is a `dynamic_mac_address`
  that contradicts it. `static_mac_address` is Deprecated. When `mac_type` is
  set in config, `dynamic_mac_address` is derived from it and never diffs. The
  suppressor on `mac_type` treats state without the attribute as the type implied
  by the stored `dynamic_mac_address`, which is what makes the
  `static_mac_address` to `mac_type = "static"` switch a no-op. Whether config sets
  `mac_type` is read from the raw config (`GetRawConfig`), since the attribute is
  Computed.
- **`hyperv_vm_power`:** `vm_name` (ForceNew), `state` Running|Off,
  `shutdown_timeout_seconds` (default 300). Running: `Start-VM` on the owner. Off:
  `Stop-VM -Force` (guest shutdown) run in a runspace with a bounded wait, then
  `Stop-VM -TurnOff -Force` if the VM is not Off after the timeout; the provider's
  `timeout_seconds` should exceed the shutdown timeout. Read reports the actual
  state (drift plans an update) and drops the resource if the VM is gone. Delete
  does not change the VM's power state.
- **Data sources.** SDKv2 cannot express a map of objects, so `hyperv_nodes`
  returns `nodes` (a list sorted by name) and `hyperv_csvs` returns `csvs` (a list,
  with an extra `key` = last path segment); consumers build the maps with a `for`
  expression. `hyperv_nodes`: `Get-ClusterNode` for membership and state,
  `Get-VMHost` (memory, logical processors) and CIM `Win32_OperatingSystem` (free
  memory) per Up member; members that are Down, unpinned or unreachable are still
  listed with zero capacity and a warning diagnostic.
- **Default creation host changed.** With no placement input the creation node is
  now the name hash (step 2 chose the first Up member); `TestDefaultCreationNode...`
  was updated.
- **Not verified live.** The stop runspace, the `Set-VMProcessor
  -CompatibilityForMigrationMode` read/write, `Get-VMHost` MAC pool fields and the
  CIM memory query are written from the cmdlet documentation and covered only by
  script-level fakes.

### Round 2: no IP wait in Read; lazy connect → offline `plan -refresh=false`

- **Read never waits for IPs.** Upstream passed `wait_for_ips` into the NIC read
  and ran `WaitForVmNetworkAdaptersIps` in Read, so a running VM that never
  reports an IP (e.g. PXE-booting) blocked every plan/refresh until the timeout.
  `hyperv_machine_instance` and the data source now take one NIC snapshot in
  Read: no wait call at all. The `wait_for_ips` flags are still copied from
  config/state onto the NICs (state compatibility, no diff); the attributes and
  `wait_for_ips_timeout`/`_poll_period` stay (Description text only changed).
  The wait runs only at the end of Create and Update (`waitForIpsAfterApply`),
  and only if some NIC sets `wait_for_ips`. Read does not wait for state either
  (`wait_for_state_*` is used only by `UpdateVmStatus` in Create/Update/Delete).
- **Lazy connect.** `provider Configure` only validates (https, credentials,
  pin format) and builds the runner and a `ClusterClient` via
  `clusterclient.NewLazy`; no host is contacted. The first call that needs a host
  (`ready(ctx)`, `sync.Once`) runs discovery + per-member client setup; its error
  is cached and returned (`cluster discovery: ...`) to every later caller. Pure
  `GetNoVmFirmwares` no longer touches a member. Discovery runs detached from the
  first caller's cancellation, since its result is shared.
- **Warnings.** Discovery warnings (unpinned member skipped, ...) are logged at
  WARN and kept; every resource/data-source CRUD function is wrapped
  (`surfaceDiscoveryWarnings`) to attach them once, as warning diagnostics, to
  the operation that triggered discovery. Config-only warnings (ignored
  `script_path` etc.) still appear at configure. The framework provider's
  `cluster.Cluster` never connected at configure (it is built from the node list).
- **Plan path.** CustomizeDiff and the DiffSuppress functions only look at the
  client's type (`clusterExt`), never call it; `PlanCreation` stays in Create.
  The fwprovider resources have no `ModifyPlan`. Tests with a runner that fails
  on any call cover configure, the machine_instance diff against existing state,
  and the placement resources' plan requests.

### Facts data sources (framework)

`hyperv_vms`, `hyperv_affinity_rules` and `hyperv_cluster_groups` are
terraform-plugin-framework data sources (`internal/fwprovider/datasources.go`)
so they can return maps keyed by name, which SDKv2 cannot. They use the shared
lazy `*ClusterClient` (`clusterclient/discovery_facts.go`) and attach
discovery warnings with `TakeWarnings` like the framework resources.

- Protocol 5 (tf5muxserver) has no nested attributes, so each map is a plain
  attribute with an object element type.
- Scripts are in `cluster/ps_discovery.go`, written from the cmdlet
  documentation, **not verified live**; lists are emitted with
  `ConvertTo-Json -InputObject` and the parsers also accept a bare object or
  string (the pipeline flattening of one-element arrays).
- `hyperv_vms`: one `Get-VM` script per Up member in parallel; a member that
  cannot be queried (connection failure or no pin) is in `unreachable_nodes`
  and raises a warning. The same name on two members is an error, as in the
  inventory. `clustered` comes from one `Get-ClusterGroup` call (VirtualMachine
  groups, matched on the VM resource's `VmId`, else on the group name).
  `vlan_id` is the access VLAN (0 otherwise). `name_regex` is applied
  provider-side after the duplicate check.
- Ordering: map keys by name; `groups` of a rule sorted; `preferred_owners`
  keeps cluster order; NICs and disks keep Hyper-V order;
  `unreachable_nodes` sorted.

### Create-only identity (offline migration check, 2026-12-03)

On an existing VM these never plan a change. Changing one is an explicit
rebuild with `terraform apply -replace=...`:

- **Storage locations:** `path`, `smart_paging_file_path`,
  `snapshot_file_location`. Adopted VMs live elsewhere than the module
  computes; dc03 planned a REPLACE once `ignore_changes` was dropped.
- **`generation`:** app03 is Gen 1 while its config says 2, which
  planned a REPLACE.
- **MAC settings of an existing NIC** (`static_mac_address`,
  `dynamic_mac_address`). Five VMs' tfvars MACs differ from the VM's real MAC:
  app02, app05, jumpbox01, app04 and
  smtp02 (the last with a VMware MAC). Applying the config would
  have re-MAC'd live VMs. A NIC added to an existing VM still gets its
  configured MAC.
- **`mac_type` of an existing NIC** (2026-12-04, B2 offline check): about 17
  adopted VMs have a MAC in tfvars but a *dynamic* NIC. `mac_type = "static"`
  would have converted them, which needs the VM Off and allocates a new MAC.
  The type is now create-only too, at plan time (suppressor) and at apply
  (`applyMacTypes` skips existing NICs, so an unrelated update cannot do it).
- **`name`:** compared case-insensitively.

Also: `mandatory_feature_id` reads back as an empty set, not nil.

### Releases and installation

- **Build:** GoReleaser (`.goreleaser.yml`) builds Linux, macOS and Windows,
  amd64 and arm64, as `terraform-provider-hyperv_<version>_<os>_<arch>.zip`
  with the binary named `terraform-provider-hyperv_v<version>`. There is no GPG
  signing: that is only required by the public registry, which we do not use.
  `make release-snapshot` builds locally into `dist/`.
- **Mirror:** `cmd/mkmirror` (`make mirror MIRROR=<dir>`) copies the zips into
  `<dir>/registry.terraform.io/rcobb2/hyperv/` and writes `index.json` plus
  `<version>.json` with each zip's `zh:` hash. Earlier versions stay listed. The
  same directory works as:
  - a **filesystem mirror** (packed layout), e.g. on CI runners;
  - a **network mirror** once served over HTTPS (`network_mirror { url = ... }`).
  Verified locally: `terraform init` installs `rcobb2/hyperv` from the
  filesystem mirror and records its hash in the lock file. The network-mirror
  JSON follows the documented protocol but has not been served over HTTPS yet.
- **Client config** (`~/.terraformrc` or `TF_CLI_CONFIG_FILE`):

  ```hcl
  provider_installation {
    filesystem_mirror {            # or: network_mirror { url = "https://<host>/" }
      path    = "/path/to/mirror"
      include = ["registry.terraform.io/rcobb2/hyperv"]
    }
    direct { exclude = ["registry.terraform.io/rcobb2/hyperv"] }
  }
  ```
- **Open:** `.github/workflows/release.yml` is still upstream's (GPG, old Go,
  `master`); it is replaced once the GitHub repo exists, together with the
  choice of where the network mirror is hosted.

### Safe delete

Destroying a VM and its disks no longer needs a module-side power-off
workaround. The module already orders VM before disks (the VM references the
VHD paths); the provider now makes each step safe on its own:

- **VM delete** (`safeDeleteVm`): cluster role removed first (cluster mode), then
  power off, then `Remove-VM`, then a bounded wait until the VM is no longer
  found. Cluster mode uses `Ext.StopVM` (graceful `Stop-VM` in a runspace,
  `Stop-VM -TurnOff -Force` after the `wait_for_state_timeout`) and checks the VM
  is Off afterwards. Single-host mode keeps upstream's `UpdateVmStatus(Off)`; if
  it fails or leaves the VM not Off, `ClientConfig.TurnOffVm` (`Stop-VM
  -TurnOff`, reached through the optional `turnOffer` interface, so `api.Client`
  is unchanged) runs. The wait polls `VmExists` every `wait_for_state_poll_period`
  for at most `wait_for_state_timeout`; a failed lookup is an error, never "gone".
- **VHD delete, guard:** `Ext.VhdAttachments` runs `Get-VM | Get-VMHardDiskDrive`
  (path compared case-insensitively, `/` = `\`) on every Up member in parallel;
  an Up member that cannot be read (failed call, dead earlier in the run, skipped
  for a missing pin) is an error. Any attachment refuses the delete with the VM,
  node and state in the message; a disk attached to an Off VM is refused too
  (that VM still exists, so something is wrong). The api delete script repeats
  the check for the host it runs on, which is the whole guard in single-host mode.
  Not covered: a disk only referenced as the parent of an attached differencing
  disk or checkpoint.
- **VHD delete, removal:** only the disk's own file and its checkpoint files
  `<base>_<GUID>.avhd(x)`, matched on the full file name, case-insensitive
  (`VhdFileNamePattern`). Upstream's prefix match on the base name would also
  remove `web01-data.vhdx` (or `web01.iso`) when deleting `web01.vhdx`; a
  looser `<base>_*` rule would remove `web01_data.vhdx`, hence the GUID. A
  sharing violation (HResult 0x80070020, "being used by another process") is
  retried with 1s doubling to 8s backoff for up to 60s, since vmwp can release
  the handle just after `Remove-VM`. A missing file or directory is success. The
  resource's default delete timeout went from 1 to 3 minutes to fit the retry.
- **VHD `reset_disk_identifier`** (create-only, default false, diff suppressed
  once the disk has an ID, never ForceNew; read and import leave it alone). Port
  of terraform-hyperv's `scripts/reset_disk_id.py`: after create/clone/resize,
  `Set-VHD -Path <path> -ResetDiskIdentifier -Force` via `ResetVhdDiskIdentifier`
  (routed like other VHD calls: the sticky "any" member that created the disk).
  Refused when the disk is attached to a VM: cluster mode reuses
  `Ext.VhdAttachments` (every Up member, an unreadable one is an error), and the
  api script repeats the check (plus `Get-VHD .Attached`) on its host, which is
  the whole guard in single-host mode. Like the Python script it does not look
  for differencing children. The ID is set as soon as the disk exists (before
  resize and reset), so a failed reset taints the disk instead of orphaning it.
  The cmdlet behaviour is written from the documentation, not verified live.
- **Not verified live:** the stop/turn-off runspace path (already listed under
  step 4), `Stop-VM -TurnOff` on a VM that ignores the shutdown, the sharing
  violation HResult/message match, and `Get-VMHardDiskDrive` path formats on a
  CSV; all are written from the cmdlet documentation and covered by rendered-script
  and fake-client tests only.

### Exported packages for the `iac` CLI

`cluster` (WinRM runner with per-node pinning, inline execution, discovery,
PowerShell scripts and parsers) and `clusterclient` (routing, inventory, MAC
scan/pool, facts) moved out of `internal/` so terraform-hyperv's `iac` CLI
uses the same transport and scripts as the provider instead of a second
WinRM implementation. They are not a stable public API: `iac` is the only
other consumer and is versioned together with the provider.

### Rubrik VM lookup (`hyperv_rubrik_vm`)

SLA assignment uses Rubrik's own provider (`rubrikinc/polaris`:
`polaris_sla_domain` + `polaris_sla_domain_assignment` with `object_ids`).
Polaris has no Hyper-V VM lookup and cannot trigger the host rescan a
brand-new VM needs, so this provider adds exactly those two facts and nothing
else; the SLA choice stays in the consumer.

- `rubrik/` (exported, like `cluster/`) is a small RSC GraphQL client ported
  from terraform-hyperv's `internal/rubrik` (the AssignSLA, SLA-list and
  tfvars-policy parts stay behind). The queries are written from
  `scripts/rubrik_assign_sla.py`; they are **not verified live from Go**, and
  RSC's VM node exposes no host field there, so duplicate names are an error
  rather than disambiguated by `host`.
- Framework data source `internal/fwprovider/datasource_rubrik_vm.go`.
  Credentials are the Polaris service-account JSON: provider attribute
  `rubrik_credentials` (content or path; defined once in the SDKv2 schema and
  mirrored to the framework side) over `RUBRIK_POLARIS_SERVICEACCOUNT_CREDENTIALS`
  over `RUBRIK_POLARIS_SERVICEACCOUNT_FILE` (the env-var order between content and
  file is assumed; Polaris resolves it inside its SDK). Configure stays offline;
  credentials are resolved at read time. The data source reaches the provider
  attribute through `dataSourceData`, which wraps the shared `ClusterClient`.
- One `rubrik.Client` per service account per process (`rubrik.Shared`); the
  token is exchanged once under a mutex, so parallel reads share it.
- Poll with 5s→60s backoff after one `refreshHypervServer`; the refresh job's
  own completion is not polled (it needs the owning CDM cluster UUID).
