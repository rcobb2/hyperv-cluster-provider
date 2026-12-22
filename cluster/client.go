package cluster

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Azure/go-ntlmssp"
	"github.com/masterzen/winrm"
	"github.com/masterzen/winrm/soap"
)

// Runner executes a PowerShell script on a node. A script that ran and failed
// must be reported as a *PSError; any other error is treated as a connection
// problem (and triggers node failover).
type Runner interface {
	Run(ctx context.Context, node, script string) (stdout, stderr string, err error)
}

// PSError is a PowerShell-level failure (non-zero exit or stderr output).
type PSError struct {
	Node     string
	ExitCode int
	Stderr   string
	Stdout   string
}

func (e *PSError) Error() string {
	msg := strings.TrimSpace(e.Stderr)
	if msg == "" {
		msg = strings.TrimSpace(e.Stdout)
	}
	return fmt.Sprintf("PowerShell error on %s (exit %d): %s", e.Node, e.ExitCode, msg)
}

// IsPSError reports whether err is (or wraps) a *PSError.
func IsPSError(err error) bool {
	var p *PSError
	return errors.As(err, &p)
}

// Cluster runs scripts against the hv-cluster01 nodes with failover.
type Cluster struct {
	runner Runner
	nodes  []string

	mu     sync.Mutex
	cached string
	// dead holds nodes that failed to connect during this provider run, so
	// parallel resource reads don't each wait out the dial timeout (hv-node03
	// drops 5986 traffic rather than refusing it).
	dead map[string]bool
	// probe serialises the first node search so concurrent callers reuse its
	// result instead of all probing the same dead node at once.
	probe sync.Mutex
}

// New returns a Cluster over the ordered node list.
func New(r Runner, nodes []string) *Cluster {
	return &Cluster{runner: r, nodes: append([]string(nil), nodes...), dead: map[string]bool{}}
}

// On runs script on a specific node. Connection errors are returned as-is.
func (c *Cluster) On(ctx context.Context, node, script string) (string, error) {
	stdout, stderr, err := c.runner.Run(ctx, node, script)
	if err != nil {
		return "", err
	}
	if StderrIsError(stderr) {
		return "", &PSError{Node: node, Stderr: stderr, Stdout: stdout}
	}
	return stdout, nil
}

// StderrIsError reports whether stderr from a script that exited 0 holds a
// real error. powershell.exe serialises non-output streams to stderr as
// CLIXML; warning/progress/verbose records are not failures (seen live:
// Add-ClusterVirtualMachineRole warns "issues ... may prevent it from
// starting" for a powered-off VM and still succeeds). Terminating errors exit
// non-zero ($ErrorActionPreference = 'Stop') and are caught by the runner.
func StderrIsError(stderr string) bool {
	s := strings.TrimSpace(stderr)
	if s == "" {
		return false
	}
	if !strings.HasPrefix(s, "#< CLIXML") {
		return true
	}
	return strings.Contains(s, `S="Error"`)
}

// Any runs a cluster-wide script on the first node that connects (cached node
// first). Connection/TLS errors move on to the next node; PowerShell errors
// return immediately.
func (c *Cluster) Any(ctx context.Context, script string) (string, error) {
	c.mu.Lock()
	haveCached := c.cached != ""
	c.mu.Unlock()
	if !haveCached {
		c.probe.Lock()
		defer c.probe.Unlock()
	}
	c.mu.Lock()
	order := make([]string, 0, len(c.nodes)+1)
	if c.cached != "" {
		order = append(order, c.cached)
	}
	for _, n := range c.nodes {
		if n != c.cached && !c.dead[n] {
			order = append(order, n)
		}
	}
	c.mu.Unlock()

	var errs []string
	for _, n := range order {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		out, err := c.On(ctx, n, script)
		if err == nil {
			c.mu.Lock()
			c.cached = n
			c.mu.Unlock()
			return out, nil
		}
		if IsPSError(err) {
			return "", err
		}
		errs = append(errs, fmt.Sprintf("%s: %v", n, err))
		log.Printf("[WARN][hyperv] %s marked unreachable for this run: %v", n, err)
		c.mu.Lock()
		if c.cached == n {
			c.cached = ""
		}
		c.dead[n] = true
		c.mu.Unlock()
	}
	return "", fmt.Errorf("no cluster node reachable: %s", strings.Join(errs, "; "))
}

