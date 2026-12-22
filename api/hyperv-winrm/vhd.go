package hyperv_winrm

import (
	"context"
	"encoding/json"
	"regexp"
	"strings"
	"text/template"

	"github.com/rcobb2/hyperv-cluster-provider/api"
)

type existsVhdArgs struct {
	Path string
}

var existsVhdTemplate = template.Must(template.New("ExistsVhd").Parse(`
$ErrorActionPreference = 'Stop'
$path='{{.Path}}'

if (Test-Path $path) {
	$exists = ConvertTo-Json -InputObject @{Exists=$true}
	$exists
} else {
	$exists = ConvertTo-Json -InputObject @{Exists=$false}
	$exists
}
`))

func (c *ClientConfig) VhdExists(ctx context.Context, path string) (result api.VhdExists, err error) {
	err = c.WinRmClient.RunScriptWithResult(ctx, existsVhdTemplate, existsVhdArgs{
		Path: path,
	}, &result)

	return result, err
}

type createOrUpdateVhdArgs struct {
	Source     string
	SourceVm   string
	SourceDisk int
	VhdJson    string
}

var createOrUpdateVhdTemplate = template.Must(template.New("CreateOrUpdateVhd").Parse(`
$ErrorActionPreference = 'Stop'

Import-Module Hyper-V
$source='{{.Source}}'
$sourceVm='{{.SourceVm}}'
$sourceDisk={{.SourceDisk}}
$vhd = '{{.VhdJson}}' | ConvertFrom-Json
$vhdType = [Microsoft.Vhd.PowerShell.VhdType]$vhd.VhdType

function Get-TarPath {
	if (Get-Command "tar" -ErrorAction SilentlyContinue) {
		return "tar"
	} elseif (Test-Path "$env:SystemRoot\system32\tar.exe") {
		return "$env:SystemRoot\system32\tar.exe"
	} else {
		return ""
	}
}

function Get-7ZipPath {
	if (Get-Command "7z" -ErrorAction SilentlyContinue) {
		return "7z"
	} elseif (Test-Path "$env:ProgramFiles\7-Zip\7z.exe") {
		return "$env:ProgramFiles\7-Zip\7z.exe"
	} elseif (Test-Path "${env:ProgramFiles(x86)}\7-Zip\7z.exe") {
		return "${env:ProgramFiles(x86)}\7-Zip\7z.exe"
	} else {
		return ""
	}
}

function Expand-Downloads {
    param(
        [Parameter(Mandatory = $true, Position = 0)]
        [string]
        [Alias('Folder')]
        $FolderPath
    )
    process {
		Push-Location $FolderPath

        get-item *.zip | % {
			$tempPath = join-path $FolderPath "temp"

			$7zPath = Get-7ZipPath
			if ($7zPath) {
				$command = """$7zPath"" x ""$($_.FullName)"" -o""$tempPath""" 
				& cmd.exe /C $command
			} else {
				Add-Type -AssemblyName System.IO.Compression.FileSystem
    			if (!(Test-Path $tempPath)) {
        			New-Item -ItemType Directory -Force -Path $tempPath
    			}
            	[System.IO.Compression.ZipFile]::ExtractToDirectory($_.FullName, $tempPath)
			}

			$vhdPath = Get-ChildItem $tempPath *"Virtual Hard Disks"* -Recurse -Directory

            if ($vhdPath -and (Test-Path $vhdPath.FullName)) {
        		Move-Item "$($vhdPath.FullName)\*.*" $FolderPath
			} else {
				Move-Item "$tempPath\*.*" $FolderPath
			}

			Remove-Item $tempPath -Force -Recurse
			Remove-Item $_.FullName -Force
        }

        get-item *.7z | % {
			$7zPath = Get-7ZipPath
			if (-not $7zPath) {
 				throw "7z.exe needed"
			}
			$tempPath = join-path $FolderPath "temp"
			$command = """$7zPath"" x ""$($_.FullName)"" -o""$tempPath""" 
			& cmd.exe /C $command

			$vhdPath = Get-ChildItem $tempPath *"Virtual Hard Disks"* -Recurse -Directory

            if ($vhdPath -and (Test-Path $vhdPath.FullName)) {
        		Move-Item "$($vhdPath.FullName)\*.*" $FolderPath
			} else {
				Move-Item "$tempPath\*.*" $FolderPath
			}

			Remove-Item $tempPath -Force -Recurse
			Remove-Item $_.FullName -Force
        }

        get-item *.box | % {
			$tarPath = Get-TarPath
			if (-not $tarPath) {
				throw "tar.exe needed"
			}
			$tempPath = join-path $FolderPath "temp"

			if (!(Test-Path $tempPath)) {
				New-Item -ItemType Directory -Force -Path $tempPath
			}
			$command = """$tarPath"" -C ""$tempPath"" -x -f ""$($_.FullName)"""
			& cmd.exe /C $command

			$vhdPath = Get-ChildItem $tempPath *"Virtual Hard Disks"* -Recurse -Directory

            if ($vhdPath -and (Test-Path $vhdPath.FullName)) {
        		Move-Item "$($vhdPath.FullName)\*.*" $FolderPath
			} else {
				Move-Item "$tempPath\*.*" $FolderPath
			}

			Remove-Item $tempPath -Force -Recurse
			Remove-Item $_.FullName -Force
        }

		Pop-Location
    }
}

function Get-FileFromUri {
    param(
        [Parameter(Mandatory = $true, Position = 0, ValueFromPipeline = $true, ValueFromPipelineByPropertyName = $true)]
        [string]
        [Alias('Uri')]
        $Url,
        [Parameter(Mandatory = $false, Position = 1)]
        [string]
        [Alias('Folder')]
        $FolderPath
    )
    process {
        $req = [System.Net.HttpWebRequest]::Create($Url)
        $req.Method = "HEAD"
        $response = $req.GetResponse()
        $fUri = $response.ResponseUri
        $filename = [System.IO.Path]::GetFileName($fUri.LocalPath)
        $response.Close()

        $origExt = [System.IO.Path]::GetExtension($Url)
        $newExt = [System.IO.Path]::GetExtension($filename)
        if ($newExt -ne $origExt) {
            $filename += $origExt
        }

        $destination = (Get-Item -Path ".\" -Verbose).FullName
        if ($FolderPath) { $destination = $FolderPath }
        if ($destination.EndsWith('\')) {
            $destination += $filename
        }
        else {
            $destination += '\' + $filename
        }
        $webclient = New-Object System.Net.WebClient
        $webclient.DownloadFile($fUri.AbsoluteUri, $destination)
    }
}

function Test-Uri {
    param(
        [Parameter(Mandatory = $true, Position = 0, ValueFromPipeline = $true, ValueFromPipelineByPropertyName = $true)]
        [string]
        [Alias('Uri')]
        $Url
    )
    process {
        $testUri = $Url -as [System.URI]
        $null -ne $testUri.AbsoluteURI -and $testUri.Scheme -match '[http|https]' -and ($testUri.ToString().ToLower().StartsWith("http://") -or $testUri.ToString().ToLower().StartsWith("https://"))
    }
}

if ($vhd -and !(Test-Path $vhd.Path)) {
    $pathDirectory = [System.IO.Path]::GetDirectoryName($vhd.Path)
    $pathFilename = [System.IO.Path]::GetFileName($vhd.Path)

    if (!(Test-Path $pathDirectory)) {
        New-Item -ItemType Directory -Force -Path $pathDirectory
    }

    if ($sourceVm) {
        Export-VM -Name $sourceVm -Path $pathDirectory
        $targetName = (split-path $vhd.Path -Leaf)
        $targetName = $targetName.Substring(0,$targetName.LastIndexOf('.')).split('\')[-1]
        Get-ChildItem -Path "$pathDirectory\$sourceVm\Virtual Hard Disks" |?{$_.BaseName.StartsWith($sourceVm)} | %{
            $targetNamePath = "$($pathDirectory)\$($_.Name.Replace($sourceVm, $targetName))"
            Move-Item $_.FullName $targetNamePath
        }

        Remove-Item "$pathDirectory\$sourceVm" -Force -Recurse
        Get-VHD -path $vhd.Path
    } elseif ($source) {
        Push-Location $pathDirectory
        
        if (Test-Uri -Url $source) {
            Get-FileFromUri -Url $source -FolderPath $pathDirectory
        }
        else {
            Copy-Item $source "$pathDirectory\$pathFilename" -Force
        }

        Expand-Downloads -FolderPath $pathDirectory

        Pop-Location
    } else {
        $NewVhdArgs = @{}
        $NewVhdArgs.Path = $vhd.Path

        if ($sourceDisk) {
            $NewVhdArgs.SourceDisk = $sourceDisk
        }
        elseif ($vhdType -eq [Microsoft.Vhd.PowerShell.VhdType]::Differencing) {
            $NewVhdArgs.Differencing = $true
            $NewVhdArgs.ParentPath = $vhd.ParentPath
        }
        else {
            if ($vhdType -eq [Microsoft.Vhd.PowerShell.VhdType]::Dynamic) {
                $NewVhdArgs.Dynamic = $true
            }
            elseif ($vhdType -eq [Microsoft.Vhd.PowerShell.VhdType]::Fixed) {
                $NewVhdArgs.Fixed = $true
            }

            if ($vhd.BlockSize -gt 0) {
                $NewVhdArgs.BlockSizeBytes = $vhd.BlockSize
            }

            if ($vhd.PhysicalSectorSize -gt 0) {
                $NewVhdArgs.PhysicalSectorSizeBytes = $vhd.PhysicalSectorSize
            }

            if ($vhd.LogicalSectorSize -gt 0) {
                $NewVhdArgs.LogicalSectorSizeBytes = $vhd.LogicalSectorSize
            } else {
                $NewVhdArgs.LogicalSectorSizeBytes = 512 #this is the default size
            }

			if ($vhd.Size -gt 0) {
                $NewVhdArgs.SizeBytes = [math]::ceiling($vhd.Size/$NewVhdArgs.LogicalSectorSizeBytes)*$NewVhdArgs.LogicalSectorSizeBytes
            } else {
				throw "Vhd Size must be specified for - $($vhd.Path)"
			}
        }

        New-VHD @NewVhdArgs
    }
}
`))

