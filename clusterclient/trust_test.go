package clusterclient

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func selfSignedPEM(t *testing.T) []byte {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "root"},
		NotBefore: time.Now(), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func TestResolveTrust(t *testing.T) {
	ca := selfSignedPEM(t)
	t.Setenv(EnvFingerprints, `{"hv1.x.edu":"AB:CD"}`)
	t.Setenv(EnvCACertPEM, string(ca))
	t.Setenv(EnvCACertPath, "")

	pins, got, err := ResolveTrust(nil, "")
	if err != nil || pins["hv1.x.edu"] != "AB:CD" || string(got) != string(ca) {
		t.Fatalf("from env: %v %v %q", pins, err, got)
	}
	// Configured pins win over the environment.
	if pins, _, _ := ResolveTrust(map[string]string{"hv2.x.edu": "EF"}, ""); len(pins) != 1 || pins["hv2.x.edu"] != "EF" {
		t.Errorf("configured pins: %v", pins)
	}
	// A path (configured or HYPERV_CACERT_PATH) wins over the PEM content.
	other := selfSignedPEM(t)
	p := filepath.Join(t.TempDir(), "ca.pem")
	os.WriteFile(p, other, 0o600)
	if _, got, err := ResolveTrust(nil, p); err != nil || string(got) != string(other) {
		t.Errorf("configured path: %v", err)
	}
	t.Setenv(EnvCACertPath, p)
	if _, got, err := ResolveTrust(nil, ""); err != nil || string(got) != string(other) {
		t.Errorf("env path: %v", err)
	}

	t.Setenv(EnvCACertPath, "")
	t.Setenv(EnvCACertPEM, "garbage")
	if _, _, err := ResolveTrust(nil, ""); err == nil {
		t.Error("an unparseable CA must be an error")
	}
	t.Setenv(EnvCACertPEM, "")
	t.Setenv(EnvFingerprints, "not json")
	if _, _, err := ResolveTrust(nil, ""); err == nil {
		t.Error("malformed HYPERV_TLS_FINGERPRINTS must be an error")
	}
}

func TestKeyIncludesCA(t *testing.T) {
	base := ConnConfig{Seeds: []string{"hv1.x.edu"}, User: "u", Password: "p"}
	withCA := base
	withCA.CACertPEM = selfSignedPEM(t)
	if base.Key() == withCA.Key() {
		t.Error("a different CA must give a different shared client")
	}
}
