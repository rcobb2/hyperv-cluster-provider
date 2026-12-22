package cluster

import (
	"context"
	"encoding/base64"
	"errors"
	"io"
	"strings"
	"testing"
	"unicode/utf16"
)

func decodeEncoded(t *testing.T, cmdline string) string {
	t.Helper()
	const prefix = "powershell.exe -NoProfile -NonInteractive -EncodedCommand "
	if !strings.HasPrefix(cmdline, prefix) {
		t.Fatalf("unexpected command line %q", cmdline)
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(cmdline, prefix))
	if err != nil || len(raw)%2 != 0 {
		t.Fatalf("bad base64: %v", err)
	}
	u := make([]uint16, len(raw)/2)
	for i := range u {
		u[i] = uint16(raw[2*i]) | uint16(raw[2*i+1])<<8
	}
	return string(utf16.Decode(u))
}

func TestInlineBootstrapEncoding(t *testing.T) {
	got := decodeEncoded(t, InlineCommandLine())
	want := InlineBootstrap
	if !strings.Contains(got, "ReadLine()") || strings.Contains(got, "ReadToEnd") {
		t.Fatalf("bootstrap must read one line (WinRM never closes stdin), got %q", got)
	}
	if got != want {
		t.Fatalf("bootstrap = %q", got)
	}
	if len(InlineCommandLine()) > 1000 {
		t.Fatalf("bootstrap command line should be tiny, got %d", len(InlineCommandLine()))
	}
}

func TestRunInlineSendsLargeScriptOnStdin(t *testing.T) {
	script := "Write-Output '" + strings.Repeat("x", 25*1024) + "'" // > 20KB, far past the 8191 command-line limit
	var gotCmd, gotStdin string
	r := NewWinRMRunner(Config{})
	r.withInput = func(_ context.Context, node, cmd string, stdin io.Reader, out, _ io.Writer) (int, error) {
		b, _ := io.ReadAll(stdin)
		gotCmd, gotStdin = cmd, string(b)
		_, _ = out.Write([]byte("ok"))
		return 0, nil
	}
	out, _, err := r.RunInline(context.Background(), "n1", script)
	if err != nil || out != "ok" {
		t.Fatalf("%q %v", out, err)
	}
	line := strings.TrimSuffix(gotStdin, "\r\n")
	dec, derr := base64.StdEncoding.DecodeString(line)
	if derr != nil || string(dec) != script || strings.ContainsAny(line, "\r\n") {
		t.Fatal("stdin must be exactly one base64 line holding the full script")
	}
	if gotCmd != InlineCommandLine() || len(gotCmd) >= 8191 || strings.Contains(gotCmd, "xxxx") {
		t.Fatalf("command line must be the fixed bootstrap, got %d chars", len(gotCmd))
	}
}

func TestRunInlineErrorKinds(t *testing.T) {
	r := NewWinRMRunner(Config{})
	r.withInput = func(context.Context, string, string, io.Reader, io.Writer, io.Writer) (int, error) { return 1, nil }
	_, _, err := r.RunInline(context.Background(), "n1", "x")
	if !IsPSError(err) || IsConnError(err) {
		t.Fatalf("non-zero exit must be a PSError, got %v", err)
	}
	r.withInput = func(context.Context, string, string, io.Reader, io.Writer, io.Writer) (int, error) {
		return 1, errors.New("dial tcp: i/o timeout")
	}
	_, _, err = r.RunInline(context.Background(), "n1", "x")
	if !IsConnError(err) || IsPSError(err) {
		t.Fatalf("transport failure must be a ConnError, got %v", err)
	}
}

func TestParseMembersFQDNAndUpFilter(t *testing.T) {
	out := `[{"Name":"hv-node02","State":"Up"},{"Name":"hv-node14","State":"Up"},{"Name":"hv-node03","State":"Down"},{"Name":"hv-nopin","State":"Up"}]`
	pins := map[string]string{"hv-node02.example.com": "aa", "HV-NODE14.example.com": "bb", "hv-node03.example.com": "cc"}
	m, err := ParseMembers(out, []string{"hv-node02.example.com", "hv-node12.example.com"}, pins, false)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, x := range m.All {
		names = append(names, x.FQDN)
	}
	if strings.Join(names, ",") != "hv-node02.example.com,hv-node14.example.com,hv-node03.example.com" {
		t.Fatalf("members %v", names)
	}
	if up := m.UpNodes(); strings.Join(up, ",") != "hv-node02.example.com,hv-node14.example.com" {
		t.Fatalf("up %v", up)
	}
	if len(m.Warnings) != 1 || !strings.Contains(m.Warnings[0], "hv-nopin.example.com") {
		t.Fatalf("warnings %v", m.Warnings)
	}
	// insecure keeps unpinned members.
	m, _ = ParseMembers(out, []string{"hv-node02.example.com"}, pins, true)
	if len(m.All) != 4 || len(m.Warnings) != 0 {
		t.Fatalf("insecure: %d members, warnings %v", len(m.All), m.Warnings)
	}
	// Single-node cluster: ConvertTo-Json would emit an object.
	m, err = ParseMembers(`{"Name":"hv1","State":"Up"}`, []string{"hv1.x.edu"}, nil, true)
	if err != nil || len(m.All) != 1 || m.All[0].FQDN != "hv1.x.edu" {
		t.Fatalf("%v %v", m, err)
	}
}

type scriptRunner struct{ out string }

func (s scriptRunner) Run(_ context.Context, node, script string) (string, string, error) {
	if script != ScriptListNodes {
		return "", "", errors.New("unexpected script")
	}
	return s.out, "", nil
}

func TestDiscoverUsesSeedAndNoClusterParam(t *testing.T) {
	if strings.Contains(ScriptListNodes, " -Cluster ") {
		t.Fatal("cluster cmdlets must run without -Cluster")
	}
	m, err := Discover(context.Background(), scriptRunner{`[{"Name":"a","State":"Up"}]`}, []string{"seed.d.edu"}, map[string]string{"a.d.edu": "x"}, false)
	if err != nil || m.All[0].FQDN != "a.d.edu" {
		t.Fatalf("%v %v", m, err)
	}
}

func TestFaultSummary(t *testing.T) {
	body := `<s:Envelope xmlns:s="x"><s:Body><s:Fault><s:Reason><s:Text xml:lang="en-US">The WS-Management service cannot process the request.</s:Text></s:Reason><s:Detail><f:WSManFault xmlns:f="y" Code="2150858843" Machine="hv-node12"><f:Message>The request <b>timed out</b> waiting.</f:Message></f:WSManFault></s:Detail></s:Fault></s:Body></s:Envelope>`
	got := faultSummary(body)
	if !strings.Contains(got, "2150858843") || !strings.Contains(got, "timed out waiting") {
		t.Fatalf("faultSummary = %q", got)
	}
}