func (c *ClientConfig) CreateOrUpdateVhd(ctx context.Context, path string, source string, sourceVm string, sourceDisk int, vhdType api.VhdType, parentPath string, size uint64, blockSize uint32, logicalSectorSize uint32, physicalSectorSize uint32) (err error) {
	vhdJson, err := json.Marshal(api.Vhd{
		Path:               path,
		VhdType:            vhdType,
		ParentPath:         parentPath,
		Size:               size,
		BlockSize:          blockSize,
		LogicalSectorSize:  logicalSectorSize,
		PhysicalSectorSize: physicalSectorSize,
	})

	if err != nil {
		return err
	}

	err = c.WinRmClient.RunFireAndForgetScript(ctx, createOrUpdateVhdTemplate, createOrUpdateVhdArgs{
		Source:     source,
		SourceVm:   sourceVm,
		SourceDisk: sourceDisk,
		VhdJson:    string(vhdJson),
	})

	return err
}

type resizeVhdArgs struct {
	Path string
	Size uint64
}

var resizeVhdTemplate = template.Must(template.New("ResizeVhd").Parse(`
$ErrorActionPreference = 'Stop'
$vhd = Get-VHD -Path '{{.Path}}'
if ($vhd.Size -ne {{.Size}}){
	Resize-VHD -Path '{{.Path}}' -SizeBytes {{.Size}}
}
`))

