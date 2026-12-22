package fwprovider

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/providerserver"
	"github.com/hashicorp/terraform-plugin-go/tfprotov6"
	"github.com/hashicorp/terraform-plugin-go/tftypes"

	"github.com/rcobb2/hyperv-cluster-provider/cluster"
	"github.com/rcobb2/hyperv-cluster-provider/clusterclient"
	"github.com/rcobb2/hyperv-cluster-provider/rubrik"
)

// rsc is an RSC fake: visibleAfter VM lookups miss, then VMs (name → ids) appear.
type rsc struct {
	mu           sync.Mutex
	srv          *httptest.Server
	tokens       int
	lookups      int
	refreshed    []string
	visibleAfter int
	vms          map[string][]string // VM name (lower case) → object ids
	servers      []map[string]string
}

func newRSC(t *testing.T) *rsc {
	r := &rsc{vms: map[string][]string{}, servers: []map[string]string{{"id": "srv-1", "name": "HV1.example.edu"}}}
	r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		defer r.mu.Unlock()
		switch req.URL.Path {
		case "/api/client_token":
			r.tokens++
			_ = json.NewEncoder(w).Encode(map[string]string{"access_token": "tok"})
		case "/api/graphql":
			var q struct {
				Query     string         `json:"query"`
				Variables map[string]any `json:"variables"`
			}
			_ = json.NewDecoder(req.Body).Decode(&q)
			var data any
			switch {
			case strings.Contains(q.Query, "mutation RefreshHypervServer"):
				r.refreshed = append(r.refreshed, q.Variables["input"].(map[string]any)["id"].(string))
				data = map[string]any{"refreshHypervServer": map[string]string{"id": "j"}}
			case strings.Contains(q.Query, "ListHypervServers"):
				var edges []map[string]any
				for _, s := range r.servers {
					edges = append(edges, map[string]any{"node": s})
				}
				data = map[string]any{"hypervServersPaginated": map[string]any{"edges": edges}}
			default:
				r.lookups++
				nodes := []map[string]any{}
				if r.lookups > r.visibleAfter {
					name := q.Variables["name"].([]any)[0].(string)
					for _, id := range r.vms[strings.ToLower(name)] {
						nodes = append(nodes, map[string]any{"id": id, "name": name,
							"effectiveSlaDomain": map[string]string{"id": "sla-1", "name": "z_Gold"}, "slaAssignment": "Direct"})
					}
				}
				data = map[string]any{"hypervVirtualMachines": map[string]any{"nodes": nodes}}
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
		}
	}))
	t.Cleanup(r.srv.Close)
	return r
}

func (r *rsc) creds(id string) string {
	return fmt.Sprintf(`{"name":"svc","client_id":%q,"client_secret":"sec","access_token_uri":"%s/api/client_token"}`, id, r.srv.URL)
}

// rubrikServer configures the provider (offline, cluster mode) with an
// optional rubrik_credentials attribute and the given environment.
func rubrikServer(t *testing.T, attr string, env map[string]string) (tfprotov6.ProviderServer, *tfprotov6.GetProviderSchemaResponse) {
	t.Helper()
	clusterclient.ResetShared()
	oldRunner, oldEnv, oldSleep := newRunner, rubrikGetenv, rubrikSleep
	t.Cleanup(func() {
		newRunner, rubrikGetenv, rubrikSleep = oldRunner, oldEnv, oldSleep
		clusterclient.ResetShared()
	})
	newRunner = func(cluster.Config) clusterclient.NodeRunner { return &dsRunner{} }
	rubrikGetenv = func(k string) string { return env[k] }
	rubrikSleep = func(context.Context, time.Duration) {}
	ctx := context.Background()
	srv := providerserver.NewProtocol6(New("test")())()
	sch, err := srv.GetProviderSchema(ctx, &tfprotov6.GetProviderSchemaRequest{})
	if err != nil {
		t.Fatal(err)
	}
	str := tftypes.String
	set := map[string]tftypes.Value{
		"nodes":    tftypes.NewValue(tftypes.List{ElementType: str}, []tftypes.Value{tftypes.NewValue(str, "hv1.example.edu")}),
		"user":     tftypes.NewValue(str, "u"),
		"password": tftypes.NewValue(str, "p"),
		"tls_fingerprints": tftypes.NewValue(tftypes.Map{ElementType: str}, map[string]tftypes.Value{
			"hv1.example.edu": tftypes.NewValue(str, dsPin)}),
	}
	if attr != "" {
		set["rubrik_credentials"] = tftypes.NewValue(str, attr)
	}
	cfg := objectOf(t, sch.Provider.ValueType(), set)
	if cr, err := srv.ConfigureProvider(ctx, &tfprotov6.ConfigureProviderRequest{Config: dyn(t, cfg)}); err != nil || len(cr.Diagnostics) > 0 {
		t.Fatalf("configure must succeed offline without Rubrik credentials: %v %v", err, cr.Diagnostics)
	}
	return srv, sch
}

