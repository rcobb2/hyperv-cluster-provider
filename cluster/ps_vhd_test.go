package cluster

import (
	"strings"
	"testing"
)

func TestScriptVhdAttachments(t *testing.T) {
	s, err := ScriptVhdAttachments(`C:\CSV\it's\a.vhdx`)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`'C:\CSV\it''s\a.vhdx'`, "Get-VM", "Get-VMHardDiskDrive", "-ieq"} {
		if !strings.Contains(s, want) {
			t.Fatalf("missing %q in:\n%s", want, s)
		}
	}
	if strings.Contains(s, "-Cluster ") {
		t.Fatal("-Cluster in script")
	}
	if _, err := ScriptVhdAttachments(" "); err == nil {
		t.Fatal("empty path accepted")
	}
}

func TestParseVhdAttachments(t *testing.T) {
	for in, n := range map[string]int{`[]`: 0, `{"vm":"a","state":"Off"}`: 1, `[{"vm":"a","state":"Off"},{"vm":"b","state":"Running"}]`: 2} {
		got, err := ParseVhdAttachments(in)
		if err != nil || len(got) != n {
			t.Fatalf("%s: %+v %v", in, got, err)
		}
	}
}
