package clusterclient

import (
	"errors"
	"fmt"
	"sync"

	"github.com/rcobb2/hyperv-cluster-provider/cluster"
)

// MacAllocator hands out static MAC addresses from a host's dynamic pool.
//
// Algorithm: the search starts at pool.Min + StableHash(vmName) mod size and
// walks forward (wrapping once) to the first address that is neither in the
// scanned set (MACs of every NIC on every Up member, read once per run) nor in
// the allocated set (MACs this provider run already handed out). The hash
// start spreads allocations over the pool so they rarely sit where Hyper-V's
// own sequential dynamic allocator will walk next, and keeps the result
// deterministic for a given name and cluster state. A mutex makes concurrent
// allocations in one apply collide-free.
type MacAllocator struct {
	mu        sync.Mutex
	scanned   map[string]bool
	allocated map[string]bool
}

// NewMacAllocator returns an allocator over the scanned MACs (12 upper-case hex).
func NewMacAllocator(scanned []string) *MacAllocator {
	a := &MacAllocator{scanned: map[string]bool{}, allocated: map[string]bool{}}
	for _, m := range scanned {
		a.scanned[cluster.NormalizeMAC(m)] = true
	}
	return a
}

// Allocate returns a free MAC (12 upper-case hex digits) from pool.
func (a *MacAllocator) Allocate(vmName string, pool cluster.MacPool) (string, error) {
	if pool.Max < pool.Min {
		return "", errors.New("empty MAC pool")
	}
	size := pool.Max - pool.Min + 1
	start := uint64(StableHash(vmName)) % size
	a.mu.Lock()
	defer a.mu.Unlock()
	for i := uint64(0); i < size; i++ {
		mac := cluster.FormatMAC(pool.Min + (start+i)%size)
		if !a.scanned[mac] && !a.allocated[mac] {
			a.allocated[mac] = true
			return mac, nil
		}
	}
	return "", fmt.Errorf("MAC pool %s-%s is exhausted", cluster.FormatMAC(pool.Min), cluster.FormatMAC(pool.Max))
}

// Release forgets an allocation (used when a create fails before the MAC is
// applied).
func (a *MacAllocator) Release(mac string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.allocated, cluster.NormalizeMAC(mac))
}