func vmCfg(name string, extra map[string]tftypes.Value) map[string]tftypes.Value {
	m := map[string]tftypes.Value{"name": tftypes.NewValue(tftypes.String, name)}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

func strV(s string) tftypes.Value { return tftypes.NewValue(tftypes.String, s) }

func attrStr(t *testing.T, attrs map[string]tftypes.Value, k string) string {
	t.Helper()
	var s string
	if err := attrs[k].As(&s); err != nil {
		t.Fatalf("%s: %v", k, err)
	}
	return s
}

func TestRubrikVMFoundAndOutputs(t *testing.T) {
	r := newRSC(t)
	r.vms["web01"] = []string{"obj-1"}
	srv, sch := rubrikServer(t, "", map[string]string{rubrik.EnvCredentials: r.creds("c1")})
	attrs, diags := readDS(t, srv, sch, "hyperv_rubrik_vm", vmCfg("WEB01", nil))
	if len(diags) > 0 {
		t.Fatal(diags[0].Summary, diags[0].Detail)
	}
	for k, want := range map[string]string{"id": "obj-1", "rsc_name": "WEB01", "effective_sla_domain_id": "sla-1",
		"effective_sla_domain_name": "z_Gold", "sla_assignment": "Direct"} {
		if got := attrStr(t, attrs, k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	if len(r.refreshed) != 0 {
		t.Error("no refresh when found")
	}
}

func TestRubrikVMRefreshThenFound(t *testing.T) {
	r := newRSC(t)
	r.vms["new01"], r.visibleAfter = []string{"obj-9"}, 3
	srv, sch := rubrikServer(t, "", map[string]string{rubrik.EnvCredentials: r.creds("c1")})
	attrs, diags := readDS(t, srv, sch, "hyperv_rubrik_vm", vmCfg("new01", map[string]tftypes.Value{"host": strV("hv1")}))
	if len(diags) > 0 {
		t.Fatal(diags[0].Summary, diags[0].Detail)
	}
	if attrStr(t, attrs, "id") != "obj-9" || len(r.refreshed) != 1 || r.refreshed[0] != "srv-1" || r.lookups != 4 {
		t.Errorf("id=%v refreshed=%v lookups=%d", attrs["id"], r.refreshed, r.lookups)
	}
}

func TestRubrikVMErrors(t *testing.T) {
	for _, tc := range []struct {
		name  string
		cfg   map[string]tftypes.Value
		setup func(*rsc)
		want  string
	}{
		{"timeout", vmCfg("new01", map[string]tftypes.Value{"host": strV("hv1"), "timeout": strV("1s")}),
			func(r *rsc) { r.visibleAfter = 1 << 30 }, "VM new01 not visible in Rubrik after host refresh of hv1"},
		{"host not registered", vmCfg("new01", map[string]tftypes.Value{"host": strV("hv9")}), nil, `"hv9" is not registered`},
		{"no host", vmCfg("new01", nil), nil, "no host was given to rescan"},
		{"refresh disabled", vmCfg("new01", map[string]tftypes.Value{"host": strV("hv1"), "refresh_if_missing": tftypes.NewValue(tftypes.Bool, false)}),
			nil, "refresh_if_missing is false"},
		{"ambiguous", vmCfg("dup", map[string]tftypes.Value{"host": strV("hv1")}),
			func(r *rsc) { r.vms["dup"] = []string{"a", "b"} }, "2 Hyper-V VMs named"},
		{"bad timeout", vmCfg("dup", map[string]tftypes.Value{"timeout": strV("soon")}), nil, "Invalid timeout"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRSC(t)
			if tc.setup != nil {
				tc.setup(r)
			}
			srv, sch := rubrikServer(t, "", map[string]string{rubrik.EnvCredentials: r.creds("c1")})
			_, diags := readDS(t, srv, sch, "hyperv_rubrik_vm", tc.cfg)
			if !hasDiag(diags, tfprotov6.DiagnosticSeverityError, tc.want) {
				t.Errorf("want %q, got %v", tc.want, diags)
			}
			if tc.name == "refresh disabled" && (len(r.refreshed) != 0 || r.tokens == 0) {
				t.Errorf("refreshed=%v", r.refreshed)
			}
		})
	}
}

func TestRubrikVMMissingCredentialsErrorsAtReadNotConfigure(t *testing.T) {
	// rubrikServer already asserts configure succeeds with no credentials.
	srv, sch := rubrikServer(t, "", nil)
	_, diags := readDS(t, srv, sch, "hyperv_rubrik_vm", vmCfg("x", nil))
	if !hasDiag(diags, tfprotov6.DiagnosticSeverityError, "RUBRIK_POLARIS_SERVICEACCOUNT_CREDENTIALS") {
		t.Errorf("diags %v", diags)
	}
}

func TestRubrikVMCredentialPrecedence(t *testing.T) {
	jsonRSC, fileRSC, attrRSC := newRSC(t), newRSC(t), newRSC(t)
	for _, r := range []*rsc{jsonRSC, fileRSC, attrRSC} {
		r.vms["web01"] = []string{"obj"}
	}
	file := filepath.Join(t.TempDir(), "sa.json")
	if err := os.WriteFile(file, []byte(fileRSC.creds("file")), 0o600); err != nil {
		t.Fatal(err)
	}
	read := func(attr string, env map[string]string) {
		srv, sch := rubrikServer(t, attr, env)
		if _, diags := readDS(t, srv, sch, "hyperv_rubrik_vm", vmCfg("web01", nil)); len(diags) > 0 {
			t.Fatal(diags[0].Summary, diags[0].Detail)
		}
	}
	// Env JSON beats env file.
	read("", map[string]string{rubrik.EnvCredentials: jsonRSC.creds("j"), rubrik.EnvFile: file})
	if jsonRSC.tokens != 1 || fileRSC.tokens != 0 {
		t.Errorf("json=%d file=%d", jsonRSC.tokens, fileRSC.tokens)
	}
	// Env file alone.
	read("", map[string]string{rubrik.EnvFile: file})
	if fileRSC.tokens != 1 {
		t.Errorf("file=%d", fileRSC.tokens)
	}
	// Provider attribute beats both.
	read(attrRSC.creds("a"), map[string]string{rubrik.EnvCredentials: jsonRSC.creds("j"), rubrik.EnvFile: file})
	if attrRSC.tokens != 1 || jsonRSC.tokens != 1 || fileRSC.tokens != 1 {
		t.Errorf("attr=%d json=%d file=%d", attrRSC.tokens, jsonRSC.tokens, fileRSC.tokens)
	}
}

func TestRubrikVMTokenExchangedOncePerProcess(t *testing.T) {
	r := newRSC(t)
	r.vms["a"], r.vms["b"] = []string{"1"}, []string{"2"}
	srv, sch := rubrikServer(t, "", map[string]string{rubrik.EnvCredentials: r.creds("c1")})
	var wg sync.WaitGroup
	for _, n := range []string{"a", "b", "a", "b"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, diags := readDS(t, srv, sch, "hyperv_rubrik_vm", vmCfg(n, nil)); len(diags) > 0 {
				t.Error(diags[0].Detail)
			}
		}()
	}
	wg.Wait()
	if r.tokens != 1 {
		t.Errorf("token exchanges = %d", r.tokens)
	}
}
