package clusterclient

import (
	"context"
	"fmt"

	pool "github.com/jolestar/go-commons-pool/v2"
	"github.com/masterzen/winrm"

	"github.com/rcobb2/hyperv-cluster-provider/api"
	hyperv_winrm "github.com/rcobb2/hyperv-cluster-provider/api/hyperv-winrm"
	winrm_helper "github.com/rcobb2/hyperv-cluster-provider/api/winrm-helper"
	"github.com/rcobb2/hyperv-cluster-provider/cluster"
)

// NodeRunner is what Setup needs from the transport: scripts via the cluster
// Runner interface, stdin-fed inline scripts, and the raw pinned client for
// file transfer. *cluster.WinRMRunner implements it.
type NodeRunner interface {
	cluster.Runner
	winrm_helper.InlineRunner
	Client(node string) (*winrm.Client, error)
}

// NewNodeClient returns the upstream hyperv-winrm client bound to one node:
// scripts run inline (no upload) through that node's pinned connection; the
// pool is kept only for the upstream file-transfer calls (ISO upload,
// FileExists, ...).
func NewNodeClient(r NodeRunner, node string) api.Client {
	ctx := context.Background()
	factory := pool.NewPooledObjectFactorySimple(func(context.Context) (interface{}, error) {
		return r.Client(node)
	})
	p := pool.NewObjectPoolWithDefaultConfig(ctx, factory)
	p.Config.BlockWhenExhausted = true
	p.Config.MinIdle = 0
	p.Config.MaxIdle = 2
	p.Config.MaxTotal = 5
	return &hyperv_winrm.ClientConfig{WinRmClient: &winrm_helper.ClientConfig{
		WinRmClientPool: p,
		Executor:        &winrm_helper.InlineExecutor{Node: node, Runner: r},
	}}
}

// SetupConfig is the input to Setup.
type SetupConfig struct {
	Seeds        []string
	Fingerprints map[string]string
	Insecure     bool
	CATrusted    bool // a CA is configured: members without a pin are kept (the transport verifies their chain)
	Runner       NodeRunner
}

// Setup discovers the members through the first reachable seed and builds the
// Options for a ClusterClient (one inline-executor client per member) plus the
// cluster.Cluster (over Up members, for cluster-wide scripts). Warnings are
// for the provider to surface as diagnostics. It contacts hosts; use NewLazy
// to defer that to the first operation.
func Setup(ctx context.Context, cfg SetupConfig) (Options, []string, error) {
	members, err := cluster.Discover(ctx, cfg.Runner, cfg.Seeds, cfg.Fingerprints, cfg.Insecure || cfg.CATrusted)
	if err != nil {
		return Options{}, nil, err
	}
	nodes := members.UpNodes()
	if len(nodes) == 0 {
		return Options{}, nil, fmt.Errorf("no cluster member is in State Up (members: %v)", members.Reachable())
	}
	clients := map[string]api.Client{}
	for _, m := range members.All {
		clients[m.FQDN] = NewNodeClient(cfg.Runner, m.FQDN)
	}
	return Options{Cluster: cluster.New(cfg.Runner, nodes), Members: members, Clients: clients}, members.Warnings, nil
}

// NewLazyClient is NewLazy over Setup: nothing is contacted until the first
// operation that needs a host.
func NewLazyClient(cfg SetupConfig) *ClusterClient {
	return NewLazy(func(ctx context.Context) (Options, []string, error) { return Setup(ctx, cfg) })
}