// FindVMHost iterates the nodes running Get-VM -Id locally and returns the
// node hosting the VM. Unreachable nodes are skipped; if the VM is not found
// and some nodes were unreachable the error says so.
func (c *Cluster) FindVMHost(ctx context.Context, vmID string) (string, error) {
	script, err := ScriptFindVM(vmID)
	if err != nil {
		return "", err
	}
	var unreachable []string
	for _, n := range c.nodes {
		c.mu.Lock()
		skip := c.dead[n]
		c.mu.Unlock()
		if skip {
			unreachable = append(unreachable, n+" (unreachable earlier in this run)")
			continue
		}
		out, err := c.On(ctx, n, script)
		if err != nil {
			if IsPSError(err) {
				return "", err
			}
			c.mu.Lock()
			c.dead[n] = true
			c.mu.Unlock()
			unreachable = append(unreachable, fmt.Sprintf("%s (%v)", n, err))
			continue
		}
		var r findVMResult
		if err := ParseJSON(out, &r); err != nil {
			return "", err
		}
		if r.Found {
			return n, nil
		}
	}
	if len(unreachable) > 0 {
		return "", fmt.Errorf("VM %s not found on reachable nodes; unreachable: %s", vmID, strings.Join(unreachable, "; "))
	}
	return "", fmt.Errorf("VM %s not found on any cluster node", vmID)
}

// ---- WinRM runner with certificate pinning ------------------------------

// dialTimeout bounds the TCP connect so a node that drops packets (rather
// than refusing) fails over quickly; WinRM calls themselves use Config.Timeout.
const dialTimeout = 5 * time.Second

// ConnError marks a failure to reach or talk to a node (as opposed to a
// script that ran and failed). It is what triggers failover and dead-node
// marking.
type ConnError struct {
	Node string
	Err  error
}

func (e *ConnError) Error() string { return e.Err.Error() }
func (e *ConnError) Unwrap() error { return e.Err }

// IsConnError reports whether err is (or wraps) a *ConnError.
func IsConnError(err error) bool {
	var c *ConnError
	return errors.As(err, &c)
}

// Config configures the WinRM runner.
type Config struct {
	Username     string
	Password     string
	Port         int
	Fingerprints map[string]string // node -> lowercase hex SHA-256 of leaf cert DER
	CARoots      *x509.CertPool    // a node without a pin is trusted if its chain verifies to these
	Insecure     bool              // skip the pin check when a node has no pin
	Timeout      time.Duration
}

// Fingerprint returns the lowercase hex SHA-256 of a DER certificate.
func Fingerprint(der []byte) string {
	sum := sha256.Sum256(der)
	return hex.EncodeToString(sum[:])
}

// NormalizeFingerprint lowercases and strips ':' and spaces.
func NormalizeFingerprint(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	s = strings.ReplaceAll(s, ":", "")
	return strings.ReplaceAll(s, " ", "")
}

// PinVerifier returns a tls.Config.VerifyPeerCertificate that checks the leaf
// certificate against the pin for node. It fails closed when node has no pin
// unless insecure is true.
func PinVerifier(node string, pins map[string]string, insecure bool) func([][]byte, [][]*x509.Certificate) error {
	return TrustVerifier(node, pins, nil, insecure)
}

// TrustVerifier is PinVerifier with a CA as the second way to trust a node: a
// node with a pin must match it; a node without one must present a chain that
// verifies to roots for its own name. With neither, it fails closed unless
// insecure is true.
func TrustVerifier(node string, pins map[string]string, roots *x509.CertPool, insecure bool) func([][]byte, [][]*x509.Certificate) error {
	want, ok := "", false
	for k, v := range pins {
		if strings.EqualFold(k, node) {
			want, ok = NormalizeFingerprint(v), true
			break
		}
	}
	return func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
		if !ok && roots != nil {
			return verifyChain(node, rawCerts, roots)
		}
		if !ok {
			if insecure {
				return nil
			}
			return fmt.Errorf("no tls_fingerprints pin configured for %s (set one, configure a CA, or insecure = true)", node)
		}
		if len(rawCerts) == 0 {
			return fmt.Errorf("%s presented no certificate", node)
		}
		got := Fingerprint(rawCerts[0])
		if subtle.ConstantTimeCompare([]byte(got), []byte(want)) != 1 {
			return fmt.Errorf("certificate fingerprint mismatch for %s: got %s, pinned %s", node, got, want)
		}
		return nil
	}
}

// verifyChain checks that the leaf presented by node chains to roots (any
// further certificates are intermediates) and is valid for node's name.
func verifyChain(node string, rawCerts [][]byte, roots *x509.CertPool) error {
	if len(rawCerts) == 0 {
		return fmt.Errorf("%s presented no certificate", node)
	}
	certs := make([]*x509.Certificate, len(rawCerts))
	for i, raw := range rawCerts {
		c, err := x509.ParseCertificate(raw)
		if err != nil {
			return fmt.Errorf("%s: parsing certificate: %w", node, err)
		}
		certs[i] = c
	}
	inter := x509.NewCertPool()
	for _, c := range certs[1:] {
		inter.AddCert(c)
	}
	if _, err := certs[0].Verify(x509.VerifyOptions{
		DNSName: node, Roots: roots, Intermediates: inter,
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}); err != nil {
		return fmt.Errorf("%s: certificate not trusted by the configured CA: %w", node, err)
	}
	return nil
}

