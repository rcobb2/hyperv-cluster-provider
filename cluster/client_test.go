package cluster

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type call struct{ node, script string }

type fakeRunner struct {
	calls []call
	fn    func(node, script string) (string, string, error)
}

func (f *fakeRunner) Run(_ context.Context, node, script string) (string, string, error) {
	f.calls = append(f.calls, call{node, script})
	return f.fn(node, script)
}

func (f *fakeRunner) nodes() []string {
	var n []string
	for _, c := range f.calls {
		n = append(n, c.node)
	}
	return n
}

func TestAnyFailoverOnConnectionError(t *testing.T) {
	f := &fakeRunner{fn: func(node, _ string) (string, string, error) {
		if node != "n3" {
			return "", "", errors.New("dial tcp: connection refused")
		}
		return `{"ok":true}`, "", nil
	}}
	c := New(f, []string{"n1", "n2", "n3"})
	if _, err := c.Any(context.Background(), "x"); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(f.nodes(), ","); got != "n1,n2,n3" {
		t.Errorf("calls=%s", got)
	}
	// working client is cached and tried first.
	f.calls = nil
	if _, err := c.Any(context.Background(), "x"); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(f.nodes(), ","); got != "n3" {
		t.Errorf("expected cached n3 only, got %s", got)
	}
}

func TestAnyNoRetryOnPSError(t *testing.T) {
	f := &fakeRunner{fn: func(node, _ string) (string, string, error) {
		return "", "", &PSError{Node: node, ExitCode: 1, Stderr: "boom"}
	}}
	c := New(f, []string{"n1", "n2"})
	_, err := c.Any(context.Background(), "x")
	if !IsPSError(err) {
		t.Fatalf("want PSError, got %v", err)
	}
	if len(f.calls) != 1 {
		t.Errorf("PS error retried: %v", f.nodes())
	}
}

func TestStderrIsPSError(t *testing.T) {
	f := &fakeRunner{fn: func(string, string) (string, string, error) { return "", "Get-Foo : bad", nil }}
	c := New(f, []string{"n1", "n2"})
	_, err := c.Any(context.Background(), "x")
	if !IsPSError(err) || !strings.Contains(err.Error(), "bad") || len(f.calls) != 1 {
		t.Errorf("err=%v calls=%d", err, len(f.calls))
	}
}

func TestAllNodesDown(t *testing.T) {
	f := &fakeRunner{fn: func(string, string) (string, string, error) { return "", "", errors.New("tls: pin mismatch") }}
	c := New(f, []string{"n1", "n2"})
	_, err := c.Any(context.Background(), "x")
	if err == nil || !strings.Contains(err.Error(), "n1") || !strings.Contains(err.Error(), "n2") {
		t.Errorf("err=%v", err)
	}
}

func TestFindVMHostIteratesNodes(t *testing.T) {
	f := &fakeRunner{fn: func(node, script string) (string, string, error) {
		if !strings.Contains(script, "Get-VM -Id") {
			t.Errorf("unexpected script")
		}
		switch node {
		case "n1":
			return "", "", errors.New("connection refused") // no listener
		case "n2":
			return `{"found":false,"name":""}`, "", nil
		}
		return `{"found":true,"name":"vm"}`, "", nil
	}}
	c := New(f, []string{"n1", "n2", "n3"})
	host, err := c.FindVMHost(context.Background(), guid)
	if err != nil || host != "n3" {
		t.Fatalf("host=%q err=%v", host, err)
	}
	// not found anywhere, with one unreachable
	f.fn = func(node, _ string) (string, string, error) {
		if node == "n1" {
			return "", "", errors.New("refused")
		}
		return `{"found":false,"name":""}`, "", nil
	}
	_, err = c.FindVMHost(context.Background(), guid)
	if err == nil || !strings.Contains(err.Error(), "unreachable") {
		t.Errorf("err=%v", err)
	}
}

func TestEnsureVMRoleRunsOnHostNode(t *testing.T) {
	f := &fakeRunner{fn: func(node, script string) (string, string, error) {
		switch {
		case strings.Contains(script, "Get-VM -Id"):
			return map[bool]string{true: `{"found":true,"name":"v"}`, false: `{"found":false,"name":""}`}[node == "n2"], "", nil
		case strings.Contains(script, "Add-ClusterVirtualMachineRole"):
			if node != "n2" {
				t.Errorf("ensure ran on %s, want n2", node)
			}
			return `{"action":"replaced"}`, "", nil
		}
		t.Errorf("unexpected script")
		return "", "", nil
	}}
	c := New(f, []string{"n1", "n2", "n3"})
	act, err := c.EnsureVMRole(context.Background(), "vm01", guid)
	if err != nil || act != "replaced" {
		t.Errorf("act=%q err=%v", act, err)
	}
}

