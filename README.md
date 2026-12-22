# rcobb2/hyperv

A cluster-aware fork of
[taliesins/terraform-provider-hyperv](https://github.com/taliesins/terraform-provider-hyperv).
It adds Hyper-V failover-cluster placement (`hyperv_vm_role`,
`hyperv_owner_nodes`, `hyperv_affinity_rule`) next to the upstream resources,
served together through `terraform-plugin-mux`. Provider address:
`registry.terraform.io/rcobb2/hyperv`.

- Design and build plan: [docs/DESIGN.md](docs/DESIGN.md).
- Licence: MPL-2.0 (see [LICENSE](LICENSE)); upstream files keep their notices.
- Credit: the SDKv2 provider, `api/` and `powershell/` are Taliesin Sisson's
  upstream work.
- Build: `make build`, `make test`, `make install-dev`.
- Notes on the cluster resources are at the end of this file.
- Built and run in production by Ross Cobb (@rcobb2) for a six-node Hyper-V
  failover cluster managed with Terraform.

---

HyperV Terraform Provider
=========================

#This is beta code. Working on adding acceptance tests so that I can mark it as release quality.

- [Website](https://github.com/taliesins/terraform-provider-hyperv)
- [Releases](https://github.com/taliesins/terraform-provider-hyperv/releases)
- [Documentation](https://registry.terraform.io/providers/taliesins/hyperv/latest/docs)
- [Issues](https://github.com/taliesins/terraform-provider-hyperv/issues)

![Hashi Logo](https://cdn.rawgit.com/taliesins/terraform-provider-hyperv/master/website/logo-hashicorp.svg "Hashi Logo")
![Windows Server Logo](https://cdn.rawgit.com/taliesins/terraform-provider-hyperv/master/website/windows-server-2016-logo.svg "Windows Server Logo")

Features
------------
- Remote scheduled task powershell runner does not run into issues with escaping variables or escaping between the different scripting layers.
- Changed Winrmcp to use Powershell commands directly rather than using base64 encoded strings as we want to prevent Powershell progress leaking.
- Changed Winrmcp to return path of files on remote box as the location of $env:temp can change in Powershell depending on the session instance.
- Runs all HyperV commands remotely i.e. so the provider can run on a linux machine and connect remotely to a windows machine running HyperV.
- Almost all functionality of Powershell HyperV commandlets for the resources is exposed via Terraform resources.
- Resource - Network Switch
- Resource - VHD
- Resource - Virtual Machine Instance
  - Network adaptors
  - Hard drives
  - Dvd drives

Requirements
------------

-	[Terraform](https://www.terraform.io/downloads.html) 1.29.x
-	[Go](https://golang.org/doc/install) 1.19 (to build the provider plugin)
-   Connectivity and credentials to a server running HyperV on Windows 10, Windows Server 2016 or newer

Setting up server for Provider usage
------------------------------------

- Install HyperV `Enable-WindowsOptionalFeature -Online -FeatureName:Microsoft-Hyper-V -All`
- Enable WinRM with negotiate authentication support
```
Enable-PSRemoting -SkipNetworkProfileCheck -Force

Set-WSManInstance WinRM/Config/WinRS -ValueSet @{MaxMemoryPerShellMB = 1024}
Set-WSManInstance WinRM/Config -ValueSet @{MaxTimeoutms=1800000}
Set-WSManInstance WinRM/Config/Client -ValueSet @{TrustedHosts="*"}
Set-WSManInstance WinRM/Config/Service/Auth -ValueSet @{Negotiate = $true}
```
- WinRM allow HTTPS
```
#Create CA certificate
$rootCaName = "DevRootCA"
$rootCaPassword = ConvertTo-SecureString "P@ssw0rd" -asplaintext -force 
$rootCaCertificate = Get-ChildItem cert:\LocalMachine\Root |?{$_.subject -eq "CN=$rootCaName"}
if (!$rootCaCertificate){
  Get-ChildItem cert:\LocalMachine\My |?{$_.subject -eq "CN=$rootCaName"} | remove-item -force
  if (Test-Path .\$rootCaName.cer) {
    remove-item .\$rootCaName.cer -force
  }
  if (Test-Path .\$rootCaName.pfx) {
    remove-item .\$rootCaName.pfx -force
  }
  $params = @{
    Type = 'Custom'
    DnsName = $rootCaName
    Subject = "CN=$rootCaName"
    KeyExportPolicy = 'Exportable'
    CertStoreLocation = 'Cert:\LocalMachine\My'
    KeyUsageProperty = 'All'
    KeyUsage = 'None'
    Provider = 'Microsoft Strong Cryptographic Provider'
    KeySpec = 'KeyExchange'
    KeyLength = 4096
    HashAlgorithm = 'SHA256'
    KeyAlgorithm = 'RSA'
    NotAfter = (Get-Date).AddYears(5)
  }
  $rootCaCertificate = New-SelfSignedCertificate @params

  Export-Certificate -Cert $rootCaCertificate -FilePath .\$rootCaName.cer -Verbose
  Export-PfxCertificate -Cert $rootCaCertificate -FilePath .\$rootCaName.pfx -Password $rootCaPassword -Verbose
  Get-ChildItem cert:\LocalMachine\My |?{$_.subject -eq "CN=$rootCaName"} | remove-item -force
  Import-PfxCertificate -FilePath .\$rootCaName.pfx -CertStoreLocation Cert:\LocalMachine\Root -password $rootCaPassword -Exportable -Verbose
  Import-PfxCertificate -FilePath .\$rootCaName.pfx -CertStoreLocation Cert:\LocalMachine\My -password $rootCaPassword -Exportable -Verbose
  $rootCaCertificate = Get-ChildItem cert:\LocalMachine\My |?{$_.subject -eq "CN=$rootCaName"}
}

#Create host certificate using CA
$hostName = [System.Net.Dns]::GetHostName()
$hostPassword = ConvertTo-SecureString "P@ssw0rd" -asplaintext -force
$hostCertificate = Get-ChildItem cert:\LocalMachine\My |?{$_.subject -eq "CN=$hostName"}
if (!$hostCertificate){
  if (Test-Path .\$hostName.cer) {
    remove-item .\$hostName.cer -force
  }
  if (Test-Path .\$hostName.pfx) {
    remove-item .\$hostName.pfx -force
  }
  $dnsNames = @($hostName, "localhost", "127.0.0.1") + [System.Net.Dns]::GetHostByName($env:computerName).AddressList.IpAddressToString
  
  $params = @{
    Type = 'Custom'
    DnsName = $dnsNames
    Subject = "CN=$hostName"
    KeyExportPolicy = 'Exportable'
    CertStoreLocation = 'Cert:\LocalMachine\My'
    KeyUsageProperty = 'All'
    KeyUsage = @('KeyEncipherment','DigitalSignature','NonRepudiation')
    TextExtension = @("2.5.29.37={text}1.3.6.1.5.5.7.3.1,1.3.6.1.5.5.7.3.2")
    Signer = $rootCaCertificate
    Provider = 'Microsoft Strong Cryptographic Provider'
    KeySpec = 'KeyExchange'
    KeyLength = 2048
    HashAlgorithm = 'SHA256'
    KeyAlgorithm = 'RSA'
    NotAfter = (Get-date).AddYears(2)
  }
  $hostCertificate = New-SelfSignedCertificate @params
  Export-Certificate -Cert $hostCertificate -FilePath .\$hostName.cer -Verbose
  Export-PfxCertificate -Cert $hostCertificate -FilePath .\$hostName.pfx -Password $hostPassword -Verbose
  Get-ChildItem cert:\LocalMachine\My |?{$_.subject -eq "CN=$hostName"} | remove-item -force
  Import-PfxCertificate -FilePath .\$hostName.pfx -CertStoreLocation Cert:\LocalMachine\My -password $hostPassword -Exportable -Verbose
  $hostCertificate = Get-ChildItem cert:\LocalMachine\My |?{$_.subject -eq "CN=$hostName"}
}

Get-ChildItem wsman:\localhost\Listener\ | Where-Object -Property Keys -eq 'Transport=HTTPS' | Remove-Item -Recurse
New-Item -Path WSMan:\localhost\Listener -Transport HTTPS -Address * -CertificateThumbPrint $($hostCertificate.Thumbprint) -Force -Verbose

Restart-Service WinRM -Verbose

New-NetFirewallRule -DisplayName "Windows Remote Management (HTTPS-In)" -Name "WinRMHTTPSIn" -Profile Any -LocalPort 5986 -Protocol TCP -Verbose
```
- WinRM allow HTTP
```
# Get the public networks
$PubNets = Get-NetConnectionProfile -NetworkCategory Public -ErrorAction SilentlyContinue 

# Set the profile to private
foreach ($PubNet in $PubNets) {
    Set-NetConnectionProfile -InterfaceIndex $PubNet.InterfaceIndex -NetworkCategory Private
}

# Configure winrm
Set-WSManInstance WinRM/Config/Service -ValueSet @{AllowUnencrypted = $true}

# Restore network categories
foreach ($PubNet in $PubNets) {
    Set-NetConnectionProfile -InterfaceIndex $PubNet.InterfaceIndex -NetworkCategory Public
}

Get-ChildItem wsman:\localhost\Listener\ | Where-Object -Property Keys -eq 'Transport=HTTP' | Remove-Item -Recurse
New-Item -Path WSMan:\localhost\Listener -Transport HTTP -Address * -Force -Verbose

Restart-Service WinRM -Verbose

New-NetFirewallRule -DisplayName "Windows Remote Management (HTTP-In)" -Name "WinRMHTTPIn" -Profile Any -LocalPort 5985 -Protocol TCP -Verbose
```

[Enable Ssl for WinRM using Powershell](https://frontier.town/2011/12/overthere-control-windows-from-java/)

To debug WinRm issues enable debugging by setting environment variable `WINRMCP_DEBUG=1` and `TF_LOG=DEBUG`

Check if you can connect to WinRM
```
$hostName=[System.Net.Dns]::GetHostName()
$winrmPort = "5986"

# Get the credentials of the machine
$cred = Get-Credential

# Connect to the machine
$soptions = New-PSSessionOption -SkipCACheck -SkipCNCheck
Enter-PSSession -ComputerName $hostName -Port $winrmPort -Credential $cred -SessionOption $soptions -UseSSL
```

Building The Provider
---------------------

Clone repository to: `$GOPATH/src/github.com/taliesins/terraform-provider-hyperv`

```sh
$ mkdir -p $GOPATH/src/github.com/taliesins; cd $GOPATH/src/github.com/taliesins
$ git clone https://github.com/taliesins/terraform-provider-hyperv.git
```

Enter the provider directory and build the provider

```sh
$ cd $GOPATH/src/github.com/taliesins/terraform-provider-hyperv
$ make build
```

Using the provider
----------------------
## Fill in for each provider

Developing the Provider
---------------------------

If you wish to work on the provider, you'll first need [Go](http://www.golang.org) installed on your machine (version 1.17+ is *required*). You'll also need to correctly setup a [GOPATH](http://golang.org/doc/code.html#GOPATH), as well as adding `$GOPATH/bin` to your `$PATH`.

To compile the provider, run `make build`. This will build the provider and put the provider binary in the `$GOPATH/bin` directory.

You should also use the terraform [documentation](https://developer.hashicorp.com/terraform/tutorials/providers-plugin-framework/providers-plugin-framework-provider#prepare-terraform-for-local-provider-install) to setup the terraform environment correctly so that you can use your locally compiled version.

```sh
$ make build
...
$ $GOPATH/bin/terraform-provider-hyperv
...
```

In order to test the provider, you can simply run `make test`.

```sh
$ make test
```

In order to run the full suite of Acceptance tests, run `make testacc`.

*Note:* Acceptance tests create real resources, and often cost money to run.

```sh
$ make testacc
```

Debugging the Provider
----------------------

To set Terraform log level:
```
set TF_LOG=TRACE
```

To view powershell commands that are sent:
```
set WINRMCP_DEBUG=TRUE
```

---

# Cluster placement resources (framework provider, internal/fwprovider)

Terraform provider for Windows Server failover-cluster placement objects on the
Hyper-V failover cluster: VM cluster roles, preferred owner nodes and
affinity rules. Replaces a helper script called through `local-exec`.

Provider address: `registry.terraform.io/rcobb2/hyperv`.
Status: in production use; unit-tested with offline fakes of the WinRM layer.

## How it talks to the cluster

- WinRM over HTTPS (5986), **NTLM** auth (no CredSSP), username like `EXAMPLE\svc-hyperv`.
- Scripts run as `powershell.exe -NoProfile -NonInteractive -EncodedCommand ...` and emit one line of JSON.
  Encoded command lines are limited by cmd.exe (8191 chars), so scripts are kept under ~2900 bytes.
- Cluster cmdlets never use `-Cluster` (it causes a Kerberos double hop); they act on the cluster of
  the node they run on. `Get-VM` / `Add-ClusterVirtualMachineRole` run on the node hosting the VM,
  found by trying `Get-VM -Id` on each node.
- **Node failover**: cluster-wide operations try `nodes` in order and cache the first that connects.
  Connection/TLS/auth errors go to the next node; PowerShell errors are returned immediately.
- **Certificate pinning**: node certs are self-signed, so standard verification is replaced by a
  SHA-256 pin of the leaf certificate (`tls_fingerprints`). Nodes without a pin fail closed unless
  `insecure = true` (which never overrides a configured pin).

Get a pin (from a trusted machine):

```sh
openssl s_client -connect hv-node02.example.com:5986 </dev/null 2>/dev/null \
  | openssl x509 -outform DER | shasum -a 256
```

## Provider configuration

```hcl
provider "hyperv" {
  nodes            = ["hv-node02.example.com", "hv-node01.example.com"] # optional, ordered; defaults to the single seed `host`
  user             = "EXAMPLE\\svc-hyperv"   # env HYPERV_USER, then TF_VAR_hyperv_user
  password         = var.hyperv_password # sensitive; env HYPERV_PASSWORD, then TF_VAR_hyperv_password
  port             = 5986
  tls_fingerprints = { "hv-node02.example.com" = "<sha256 of the leaf cert>" }
  insecure         = false
  timeout_seconds  = 120
  # rubrik_credentials = file("rsc-service-account.json") # only for data.hyperv_rubrik_vm; env RUBRIK_POLARIS_SERVICEACCOUNT_CREDENTIALS / _FILE
}
```

## Resources

### `hyperv_vm_role`
`vm_name` (required, replace), `vm_id` (required GUID, replace); computed `id` (= group name), `owner_node`.
Create is "ensure": finds the VM's host node, removes a stale role (same name, different VmId; VM untouched),
adds the role if absent. Read drops the resource from state if the role is gone or its VmId differs.
Delete removes only the cluster role, never the VM.
Import: `terraform import hyperv_vm_role.x <vm_name>`.

### `hyperv_owner_nodes`
`group` (required, replace), `owners` (required, ordered, non-empty list of node short names).
Manages **preferred owners only** (never possible owners or AutoFailback). The cluster reports names
uppercase; comparison is case-insensitive. Delete resets the preference list with
`Set-ClusterOwnerNode -Owners ''` (verified on hv-cluster01; `@()` and `$null` are rejected).
Import: `terraform import hyperv_owner_nodes.x <group>`.

Removing a VM role (`hyperv_vm_role` replace/destroy) also drops the VM from its affinity
rules and clears its preferred owners. The next plan shows that drift; add
`lifecycle { replace_triggered_by = [hyperv_vm_role.<vm>] }` on dependent `owner_nodes`
if they should be re-applied in the same run.

Notes from live testing (2026-12-03, hv-cluster01):
- `Add-ClusterVirtualMachineRole` writes a CLIXML *warning* to stderr for a powered-off VM and
  still succeeds; only non-zero exits or CLIXML `Error` records are treated as failures.
- hv-node03 drops 5986 traffic (no HTTPS listener), so the dial timeout is 5s and unreachable
  nodes are remembered for the rest of the run.

### `hyperv_affinity_rule`
`name` (required, replace), `rule_type` (default `DifferentNode`; replace), `soft_anti_affinity` (default true),
`enabled` (default true), `groups` (required set, min 1).
Create fails if a rule with that name exists (never silently adopted) - import it instead.
Group changes are applied as add-then-remove diffs.
Import (names may have spaces): `terraform import hyperv_affinity_rule.x "Zabbix Test Split"`.

## Development / local install

```sh
make test        # go test ./...
make vet
make build       # ./bin/terraform-provider-hyperv
make install-dev # builds, then prints a ~/.terraformrc dev_overrides snippet (does not write it)
```

Add the printed snippet to `~/.terraformrc`:

```hcl
provider_installation {
  dev_overrides {
    "registry.terraform.io/rcobb2/hyperv" = "/path/to/terraform-provider-hyperv/bin"
  }
  direct {}
}
```

With dev_overrides, skip `terraform init` for this provider. See `examples/afftest/main.tf`.

## Releasing

Releases are cut by tagging. Use semver; while the provider is 0.x, a patch
(`v0.1.1`) is a fix and a minor (`v0.2.0`) may need configuration changes.

```sh
git tag v0.1.1
git push origin v0.1.1
```

The `release` workflow runs the unit tests, then goreleaser publishes a GitHub
release with `terraform-provider-hyperv_<version>_<os>_<arch>.zip` for
darwin/linux/windows (amd64, arm64), `..._SHA256SUMS` and
`..._manifest.json`. Consumers using the `iac` CLI pick the new version up on
`iac init` within their constraint (e.g. `~> 0.1.0` takes patch releases only).

SHA256SUMS is signed only if the repository has the secret `GPG_PRIVATE_KEY`
(and optionally `GPG_PASSPHRASE`); without it the release is unsigned. Try a
build locally with `make release-snapshot` (output in `dist/`).
