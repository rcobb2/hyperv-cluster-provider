package cluster

import (
	"errors"
	"strings"
)

// ScriptVhdAttachments lists the VMs on the node it runs on that have the
// disk at path attached (Get-VM | Get-VMHardDiskDrive, path compared
// case-insensitively with / and \ treated alike). Get-VM only sees the node's
// own VMs, so the caller runs it on every Up member.
func ScriptVhdAttachments(path string) (string, error) {
	if strings.TrimSpace(path) == "" {
		return "", errors.New("empty VHD path")
	}
	return wrap(`$p = ` + Quote(path) + `.Replace('/', '\')
$hits = @(Get-VM | ForEach-Object {
  $v = $_
  @($v | Get-VMHardDiskDrive) | Where-Object { $_.Path -and ($_.Path.Replace('/', '\') -ieq $p) } | ForEach-Object {
    @{vm="$($v.Name)"; state="$($v.State)"} }
})
ConvertTo-Json -Compress -InputObject $hits` + "\n"), nil
}

// VhdAttachment is one VM that has a disk attached.
type VhdAttachment struct {
	VM    string `json:"vm"`
	State string `json:"state"`
	Node  string `json:"-"` // set by the caller: short name, upper case
}

// ParseVhdAttachments decodes ScriptVhdAttachments output (a JSON array; a
// single object when PowerShell unwrapped a one-element array).
func ParseVhdAttachments(stdout string) ([]VhdAttachment, error) {
	s := strings.TrimSpace(lastLine(stdout))
	if strings.HasPrefix(s, "{") {
		var one VhdAttachment
		if err := ParseJSON(stdout, &one); err != nil {
			return nil, err
		}
		return []VhdAttachment{one}, nil
	}
	var out []VhdAttachment
	if err := ParseJSON(stdout, &out); err != nil {
		return nil, err
	}
	return out, nil
}

func lastLine(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	return lines[len(lines)-1]
}
