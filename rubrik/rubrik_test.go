package rubrik

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type gqlReq struct {
	Query     string         `json:"query"`
	Variables map[string]any `json:"variables"`
	raw       map[string]json.RawMessage
}

// fake is an RSC stand-in. handle gets every GraphQL request and returns the
// "data" object.
type fake struct {
	t      *testing.T
	srv    *httptest.Server
	tokens atomic.Int32
	mu     sync.Mutex
	reqs   []gqlReq
	bearer []string
	handle func(r gqlReq) any
	errs   any
	status int
	creds  map[string]string
}

// gqlErrors returned by a fake handler is sent as a GraphQL "errors" response.
type gqlErrors []any

func newFake(t *testing.T) (*fake, *Client) {
	f := &fake{t: t}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/client_token":
			f.tokens.Add(1)
			if r.Method != "POST" || r.Header.Get("Content-Type") != "application/json" {
				t.Errorf("token request %s %v", r.Method, r.Header)
			}
			f.mu.Lock()
			_ = json.NewDecoder(r.Body).Decode(&f.creds)
			f.mu.Unlock()
			if f.status != 0 {
				http.Error(w, `{"message":"bad creds"}`, f.status)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"access_token": "tok-123"})
		case "/api/graphql":
			body, _ := io.ReadAll(r.Body)
			var q gqlReq
			_ = json.Unmarshal(body, &q)
			_ = json.Unmarshal(body, &q.raw)
			f.mu.Lock()
			f.reqs = append(f.reqs, q)
			f.bearer = append(f.bearer, r.Header.Get("Authorization"))
			f.mu.Unlock()
			if f.errs != nil {
				_ = json.NewEncoder(w).Encode(map[string]any{"errors": f.errs})
				return
			}
			res := f.handle(q)
			if e, ok := res.(gqlErrors); ok { // per-request GraphQL errors
				_ = json.NewEncoder(w).Encode(map[string]any{"errors": []any(e)})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": res})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f, New(f.srv.URL, "the-id", "the-secret")
}

func vmNodes(nodes ...map[string]any) any {
	if nodes == nil {
		nodes = []map[string]any{}
	}
	return map[string]any{"hypervVirtualMachines": map[string]any{"nodes": nodes}}
}

func vmNode(id, name string) map[string]any {
	return map[string]any{"id": id, "name": name, "effectiveSlaDomain": Named{"s1", "z_Gold"}, "slaAssignment": "Direct"}
}

func serversData(s ...Named) any {
	var edges []map[string]any
	for _, n := range s {
		edges = append(edges, map[string]any{"node": n})
	}
	return map[string]any{"hypervServersPaginated": map[string]any{"edges": edges}}
}

func TestAuthenticateExchangesCredentialsOnce(t *testing.T) {
	f, c := newFake(t)
	f.handle = func(gqlReq) any { return vmNodes() }
	for range 3 {
		if _, err := c.LookupVMs(context.Background(), "x"); err != nil {
			t.Fatal(err)
		}
	}
	if f.tokens.Load() != 1 || !reflect.DeepEqual(f.creds, map[string]string{"client_id": "the-id", "client_secret": "the-secret"}) {
		t.Errorf("tokens=%d creds=%v", f.tokens.Load(), f.creds)
	}
	for _, b := range f.bearer {
		if b != "Bearer tok-123" {
			t.Errorf("bearer %q", b)
		}
	}
}

func TestTokenExchangeIsSharedAcrossConcurrentReads(t *testing.T) {
	f, c := newFake(t)
	f.handle = func(gqlReq) any { return vmNodes(vmNode("v", "web01")) }
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := c.LookupVMs(context.Background(), "web01"); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if n := f.tokens.Load(); n != 1 {
		t.Errorf("token exchanges = %d, want 1", n)
	}
}

func TestAuthenticateFailure(t *testing.T) {
	f, c := newFake(t)
	f.status = 401
	_, err := c.LookupVMs(context.Background(), "x")
	if err == nil || !strings.Contains(err.Error(), "authentication failed") || !strings.Contains(err.Error(), "401") {
		t.Errorf("err=%v", err)
	}
}

func TestGraphQLErrorsAreFailures(t *testing.T) {
	f, c := newFake(t)
	f.errs = []map[string]string{{"message": "boom"}}
	if _, err := c.LookupVMs(context.Background(), "x"); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Errorf("err=%v", err)
	}
}

