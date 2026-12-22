package provider

import (
	"context"
	"strings"
	"testing"

	"github.com/masterzen/winrm"

	"github.com/rcobb2/hyperv-cluster-provider/api"
	hyperv_winrm "github.com/rcobb2/hyperv-cluster-provider/api/hyperv-winrm"
	winrm_helper "github.com/rcobb2/hyperv-cluster-provider/api/winrm-helper"
	"github.com/rcobb2/hyperv-cluster-provider/cluster"
	"github.com/rcobb2/hyperv-cluster-provider/clusterclient"
)

const testPin = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

type fakeNodeRunner struct{ nodesJSON string }

func (f fakeNodeRunner) Run(_ context.Context, _, script string) (string, string, error) {
	return f.nodesJSON, "", nil
}
func (f fakeNodeRunner) RunInline(context.Context, string, string) (string, string, error) {
	return "", "", nil
}
func (f fakeNodeRunner) Client(string) (*winrm.Client, error) { return nil, nil }

func executorOf(t *testing.T, c api.Client) winrm_helper.Executor {
	t.Helper()
	hc, ok := c.(*hyperv_winrm.ClientConfig)
	if !ok {
		t.Fatalf("node client is %T", c)
	}
	return hc.WinRmClient.(*winrm_helper.ClientConfig).Executor
}

func TestSingleHostModeUsesLegacyExecutor(t *testing.T) {
	cfg := &Config{Host: "127.0.0.1", Port: 5986, HTTPS: true, User: "u", Timeout: "30s"}
	if cfg.ClusterMode() {
		t.Fatal("no nodes -> single-host mode")
	}
	c, err := cfg.Client()
	if err != nil {
		t.Fatal(err)
	}
	if executorOf(t, c) != nil {
		t.Fatal("single-host mode must keep the legacy executor (nil Executor)")
	}
}

func TestClusterModeUsesInlineExecutorPerNode(t *testing.T) {
	clusterclient.ResetShared()
	old := newClusterRunner
	defer func() { newClusterRunner = old }()
	newClusterRunner = func(cluster.Config) clusterclient.NodeRunner {
		return fakeNodeRunner{`[{"Name":"hv-a","State":"Up"},{"Name":"hv-b","State":"Down"},{"Name":"hv-c","State":"Up"}]`}
	}
	cfg := &Config{
		Nodes: []string{"hv-a.example.edu"}, HTTPS: true, User: "u", Password: "p", ScriptPath: "C:/custom/%RAND%.cmd",
		TLSFingerprints: map[string]string{"hv-a.example.edu": testPin, "hv-b.example.edu": testPin},
	}
	if !cfg.ClusterMode() {
		t.Fatal("nodes set -> cluster mode")
	}
	c, warnings, err := cfg.ClusterClient(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	cc, ok := c.(*clusterclient.ClusterClient)
	if !ok {
		t.Fatalf("got %T", c)
	}
	// Lazy: only the config warning so far; discovery has not run.
	if len(warnings) != 1 || len(cc.TakeWarnings()) != 0 {
		t.Fatalf("config warnings %v", warnings)
	}
	members := cc.Members().All
	if len(members) != 2 || members[0].FQDN != "hv-a.example.edu" || members[1].FQDN != "hv-b.example.edu" || members[1].Up {
		t.Fatalf("members %+v", members)
	}
	for _, m := range members {
		ex, ok := executorOf(t, cc.NodeClient(m.FQDN)).(*winrm_helper.InlineExecutor)
		if !ok || ex.Node != m.FQDN {
			t.Fatalf("%s: executor %T", m.FQDN, ex)
		}
	}
	// hv-c has no pin: skipped, warned by discovery (handed out once).
	if w := cc.TakeWarnings(); len(w) != 1 || !strings.Contains(w[0], "hv-c") {
		t.Fatalf("discovery warnings %v", w)
	}
	if w := cc.TakeWarnings(); len(w) != 0 {
		t.Fatalf("warnings must be handed out once, got %v", w)
	}
}

func TestClusterModeRequiresHTTPS(t *testing.T) {
	if _, _, err := (&Config{Nodes: []string{"a"}, HTTPS: false}).ClusterClient(context.Background()); err == nil {
		t.Fatal("https=false must be rejected in cluster mode")
	}
}
