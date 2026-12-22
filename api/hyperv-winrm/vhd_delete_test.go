package hyperv_winrm

import (
	"bytes"
	"regexp"
	"strings"
	"testing"
)

func renderDeleteVhd(t *testing.T, path string) string {
	t.Helper()
	var b bytes.Buffer
	err := deleteVhdTemplate.Execute(&b, deleteVhdArgs{
		Path:         psSingleQuoted(path),
		NamePattern:  psSingleQuoted(VhdFileNamePattern(path)),
		RetrySeconds: DeleteVhdRetrySeconds,
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestDeleteVhdScriptGuardsRetriesAndMatchesExactly(t *testing.T) {
	s := renderDeleteVhd(t, `C:\ClusterStorage\Vol1\web01\web01.vhdx`)
	for _, want := range []string{
		"Get-VM", "Get-VMHardDiskDrive", "-ieq $path", "Refusing to delete", // attachment guard
		"-2147024864", "being used by another process", "Start-Sleep", "$deadline = (Get-Date).AddSeconds(60)", // bounded retry
		"$_.Name -match $pattern", `(?i)^(web01\.vhdx|web01_[0-9a-f]{8}`, // exact-name match
		"Test-Path -LiteralPath $dir", // absent directory is success
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("rendered script lacks %q:\n%s", want, s)
		}
	}
	// "$name:" inside a PowerShell string is a scope-qualified variable
	// reference ($env:x), so "$path: ..." is a parse error that would fail
	// every delete; use "$($path): ...".
	if m := regexp.MustCompile(`\$[A-Za-z_]\w*:[^:]`).FindString(strings.ReplaceAll(s, "$env:", "")); m != "" {
		t.Fatalf("scope-qualified variable reference %q in the script", m)
	}
	if strings.Contains(s, "StartsWith") {
		t.Fatal("prefix match is back")
	}
	// the guard must come before any removal
	if strings.Index(s, "Refusing to delete") > strings.Index(s, "Remove-Item") {
		t.Fatal("attachment guard runs after Remove-Item")
	}
}

func TestVhdFileNamePattern(t *testing.T) {
	re := regexp.MustCompile(VhdFileNamePattern(`C:\ClusterStorage\Vol1\web01\web01.vhdx`))
	for file, want := range map[string]bool{
		"web01.vhdx": true,
		"WEB01.VHDX": true,
		"web01_3F2504E0-4F89-11D3-9A0C-0305E82C3301.avhdx": true, // checkpoint file
		"web01_3F2504E0-4F89-11D3-9A0C-0305E82C3301.avhd":  true,
		"web01_3F2504E0-4F89-11D3-9A0C-0305E82C3301.vhdx":  false,
		"web01.iso":       false,
		"web01.vhd":       false,
		"web01-data.vhdx": false,
		"web01_data.vhdx": false,
		"web011.vhdx":     false,
		"xweb01.vhdx":     false,
		"web01.vhdx.bak":  false,
		"web01_3F2504E0-4F89-11D3-9A0C-0305E82C330.avhdx": false,
	} {
		if got := re.MatchString(file); got != want {
			t.Errorf("%q: match=%v want %v", file, got, want)
		}
	}
	// regex metacharacters in the name are literal
	re = regexp.MustCompile(VhdFileNamePattern(`/csv/a.b+c.vhdx`))
	if !re.MatchString("a.b+c.vhdx") || re.MatchString("aXb+c.vhdx") || re.MatchString("a.bbc.vhdx") {
		t.Fatal("metacharacters not escaped")
	}
}

func TestPsSingleQuoted(t *testing.T) {
	if got := psSingleQuoted("it's \u2019x"); got != "it''s \u2019\u2019x" {
		t.Fatalf("%q", got)
	}
}