func TestLookupVMs(t *testing.T) {
	f, c := newFake(t)
	f.handle = func(q gqlReq) any {
		if !reflect.DeepEqual(q.Variables["name"], []any{"web01"}) || !strings.Contains(q.Query, "NAME_EXACT_MATCH") {
			t.Errorf("query %q vars %v", q.Query, q.Variables)
		}
		return vmNodes(vmNode("vm-1", "WEB01"), vmNode("vm-2", "web011"))
	}
	vms, err := c.LookupVMs(context.Background(), "web01")
	want := []VM{{ID: "vm-1", Name: "WEB01", SLAID: "s1", SLAName: "z_Gold", SLAAssignment: "Direct"}}
	if err != nil || !reflect.DeepEqual(vms, want) {
		t.Errorf("vms=%+v err=%v", vms, err)
	}
	// No effective SLA decodes to empty fields.
	f.handle = func(gqlReq) any { return vmNodes(map[string]any{"id": "v", "name": "n"}) }
	if vms, _ := c.LookupVMs(context.Background(), "n"); len(vms) != 1 || vms[0].SLAName != "" {
		t.Errorf("vms=%+v", vms)
	}
}

func TestHypervServersAndRefresh(t *testing.T) {
	f, c := newFake(t)
	f.handle = func(q gqlReq) any {
		if strings.Contains(q.Query, "mutation RefreshHypervServer") {
			return map[string]any{"refreshHypervServer": map[string]string{"id": "j", "status": "QUEUED"}}
		}
		return serversData(Named{"srv-1", "hv-node01"}, Named{"srv-2", "Hv-Node02"})
	}
	got, err := c.ListHypervServers(context.Background())
	if err != nil || !reflect.DeepEqual(got, []Named{{"srv-1", "hv-node01"}, {"srv-2", "Hv-Node02"}}) {
		t.Errorf("servers %v err=%v", got, err)
	}
	if _, has := f.reqs[0].raw["variables"]; has {
		t.Error("no variables expected")
	}
	if err := c.RefreshHypervServer(context.Background(), "srv-2"); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(f.reqs[1].Variables["input"], map[string]any{"id": "srv-2"}) {
		t.Errorf("refresh input %v", f.reqs[1].Variables)
	}
}

// ---- Finder -------------------------------------------------------------------

// clock is a fake time source: Sleep advances it without waiting.
type clock struct {
	t      time.Time
	sleeps []time.Duration
}

func (c *clock) finder(cl *Client) *Finder {
	return &Finder{C: cl,
		Now:   func() time.Time { return c.t },
		Sleep: func(_ context.Context, d time.Duration) { c.sleeps = append(c.sleeps, d); c.t = c.t.Add(d) }}
}

func newClock() *clock { return &clock{t: time.Unix(1_700_000_000, 0)} }

func (f *fake) count(sub string) (n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range f.reqs {
		if strings.Contains(r.Query, sub) {
			n++
		}
	}
	return
}

func TestFindImmediate(t *testing.T) {
	f, c := newFake(t)
	f.handle = func(gqlReq) any { return vmNodes(vmNode("vm-1", "web01")) }
	cl := newClock()
	vm, err := cl.finder(c).Find(context.Background(), "web01", "", true, time.Minute)
	if err != nil || vm.ID != "vm-1" || len(f.reqs) != 1 || len(cl.sleeps) != 0 {
		t.Errorf("vm=%+v err=%v reqs=%d", vm, err, len(f.reqs))
	}
}

func refreshingFake(t *testing.T, visibleAfterLookups int, servers ...Named) (*fake, *Client) {
	f, c := newFake(t)
	var lookups atomic.Int32
	f.handle = func(q gqlReq) any {
		switch {
		case strings.Contains(q.Query, "mutation RefreshHypervServer"):
			return map[string]any{"refreshHypervServer": map[string]string{"id": "j"}}
		case strings.Contains(q.Query, "ListHypervServers"):
			return serversData(servers...)
		}
		if int(lookups.Add(1)) > visibleAfterLookups {
			return vmNodes(vmNode("vm-9", "new01"))
		}
		return vmNodes()
	}
	return f, c
}

func TestFindRefreshesThenPollsUntilFound(t *testing.T) {
	// initial lookup + 2 polls miss, the third poll hits.
	f, c := refreshingFake(t, 3, Named{"srv-1", "HV-NODE01.ad.example.edu"}, Named{"srv-2", "HV-NODE02.ad.example.edu"})
	cl := newClock()
	vm, err := cl.finder(c).Find(context.Background(), "new01", "hv-node02", true, 10*time.Minute)
	if err != nil || vm == nil || vm.ID != "vm-9" {
		t.Fatalf("vm=%+v err=%v", vm, err)
	}
	if f.count("mutation RefreshHypervServer") != 1 {
		t.Error("expected one refresh")
	}
	var refresh gqlReq
	for _, r := range f.reqs {
		if strings.Contains(r.Query, "mutation") {
			refresh = r
		}
	}
	if !reflect.DeepEqual(refresh.Variables["input"], map[string]any{"id": "srv-2"}) {
		t.Errorf("refreshed %v", refresh.Variables)
	}
	if want := []time.Duration{5 * time.Second, 10 * time.Second, 20 * time.Second}; !reflect.DeepEqual(cl.sleeps, want[:2]) {
		t.Errorf("sleeps %v", cl.sleeps)
	}
}

