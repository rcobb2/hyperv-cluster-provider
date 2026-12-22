package cluster

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"strings"
	"testing"
	"time"
)

// testCA returns a CA certificate (PEM) and a function issuing server leaves
// for a DNS name, signed by it.
func testCA(t *testing.T, name string) (caPEM []byte, issue func(dns string) []byte) {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	ca, _ := x509.ParseCertificate(der)
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), func(dns string) []byte {
		lk, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		lt := &x509.Certificate{
			SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: dns}, DNSNames: []string{dns},
			NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
			KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		}
		d, err := x509.CreateCertificate(rand.Reader, lt, ca, &lk.PublicKey, key)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
}

func TestTrustVerifierCA(t *testing.T) {
	caPEM, issue := testCA(t, "Example Test Root")
	roots, err := CertPool(caPEM)
	if err != nil {
		t.Fatal(err)
	}
	node := "hv-node02.example.com"
	leaf := issue(node)

	if err := TrustVerifier(node, nil, roots, false)([][]byte{leaf}, nil); err != nil {
		t.Errorf("CA-issued leaf must be trusted: %v", err)
	}
	if err := TrustVerifier("hv-node12.example.com", nil, roots, false)([][]byte{leaf}, nil); err == nil {
		t.Error("a leaf for another name must be refused")
	}
	_, otherIssue := testCA(t, "Other Root")
	if err := TrustVerifier(node, nil, roots, false)([][]byte{otherIssue(node)}, nil); err == nil || !strings.Contains(err.Error(), "not trusted by the configured CA") {
		t.Errorf("a leaf from another CA must be refused: %v", err)
	}
	if err := TrustVerifier(node, nil, roots, false)(nil, nil); err == nil {
		t.Error("no certificate must be refused")
	}
	// A pin, when present, decides: the CA does not override a mismatch.
	pins := map[string]string{node: Fingerprint(issue(node))}
	if err := TrustVerifier(node, pins, roots, false)([][]byte{leaf}, nil); err == nil || !strings.Contains(err.Error(), "fingerprint mismatch") {
		t.Errorf("pin must win over the CA: %v", err)
	}
	// No pin, no CA, not insecure: fail closed (unchanged behaviour).
	if err := TrustVerifier(node, nil, nil, false)([][]byte{leaf}, nil); err == nil {
		t.Error("no pin and no CA must fail closed")
	}
	if _, err := CertPool([]byte("not pem")); err == nil {
		t.Error("CertPool must reject non-PEM input")
	}
}