// CertPool parses PEM CA certificates (the configured CA bundle).
func CertPool(pemData []byte) (*x509.CertPool, error) {
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pemData) {
		return nil, fmt.Errorf("no PEM certificate found in the CA bundle")
	}
	return pool, nil
}

// PinnedTLSConfig builds the tls.Config: standard chain verification is
// replaced by the pin check (InsecureSkipVerify + VerifyPeerCertificate).
func PinnedTLSConfig(node string, pins map[string]string, insecure bool) *tls.Config {
	return TrustedTLSConfig(node, pins, nil, insecure)
}

// TrustedTLSConfig is PinnedTLSConfig with a CA (see TrustVerifier).
func TrustedTLSConfig(node string, pins map[string]string, roots *x509.CertPool, insecure bool) *tls.Config {
	return &tls.Config{
		MinVersion:            tls.VersionTLS12,
		ServerName:            node,
		InsecureSkipVerify:    true, //nolint:gosec // replaced by VerifyPeerCertificate (pin or CA chain)
		VerifyPeerCertificate: TrustVerifier(node, pins, roots, insecure),
	}
}

// pinnedNTLM is a winrm.Transporter: NTLM (go-ntlmssp) over an http.Transport
// that uses TrustedTLSConfig. winrm's ClientNTLM cannot take a custom
// tls.Config (its transport is built internally and the dial hook sits below
// TLS), so this is used instead. Over HTTPS no message sealing is needed.
//
// NTLM authenticates a TCP connection, and go-ntlmssp sends each request's
// anonymous / negotiate / authenticate legs as separate round trips. Through
// one shared multi-connection pool, concurrent requests can put the negotiate
// and authenticate legs on different connections and the node answers 401
// (seen live: every concurrent plan read failing on the nodes hosting the
// VMs). So each request checks out a lane, a transport with a single
// connection, and all its legs go over that connection.
type pinnedNTLM struct {
	node     string
	user     string
	password string
	cfg      Config

	url   string
	lanes chan *http.Client
}

// ntlmLanes is the concurrent requests per node. Must be >1: inline execution
// sends stdin (Send) while a long-poll Receive is in flight; with one lane the
// Receive can hold it and Send never goes out, so PowerShell waits on stdin
// forever (seen live on hv-node12: ~half of stdin runs hung until timeout).
const ntlmLanes = 4

func (t *pinnedNTLM) Transport(ep *winrm.Endpoint) error {
	t.url = "https://" + net.JoinHostPort(ep.Host, strconv.Itoa(ep.Port)) + "/wsman"
	t.lanes = make(chan *http.Client, ntlmLanes)
	for i := 0; i < ntlmLanes; i++ {
		tr := &http.Transport{
			Proxy:                 nil,
			TLSClientConfig:       TrustedTLSConfig(t.node, t.cfg.Fingerprints, t.cfg.CARoots, t.cfg.Insecure),
			DialContext:           (&net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second}).DialContext,
			ResponseHeaderTimeout: ep.Timeout,
			MaxConnsPerHost:       1, // one connection per lane: the NTLM legs cannot be split
			MaxIdleConnsPerHost:   1,
		}
		t.lanes <- &http.Client{Transport: ntlmssp.Negotiator{RoundTripper: tr}}
	}
	return nil
}

func (t *pinnedNTLM) Post(_ *winrm.Client, request *soap.SoapMessage) (string, error) {
	req, err := http.NewRequest(http.MethodPost, t.url, strings.NewReader(request.String()))
	if err != nil {
		return "", fmt.Errorf("creating request: %w", err)
	}
	req.Header.Set("Content-Type", "application/soap+xml;charset=UTF-8")
	req.SetBasicAuth(t.user, t.password)
	client := <-t.lanes
	defer func() { t.lanes <- client }()
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("winrm request: %w", err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", fmt.Errorf("reading response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("http error %d: %s", resp.StatusCode, faultSummary(string(data)))
	}
	if !strings.Contains(resp.Header.Get("Content-Type"), "application/soap+xml") {
		return "", fmt.Errorf("invalid content type %q", resp.Header.Get("Content-Type"))
	}
	return string(data), nil
}