func TestFindHostMatchesFQDNOrShortEitherSide(t *testing.T) {
	for _, tc := range []struct{ rsc, host string }{
		{"HV-NODE01", "hv-node01.ad.example.edu"}, {"hv-node01.ad.example.edu", "HV-NODE01"}, {"Hv-Node01", "hv-node01"},
	} {
		f, c := refreshingFake(t, 1, Named{"srv-1", tc.rsc})
		if _, err := newClock().finder(c).Find(context.Background(), "new01", tc.host, true, time.Minute); err != nil {
			t.Errorf("%+v: %v", tc, err)
		}
		if f.count("mutation") != 1 {
			t.Errorf("%+v: no refresh", tc)
		}
	}
}

func TestFindTimeout(t *testing.T) {
	f, c := refreshingFake(t, 1<<30, Named{"srv-1", "HV-NODE01"})
	cl := newClock()
	_, err := cl.finder(c).Find(context.Background(), "new01", "HV-NODE01", true, 90*time.Second)
	if err == nil || !strings.Contains(err.Error(), "VM new01 not visible in Rubrik after host refresh of HV-NODE01") {
		t.Fatalf("err=%v", err)
	}
	var total time.Duration
	for _, d := range cl.sleeps {
		total += d
	}
	if total > 90*time.Second || len(cl.sleeps) < 3 {
		t.Errorf("sleeps %v", cl.sleeps)
	}
	if f.count("mutation") != 1 {
		t.Error("refresh must run once, not per poll")
	}
}

func TestFindBackoffCaps(t *testing.T) {
	_, c := refreshingFake(t, 1<<30, Named{"srv-1", "H"})
	cl := newClock()
	_, _ = cl.finder(c).Find(context.Background(), "x", "H", true, 10*time.Minute)
	for _, d := range cl.sleeps {
		if d > pollMax {
			t.Errorf("sleep %v exceeds cap", d)
		}
	}
	if cl.sleeps[len(cl.sleeps)-2] != pollMax {
		t.Errorf("sleeps %v", cl.sleeps)
	}
}

func TestFindHostNotRegistered(t *testing.T) {
	f, c := refreshingFake(t, 1<<30, Named{"srv-1", "HV-NODE01"})
	_, err := newClock().finder(c).Find(context.Background(), "x", "OTHER", true, time.Minute)
	if err == nil || !strings.Contains(err.Error(), `"OTHER" is not registered`) || !strings.Contains(err.Error(), "HV-NODE01") {
		t.Errorf("err=%v", err)
	}
	if f.count("mutation") != 0 {
		t.Error("must not refresh")
	}
}

func TestFindNoHostOrRefreshDisabled(t *testing.T) {
	f, c := refreshingFake(t, 1<<30, Named{"srv-1", "H"})
	_, err := newClock().finder(c).Find(context.Background(), "x", "", true, time.Minute)
	if err == nil || !strings.Contains(err.Error(), "no host was given to rescan") {
		t.Errorf("err=%v", err)
	}
	_, err = newClock().finder(c).Find(context.Background(), "x", "H", false, time.Minute)
	if err == nil || !strings.Contains(err.Error(), "refresh_if_missing is false") {
		t.Errorf("err=%v", err)
	}
	if f.count("mutation")+f.count("ListHypervServers") != 0 {
		t.Error("no rescan expected")
	}
}

func TestFindAmbiguous(t *testing.T) {
	f, c := newFake(t)
	f.handle = func(gqlReq) any { return vmNodes(vmNode("a", "web01"), vmNode("b", "WEB01")) }
	_, err := newClock().finder(c).Find(context.Background(), "web01", "H", true, time.Minute)
	if err == nil || !strings.Contains(err.Error(), "2 Hyper-V VMs named") || !strings.Contains(err.Error(), "(a)") || !strings.Contains(err.Error(), "(b)") {
		t.Errorf("err=%v", err)
	}
}

// ---- credentials ---------------------------------------------------------------

const saJSON = `{"name":"svc","client_id":"cid","client_secret":"sec","access_token_uri":"https://acme.my.rubrik.com/api/client_token"}`

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestParseServiceAccountAndBaseURL(t *testing.T) {
	sa, err := ParseServiceAccount([]byte(saJSON))
	if err != nil || sa.ClientID != "cid" || sa.ClientSecret != "sec" || sa.Name != "svc" {
		t.Fatalf("%+v %v", sa, err)
	}
	if b, err := sa.BaseURL(); err != nil || b != "https://acme.my.rubrik.com" {
		t.Errorf("base %q %v", b, err)
	}
	for _, bad := range []string{`not json`, `{}`, `{"client_id":"a","client_secret":"b","access_token_uri":"nope"}`} {
		if _, err := ParseServiceAccount([]byte(bad)); err == nil {
			t.Errorf("%q should fail", bad)
		}
	}
}

