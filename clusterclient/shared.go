package clusterclient

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rcobb2/hyperv-cluster-provider/cluster"
)

// ConnConfig is the effective connection configuration of one provider block.
// Two blocks with equal ConnConfig share one ClusterClient.
type ConnConfig struct {
	Seeds        []string
	User         string
	Password     string
	Port         int
	Insecure     bool
	Fingerprints map[string]string
	CACertPEM    []byte // nodes without a pin are trusted if their chain verifies to this CA
	Timeout      time.Duration
}

// Key is a canonical fingerprint of the configuration: a SHA-256 over a
// length-prefixed encoding of every field. The password only enters the hash,
// so the key (kept in the registry and safe to log) never holds it in clear.
// Seed order is significant (it is the discovery order); pins are sorted, node
// names lower-cased and fingerprints normalised.
func (c ConnConfig) Key() string {
	if c.Port == 0 {
		c.Port = 5986 // the runner's defaults, so "unset" and "explicit default" agree
	}
	if c.Timeout == 0 {
		c.Timeout = 120 * time.Second
	}
	h := sha256.New()
	put := func(s string) {
		h.Write([]byte(strconv.Itoa(len(s))))
		h.Write([]byte{':'})
		h.Write([]byte(s))
	}
	put(strconv.Itoa(len(c.Seeds)))
	for _, s := range c.Seeds {
		put(strings.ToLower(s))
	}
	put(c.User)
	pw := sha256.Sum256([]byte(c.Password))
	put(hex.EncodeToString(pw[:]))
	put(strconv.Itoa(c.Port))
	put(strconv.FormatBool(c.Insecure))
	nodes := make([]string, 0, len(c.Fingerprints))
	pins := map[string]string{}
	for n, p := range c.Fingerprints {
		n = strings.ToLower(n)
		nodes = append(nodes, n)
		pins[n] = cluster.NormalizeFingerprint(p)
	}
	sort.Strings(nodes)
	put(strconv.Itoa(len(nodes)))
	for _, n := range nodes {
		put(n)
		put(pins[n])
	}
	put(strconv.FormatInt(int64(c.Timeout), 10))
	ca := sha256.Sum256(c.CACertPEM)
	put(hex.EncodeToString(ca[:]))
	return hex.EncodeToString(h.Sum(nil))
}

var (
	sharedMu sync.Mutex
	shared   = map[string]*ClusterClient{}
)

// Shared returns the process-wide lazy ClusterClient for cfg, creating it on
// first use. Both halves of the muxed provider (SDKv2 and framework) call it
// from Configure, so discovery, the per-run VM inventory and dead-node memory
// are shared by identical provider configurations. It contacts no host:
// newRunner only builds the transport (nil means the pinned WinRM runner) and
// is called at most once per distinct configuration.
func Shared(cfg ConnConfig, newRunner func(cluster.Config) NodeRunner) *ClusterClient {
	key := cfg.Key()
	sharedMu.Lock()
	defer sharedMu.Unlock()
	if cc, ok := shared[key]; ok {
		return cc
	}
	var runner NodeRunner
	var roots *x509.CertPool
	if len(cfg.CACertPEM) > 0 {
		roots, _ = cluster.CertPool(cfg.CACertPEM) // validated by ResolveTrust
	}
	ccfg := cluster.Config{
		Username: cfg.User, Password: cfg.Password, Port: cfg.Port,
		Fingerprints: cfg.Fingerprints, CARoots: roots, Insecure: cfg.Insecure, Timeout: cfg.Timeout,
	}
	if newRunner != nil {
		runner = newRunner(ccfg)
	} else {
		runner = cluster.NewWinRMRunner(ccfg)
	}
	cc := NewLazyClient(SetupConfig{
		Seeds: append([]string(nil), cfg.Seeds...), Fingerprints: cfg.Fingerprints,
		Insecure: cfg.Insecure, CATrusted: roots != nil, Runner: runner,
	})
	shared[key] = cc
	return cc
}

// ResetShared drops every shared client (tests only).
func ResetShared() {
	sharedMu.Lock()
	defer sharedMu.Unlock()
	shared = map[string]*ClusterClient{}
}