// WinRMRunner implements Runner over WinRM (NTLM, HTTPS, pinned certs).
type WinRMRunner struct {
	cfg Config

	mu      sync.Mutex
	clients map[string]*winrm.Client

	// withInput is a test seam for the stdin-carrying WinRM call; nil means
	// use the real pinned client.
	withInput func(ctx context.Context, node, cmd string, stdin io.Reader, out, errw io.Writer) (int, error)
}

// NewWinRMRunner returns a runner; connections are made lazily per node.
func NewWinRMRunner(cfg Config) *WinRMRunner {
	if cfg.Port == 0 {
		cfg.Port = 5986
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = 120 * time.Second
	}
	return &WinRMRunner{cfg: cfg, clients: map[string]*winrm.Client{}}
}

func (r *WinRMRunner) client(node string) (*winrm.Client, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if c, ok := r.clients[node]; ok {
		return c, nil
	}
	ep := winrm.NewEndpoint(node, r.cfg.Port, true, false, nil, nil, nil, r.cfg.Timeout)
	p := *winrm.DefaultParameters // copy: don't mutate the shared default
	params := &p
	params.TransportDecorator = func() winrm.Transporter {
		return &pinnedNTLM{node: node, user: r.cfg.Username, password: r.cfg.Password, cfg: r.cfg}
	}
	c, err := winrm.NewClientWithParameters(ep, r.cfg.Username, r.cfg.Password, params)
	if err != nil {
		return nil, err
	}
	r.clients[node] = c
	return c, nil
}

// Run implements Runner.
func (r *WinRMRunner) Run(ctx context.Context, node, script string) (string, string, error) {
	if len(script) > MaxScriptBytes {
		return "", "", &PSError{Node: node, Stderr: fmt.Sprintf("script too large (%d bytes)", len(script))}
	}
	c, err := r.client(node)
	if err != nil {
		return "", "", &ConnError{Node: node, Err: err}
	}
	ctx, cancel := context.WithTimeout(ctx, r.cfg.Timeout)
	defer cancel()
	var out, errb bytes.Buffer
	code, err := c.RunWithContext(ctx, CommandLine(script), &out, &errb)
	if err != nil {
		err = fmt.Errorf("%s: %w", node, err)
		if ctx.Err() == nil {
			err = &ConnError{Node: node, Err: err}
		}
		return out.String(), errb.String(), err
	}
	if code != 0 {
		return out.String(), errb.String(), &PSError{Node: node, ExitCode: code, Stderr: errb.String(), Stdout: out.String()}
	}
	return out.String(), errb.String(), nil
}

// RunInline runs a script of any size without uploading a file: the command
// line is the fixed InlineCommandLine bootstrap and the script itself travels
// on stdin. Non-zero exit is a *PSError; stderr from an exit-0 run is returned
// for the caller to judge with StderrIsError.
func (r *WinRMRunner) RunInline(ctx context.Context, node, script string) (string, string, error) {
	ctx, cancel := context.WithTimeout(ctx, r.cfg.Timeout)
	defer cancel()
	var out, errb bytes.Buffer
	var code int
	var err error
	if r.withInput != nil {
		code, err = r.withInput(ctx, node, InlineCommandLine(), strings.NewReader(InlineStdin(script)), &out, &errb)
	} else {
		var c *winrm.Client
		c, err = r.client(node)
		if err != nil {
			return "", "", &ConnError{Node: node, Err: err}
		}
		code, err = c.RunWithContextWithInput(ctx, InlineCommandLine(), &out, &errb, strings.NewReader(InlineStdin(script)))
	}
	if err != nil {
		err = fmt.Errorf("%s: %w", node, err)
		if ctx.Err() == nil { // our own timeout/cancel is not a dead node
			err = &ConnError{Node: node, Err: err}
		}
		return out.String(), errb.String(), err
	}
	if code != 0 {
		return out.String(), errb.String(), &PSError{Node: node, ExitCode: code, Stderr: errb.String(), Stdout: out.String()}
	}
	return out.String(), errb.String(), nil
}

// Client returns the pinned WinRM client for node (created lazily), for
// callers that need file transfer through the same transport.
func (r *WinRMRunner) Client(node string) (*winrm.Client, error) { return r.client(node) }

// Nodes returns the ordered node list.
func (c *Cluster) Nodes() []string { return append([]string(nil), c.nodes...) }

// IsDead reports whether node failed to connect earlier in this run.
func (c *Cluster) IsDead(node string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.dead[node]
}

// MarkDead records node as unreachable for the rest of the run.
func (c *Cluster) MarkDead(node string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.dead[node] = true
	if c.cached == node {
		c.cached = ""
	}
}