func TestResolvePrecedence(t *testing.T) {
	dir := t.TempDir()
	mk := func(id string) string {
		p := filepath.Join(dir, id+".json")
		_ = os.WriteFile(p, []byte(strings.Replace(saJSON, `"cid"`, `"`+id+`"`, 1)), 0o600)
		return p
	}
	withID := func(id string) string { return strings.Replace(saJSON, `"cid"`, `"`+id+`"`, 1) }
	both := map[string]string{EnvCredentials: withID("env-json"), EnvFile: mk("env-file")}

	for _, tc := range []struct {
		name, attr string
		env        map[string]string
		want       string
	}{
		{"attribute JSON beats env", withID("attr"), both, "attr"},
		{"attribute path beats env", mk("attr-file"), both, "attr-file"},
		{"env JSON beats env file", "", both, "env-json"},
		{"env file alone", "", map[string]string{EnvFile: mk("env-file")}, "env-file"},
	} {
		sa, err := Resolve(tc.attr, env(tc.env), nil)
		if err != nil || sa.ClientID != tc.want {
			t.Errorf("%s: %+v %v", tc.name, sa, err)
		}
	}
	if _, err := Resolve("", env(nil), nil); err != ErrNoCredentials {
		t.Errorf("err=%v", err)
	}
	if _, err := Resolve("", env(map[string]string{EnvFile: filepath.Join(dir, "missing.json")}), nil); err == nil {
		t.Error("missing file should fail")
	}
}

func TestSharedReturnsOneClientPerAccount(t *testing.T) {
	sa, _ := ParseServiceAccount([]byte(saJSON))
	a, err := Shared(sa)
	b, _ := Shared(sa)
	if err != nil || a != b {
		t.Error("Shared must return the same client")
	}
	if a.BaseURL != "https://acme.my.rubrik.com" || a.ClientID != "cid" {
		t.Errorf("%+v", a)
	}
}

// RSC has answered refreshHypervServer with an internal error: that must not
// fail the lookup. The rescan is retried and the VM still found by polling.
func TestFindRefreshFailureIsOnlyAWarning(t *testing.T) {
	f, c := newFake(t)
	var refreshes, lookups atomic.Int32
	f.handle = func(q gqlReq) any {
		switch {
		case strings.Contains(q.Query, "mutation RefreshHypervServer"):
			if refreshes.Add(1) == 1 {
				return gqlErrors{map[string]any{"message": "An unexpected internal error occurred."}}
			}
			return map[string]any{"refreshHypervServer": map[string]string{"id": "j"}}
		case strings.Contains(q.Query, "ListHypervServers"):
			return serversData(Named{"srv-1", "HV-NODE13"})
		}
		if lookups.Add(1) > 3 {
			return vmNodes(vmNode("vm-9", "test02"))
		}
		return vmNodes()
	}
	cl := newClock()
	fd := cl.finder(c)
	var warned []string
	fd.Warn = func(format string, args ...any) { warned = append(warned, fmt.Sprintf(format, args...)) }
	vm, err := fd.Find(context.Background(), "test02", "HV-NODE13", true, 10*time.Minute)
	if err != nil || vm == nil || vm.ID != "vm-9" {
		t.Fatalf("vm=%+v err=%v", vm, err)
	}
	if refreshes.Load() != 2 || len(warned) != 1 || !strings.Contains(warned[0], "HV-NODE13") {
		t.Errorf("refreshes=%d warned=%v", refreshes.Load(), warned)
	}
}

func TestFindTimeoutReportsFailedRescan(t *testing.T) {
	f, c := newFake(t)
	f.handle = func(q gqlReq) any {
		switch {
		case strings.Contains(q.Query, "mutation RefreshHypervServer"):
			return gqlErrors{map[string]any{"message": "An unexpected internal error occurred."}}
		case strings.Contains(q.Query, "ListHypervServers"):
			return serversData(Named{"srv-1", "HV-NODE13"})
		}
		return vmNodes()
	}
	cl := newClock()
	_, err := cl.finder(c).Find(context.Background(), "test02", "HV-NODE13", true, 2*time.Minute)
	if err == nil || !strings.Contains(err.Error(), "not visible in Rubrik") || !strings.Contains(err.Error(), "last rescan failed") {
		t.Fatalf("err=%v", err)
	}
	if n := f.count("mutation RefreshHypervServer"); n != 1+refreshRetries {
		t.Errorf("rescans=%d, want %d", n, 1+refreshRetries)
	}
}