func TestCreateAffinityExists(t *testing.T) {
	f := &fakeRunner{fn: func(string, string) (string, string, error) { return `{"exists":true}`, "", nil }}
	c := New(f, []string{"n1"})
	err := c.CreateAffinity(context.Background(), "Zabbix Test Split", "DifferentNode", []string{"a"}, true, true)
	var e *ErrAffinityExists
	if !errors.As(err, &e) || !strings.Contains(err.Error(), "terraform import") {
		t.Errorf("err=%v", err)
	}
}

func TestResetOwnersUsesEmptyString(t *testing.T) {
	f := &fakeRunner{fn: func(string, string) (string, string, error) { return `{"exists":true}`, "", nil }}
	if err := New(f, []string{"n1"}).ResetOwners(context.Background(), "g"); err != nil {
		t.Fatal(err)
	}
	// Verified live: only -Owners '' clears; @() and $null fail parameter binding.
	if len(f.calls) != 1 || !strings.Contains(f.calls[0].script, "-Owners ''") ||
		strings.Contains(f.calls[0].script, "-Owners @()") {
		t.Errorf("unexpected reset script: %+v", f.calls)
	}
}

func TestReadOwnersMissingGroup(t *testing.T) {
	f := &fakeRunner{fn: func(string, string) (string, string, error) { return `{"exists":false,"owners":[]}`, "", nil }}
	_, ok, err := New(f, []string{"n1"}).ReadOwners(context.Background(), "g")
	if err != nil || ok {
		t.Errorf("ok=%v err=%v", ok, err)
	}
}

// ---- pinning ----

func selfSigned(t *testing.T) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "hv-node02"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return der
}

func TestPinVerifier(t *testing.T) {
	der := selfSigned(t)
	other := selfSigned(t)
	node := "hv-node02.example.com"
	pins := map[string]string{"HV-NODE02.example.com": strings.ToUpper(Fingerprint(der))}

	if err := PinVerifier(node, pins, false)([][]byte{der}, nil); err != nil {
		t.Errorf("matching pin rejected: %v", err)
	}
	if err := PinVerifier(node, pins, false)([][]byte{other}, nil); err == nil {
		t.Error("mismatched pin accepted")
	}
	if err := PinVerifier(node, pins, true)([][]byte{other}, nil); err == nil {
		t.Error("insecure must not bypass a configured pin")
	}
	if err := PinVerifier(node, pins, false)(nil, nil); err == nil {
		t.Error("no cert accepted")
	}
	// no pin for node: fail closed unless insecure
	if err := PinVerifier("hv-node03.example.com", pins, false)([][]byte{der}, nil); err == nil {
		t.Error("unpinned node accepted without insecure")
	}
	if err := PinVerifier("hv-node03.example.com", pins, true)([][]byte{der}, nil); err != nil {
		t.Errorf("insecure should allow unpinned: %v", err)
	}
	if NormalizeFingerprint(" AB:cd ef ") != "abcdef" {
		t.Error("NormalizeFingerprint")
	}
}

func TestPinnedTLSHandshake(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }))
	defer srv.Close()
	host := srv.Listener.Addr().String()
	hostOnly := strings.Split(host, ":")[0]
	good := map[string]string{hostOnly: Fingerprint(srv.Certificate().Raw)}
	bad := map[string]string{hostOnly: strings.Repeat("0", 64)}

	get := func(pins map[string]string, insecure bool) error {
		tr := &http.Transport{TLSClientConfig: PinnedTLSConfig(hostOnly, pins, insecure)}
		resp, err := (&http.Client{Transport: tr}).Get(srv.URL)
		if err == nil {
			resp.Body.Close()
		}
		return err
	}
	if err := get(good, false); err != nil {
		t.Errorf("good pin: %v", err)
	}
	if err := get(bad, false); err == nil {
		t.Error("bad pin accepted")
	}
	if err := get(nil, false); err == nil {
		t.Error("no pin accepted (should fail closed)")
	}
	if err := get(nil, true); err != nil {
		t.Errorf("insecure without pin: %v", err)
	}
}

func TestStderrIsError(t *testing.T) {
	warn := "#< CLIXML\n<Objs Version=\"1.1.0.1\"><S S=\"warning\">There were issues while creating the clustered role</S></Objs>"
	errx := "#< CLIXML\n<Objs Version=\"1.1.0.1\"><S S=\"Error\">boom</S></Objs>"
	cases := map[string]bool{"": false, "  \n": false, warn: false, errx: true, "plain text": true}
	for in, want := range cases {
		if got := StderrIsError(in); got != want {
			t.Errorf("StderrIsError(%q) = %v, want %v", in, got, want)
		}
	}
}
