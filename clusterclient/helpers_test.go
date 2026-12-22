package clusterclient

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/rcobb2/hyperv-cluster-provider/api"
	"github.com/rcobb2/hyperv-cluster-provider/cluster"
)

type recorder struct {
	mu    sync.Mutex
	calls []string
}

func (r *recorder) add(node, method string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, node+":"+method)
}

func (r *recorder) take() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	c := r.calls
	r.calls = nil
	return c
}

// fakeRunner serves the inventory script per node and counts scans.
type fakeRunner struct {
	mu    sync.Mutex
	inv   map[string][]string // node -> VM names
	conn  map[string]bool     // node -> connection failure
	scans int
}

func (f *fakeRunner) Run(_ context.Context, node, script string) (string, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if script != ScriptInventory {
		return "", "", fmt.Errorf("unexpected script %q", script)
	}
	f.scans++
	if f.conn[node] {
		return "", "", &cluster.ConnError{Node: node, Err: fmt.Errorf("dial timeout")}
	}
	type vm struct{ Name, Id string }
	vms := []vm{}
	for _, n := range f.inv[node] {
		vms = append(vms, vm{n, "id-" + n})
	}
	b, _ := json.Marshal(vms)
	return string(b), "", nil
}

type env struct {
	cc  *ClusterClient
	run *fakeRunner
	rec *recorder
	cl  *cluster.Cluster
}

// newEnv builds three Up members hv1..hv3 (domain .test), plus optional down.
func newEnv(t *testing.T, inv map[string][]string, mutate func(*Options)) *env {
	t.Helper()
	run := &fakeRunner{inv: inv, conn: map[string]bool{}}
	rec := &recorder{}
	members := &cluster.Members{}
	clients := map[string]api.Client{}
	for _, n := range []string{"hv1.test", "hv2.test", "hv3.test"} {
		members.All = append(members.All, cluster.Member{Name: strings.TrimSuffix(n, ".test"), FQDN: n, Up: true})
		clients[n] = &fakeNode{name: n, rec: rec}
	}
	cl := cluster.New(run, members.UpNodes())
	opts := Options{Cluster: cl, Members: members, Clients: clients}
	if mutate != nil {
		mutate(&opts)
	}
	cc, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	return &env{cc: cc, run: run, rec: rec, cl: cl}
}
