package clusterclient

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/rcobb2/hyperv-cluster-provider/cluster"
)

// Environment variables for the cluster's TLS trust, so trust can come from a
// secret store at run time instead of the provider block:
//
//	HYPERV_TLS_FINGERPRINTS  JSON object, node FQDN -> SHA-256 leaf fingerprint
//	HYPERV_CACERT_PEM        PEM CA certificate(s) (content)
//	HYPERV_CACERT_PATH       PEM CA certificate(s) (file; the cacert_path default)
const (
	EnvFingerprints = "HYPERV_TLS_FINGERPRINTS"
	EnvCACertPEM    = "HYPERV_CACERT_PEM"
	EnvCACertPath   = "HYPERV_CACERT_PATH"
)

// ResolveTrust returns the pins and CA bundle for cluster mode. Configured
// values win: pins from tls_fingerprints, else HYPERV_TLS_FINGERPRINTS; the CA
// from caPath (cacert_path), else HYPERV_CACERT_PATH, else HYPERV_CACERT_PEM.
// Both halves of the muxed provider call this, so their ConnConfig (and with
// it the shared client) agree.
func ResolveTrust(pins map[string]string, caPath string) (map[string]string, []byte, error) {
	if len(pins) == 0 {
		if v := os.Getenv(EnvFingerprints); v != "" {
			pins = map[string]string{}
			if err := json.Unmarshal([]byte(v), &pins); err != nil {
				return nil, nil, fmt.Errorf("%s must be a JSON object of node FQDN to fingerprint: %w", EnvFingerprints, err)
			}
		}
	}
	if caPath == "" {
		caPath = os.Getenv(EnvCACertPath)
	}
	var ca []byte
	switch {
	case caPath != "":
		b, err := os.ReadFile(caPath)
		if err != nil {
			return nil, nil, fmt.Errorf("reading the CA bundle: %w", err)
		}
		ca = b
	case os.Getenv(EnvCACertPEM) != "":
		ca = []byte(os.Getenv(EnvCACertPEM))
	}
	if len(ca) > 0 {
		if _, err := cluster.CertPool(ca); err != nil {
			return nil, nil, err
		}
	}
	return pins, ca, nil
}
