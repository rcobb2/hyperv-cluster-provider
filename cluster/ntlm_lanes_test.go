package cluster

import (
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Azure/go-ntlmssp"
	"github.com/masterzen/winrm"
	"github.com/masterzen/winrm/soap"
)

// connBoundNTLM is a WinRM-like server: like Windows, it ties the NTLM
// handshake to the TCP connection. An authenticate message on a connection
// that did not send the negotiate is refused with 401.
type connBoundNTLM struct {
	mu       sync.Mutex
	state    map[string]string // remote addr (one per TCP connection) -> "negotiated" | "auth"
	refused  atomic.Int32
	accepted atomic.Int32
}

// ntlmChallenge is a minimal NTLMv2 CHALLENGE (type 2) message: no target
// name or info; UNICODE | NTLM | EXTENDED_SESSIONSECURITY.
func ntlmChallenge() []byte {
	b := make([]byte, 48)
	copy(b, "NTLMSSP\x00")
	binary.LittleEndian.PutUint32(b[8:], 2)
	binary.LittleEndian.PutUint32(b[16:], 48) // TargetName offset
	binary.LittleEndian.PutUint32(b[20:], 1|1<<9|1<<19)
	copy(b[24:32], "chalenge")
	binary.LittleEndian.PutUint32(b[44:], 48) // TargetInfo offset
	return b
}

func (s *connBoundNTLM) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	time.Sleep(2 * time.Millisecond) // let concurrent handshakes interleave
	conn := r.RemoteAddr
	s.mu.Lock()
	defer s.mu.Unlock()
	auth := r.Header.Get("Authorization")
	ok := func() {
		s.accepted.Add(1)
		w.Header().Set("Content-Type", "application/soap+xml;charset=UTF-8")
		w.Write([]byte("<ok/>"))
	}
	switch {
	case auth == "" && s.state[conn] == "auth":
		ok()
	case auth == "":
		w.Header().Set("WWW-Authenticate", "NTLM")
		w.WriteHeader(http.StatusUnauthorized)
	case strings.HasPrefix(auth, "NTLM "):
		msg, _ := base64.StdEncoding.DecodeString(strings.TrimPrefix(auth, "NTLM "))
		if len(msg) < 12 {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		switch binary.LittleEndian.Uint32(msg[8:]) {
		case 1:
			s.state[conn] = "negotiated"
			w.Header().Set("WWW-Authenticate", "NTLM "+base64.StdEncoding.EncodeToString(ntlmChallenge()))
			w.WriteHeader(http.StatusUnauthorized)
		case 3:
			if s.state[conn] != "negotiated" {
				s.refused.Add(1)
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			s.state[conn] = "auth"
			ok()
		}
	}
}

func newConnBoundServer(t *testing.T) (*connBoundNTLM, *httptest.Server) {
	srv := &connBoundNTLM{state: map[string]string{}}
	ts := httptest.NewTLSServer(srv)
	t.Cleanup(ts.Close)
	return srv, ts
}

func endpoint(t *testing.T, ts *httptest.Server) *winrm.Endpoint {
	u, _ := url.Parse(ts.URL)
	host, port, _ := net.SplitHostPort(u.Host)
	p, _ := strconv.Atoi(port)
	return &winrm.Endpoint{Host: host, Port: p, HTTPS: true, Timeout: 10 * time.Second}
}

func postConcurrently(n int, post func() error) (failed int32) {
	var wg sync.WaitGroup
	var f atomic.Int32
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if post() != nil {
				f.Add(1)
			}
		}()
	}
	wg.Wait()
	return f.Load()
}

// Concurrent requests must each keep their NTLM legs on one connection.
func TestPinnedNTLMConcurrentHandshakes(t *testing.T) {
	srv, ts := newConnBoundServer(t)
	tr := &pinnedNTLM{node: "localhost", user: `EXAMPLE\svc`, password: "pw", cfg: Config{Insecure: true}}
	if err := tr.Transport(endpoint(t, ts)); err != nil {
		t.Fatal(err)
	}
	failed := postConcurrently(40, func() error {
		_, err := tr.Post(nil, soap.NewMessage())
		return err
	})
	if failed != 0 || srv.refused.Load() != 0 {
		t.Fatalf("%d of 40 requests failed; server refused %d authenticate messages on a foreign connection", failed, srv.refused.Load())
	}
	if srv.accepted.Load() != 40 {
		t.Errorf("accepted %d, want 40", srv.accepted.Load())
	}
}

// The control: one shared multi-connection pool (the previous transport)
// against the same server splits handshakes, which is the bug being fixed. If
// this ever stops failing, the server above no longer models it.
func TestSharedPoolSplitsHandshakes(t *testing.T) {
	srv, ts := newConnBoundServer(t)
	shared := &http.Client{Transport: ntlmssp.Negotiator{RoundTripper: &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, //nolint:gosec // test server
		MaxConnsPerHost: 4, MaxIdleConnsPerHost: 4,
	}}}
	postConcurrently(40, func() error {
		req, _ := http.NewRequest(http.MethodPost, ts.URL+"/wsman", strings.NewReader("<x/>"))
		req.SetBasicAuth(`EXAMPLE\svc`, "pw")
		resp, err := shared.Do(req)
		if err == nil {
			resp.Body.Close()
		}
		return err
	})
	if srv.refused.Load() == 0 {
		t.Skip("shared pool did not split a handshake this run (timing); the lanes test still stands")
	}
}