func (c *ClientConfig) ResizeVhd(ctx context.Context, path string, size uint64) (err error) {
	err = c.WinRmClient.RunFireAndForgetScript(ctx, resizeVhdTemplate, resizeVhdArgs{
		Path: path,
		Size: size,
	})

	return err
}

type getVhdArgs struct {
	Path string
}

var getVhdTemplate = template.Must(template.New("GetVhd").Parse(`
$ErrorActionPreference = 'Stop'
$path='{{.Path}}'

$vhdObject = $null
if (Test-Path $path) {
	$vhdObject = Get-VHD -path $path | %{ @{
		Path=$_.Path;
		BlockSize=$_.BlockSize;
		LogicalSectorSize=$_.LogicalSectorSize;
		PhysicalSectorSize=$_.PhysicalSectorSize;
		ParentPath=$_.ParentPath;
		FileSize=$_.FileSize;
		Size=$_.Size;
		MinimumSize=$_.MinimumSize;
		Attached=$_.Attached;
		DiskNumber=$_.DiskNumber;
		Number=$_.Number;
		FragmentationPercentage=$_.FragmentationPercentage;
		Alignment=$_.Alignment;
		DiskIdentifier=$_.DiskIdentifier;
		VhdType=$_.VhdType;
		VhdFormat=$_.VhdFormat;
	}}
}

if ($vhdObject){
	$vhd = ConvertTo-Json -InputObject $vhdObject
	$vhd
} else {
	"{}"
}
`))

func (c *ClientConfig) GetVhd(ctx context.Context, path string) (result api.Vhd, err error) {
	err = c.WinRmClient.RunScriptWithResult(ctx, getVhdTemplate, getVhdArgs{
		Path: path,
	}, &result)

	return result, err
}

type deleteVhdArgs struct {
	Path         string
	NamePattern  string
	RetrySeconds int
}

// DeleteVhdRetrySeconds bounds how long DeleteVhd keeps retrying a file that
// is still held open (vmwp can release the handle a moment after Remove-VM).
const DeleteVhdRetrySeconds = 60

// psSingleQuoted escapes s for use inside a PowerShell single-quoted literal
// (the typographic single quotes count as quotes there too).
func psSingleQuoted(s string) string {
	r := strings.NewReplacer("'", "''", "\u2018", "\u2018\u2018", "\u2019", "\u2019\u2019", "\u201a", "\u201a\u201a", "\u201b", "\u201b\u201b")
	return r.Replace(s)
}

