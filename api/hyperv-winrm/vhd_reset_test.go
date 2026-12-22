package hyperv_winrm

import (
	"bytes"
	"regexp"
	"strings"
	"testing"
)

func TestResetVhdDiskIdentifierScript(t *testing.T) {
	var b bytes.Buffer
	if err := resetVhdDiskIdentifierTemplate.Execute(&b, resetVhdDiskIdentifierArgs{Path: psSingleQuoted(`C:\CSV\it's\a.vhdx`)}); err != nil {
		t.Fatal(err)
	}
	s := b.String()
	for _, want := range []string{
		`$path = 'C:\CSV\it''s\a.vhdx'`,
		"Get-VM", "Get-VMHardDiskDrive", "-ieq $path", "Refusing to reset the disk identifier", // local attachment guard
		"$vhd.Attached",
		"Set-VHD -Path $path -ResetDiskIdentifier -Force",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("rendered script lacks %q:\n%s", want, s)
		}
	}
	// "$name:" inside a PowerShell string is a scope-qualified variable
	// reference, a parse error; use "$($name):".
	if m := regexp.MustCompile(`\$[A-Za-z_]\w*:[^:]`).FindString(strings.ReplaceAll(s, "$env:", "")); m != "" {
		t.Fatalf("scope-qualified variable reference %q in the script", m)
	}
	if strings.Index(s, "Refusing to reset") > strings.Index(s, "Set-VHD") {
		t.Fatal("guard runs after Set-VHD")
	}
}