// VhdFileNamePattern returns the regular expression DeleteVhd matches file
// names against for the disk at path: the disk's own file name exactly, or
// its checkpoint files <base>_<GUID>.avhd(x), compared case-insensitively. A
// plain prefix match would let deleting web01.vhdx also delete
// web01-data.vhdx, web01_data.vhdx or web01.iso; this cannot. The pattern is
// in the syntax common to .NET and Go regexp.
func VhdFileNamePattern(path string) string {
	name := path
	if i := strings.LastIndexAny(name, "\\/"); i >= 0 {
		name = name[i+1:]
	}
	base, ext := name, ""
	if i := strings.LastIndexByte(name, '.'); i > 0 {
		base, ext = name[:i], name[i:]
	}
	own := regexp.QuoteMeta(base + ext)
	checkpoint := regexp.QuoteMeta(base) + `_[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\.avhdx?`
	return "(?i)^(" + own + "|" + checkpoint + ")$"
}

// Fork: the upstream script removed every file in the directory whose
// base name merely started with the disk's name, with no check that a VM still
// had the disk open. This one (1) refuses if a VM on this host has the disk
// attached, (2) matches the exact base name (see VhdFileNamePattern), (3)
// retries a sharing violation (HResult 0x80070020, -2147024864) with backoff
// for RetrySeconds, and (4) treats an absent file or directory as success.
var deleteVhdTemplate = template.Must(template.New("DeleteVhd").Parse(`
$ErrorActionPreference = 'Stop'

$path = '{{.Path}}'.Replace('/', '\')
$pattern = '{{.NamePattern}}'

foreach ($vm in @(Get-VM)) {
	foreach ($d in @($vm | Get-VMHardDiskDrive)) {
		if ($d.Path -and ($d.Path.Replace('/', '\') -ieq $path)) {
			throw "Refusing to delete $($path): it is attached to VM '$($vm.Name)' on node $($env:COMPUTERNAME) (state $($vm.State))"
		}
	}
}

$dir = [System.IO.Path]::GetDirectoryName($path)
if (-not (Test-Path -LiteralPath $dir -PathType Container)) { return }

$deadline = (Get-Date).AddSeconds({{.RetrySeconds}})
$delay = 1
foreach ($f in @(Get-ChildItem -LiteralPath $dir -File | Where-Object { $_.Name -match $pattern })) {
	while ($true) {
		if (-not (Test-Path -LiteralPath $f.FullName)) { break }
		try { Remove-Item -LiteralPath $f.FullName -Force; break }
		catch {
			$e = $_.Exception
			$busy = ($e.HResult -eq -2147024864) -or ("$($e.Message)" -match 'being used by another process')
			if (-not $busy -or (Get-Date) -ge $deadline) { throw }
			Start-Sleep -Seconds $delay
			$delay = [Math]::Min($delay * 2, 8)
		}
	}
}
`))

func (c *ClientConfig) DeleteVhd(ctx context.Context, path string) (err error) {
	err = c.WinRmClient.RunFireAndForgetScript(ctx, deleteVhdTemplate, deleteVhdArgs{
		Path:         psSingleQuoted(path),
		NamePattern:  psSingleQuoted(VhdFileNamePattern(path)),
		RetrySeconds: DeleteVhdRetrySeconds,
	})

	return err
}

type resetVhdDiskIdentifierArgs struct {
	Path string
}

// Port of terraform-hyperv's scripts/reset_disk_id.py: refuse a disk that is
// attached or that a VM on this host has, then reset its DiskIdentifier. The
// Set-VHD -ResetDiskIdentifier behaviour is written from the cmdlet
// documentation, not verified live. In cluster mode the provider has already
// scanned every Up member (Ext.VhdAttachments); this is the whole guard in
// single-host mode.
var resetVhdDiskIdentifierTemplate = template.Must(template.New("ResetVhdDiskIdentifier").Parse(`
$ErrorActionPreference = 'Stop'

$path = '{{.Path}}'.Replace('/', '\')

foreach ($vm in @(Get-VM)) {
	foreach ($d in @($vm | Get-VMHardDiskDrive)) {
		if ($d.Path -and ($d.Path.Replace('/', '\') -ieq $path)) {
			throw "Refusing to reset the disk identifier of $($path): it is attached to VM '$($vm.Name)' on node $($env:COMPUTERNAME) (state $($vm.State))"
		}
	}
}

$vhd = Get-VHD -Path $path
if ($vhd.Attached) {
	throw "Refusing to reset the disk identifier of $($path): it is attached (mounted) on node $($env:COMPUTERNAME)"
}

Set-VHD -Path $path -ResetDiskIdentifier -Force
`))

func (c *ClientConfig) ResetVhdDiskIdentifier(ctx context.Context, path string) (err error) {
	return c.WinRmClient.RunFireAndForgetScript(ctx, resetVhdDiskIdentifierTemplate, resetVhdDiskIdentifierArgs{
		Path: psSingleQuoted(path),
	})
}
