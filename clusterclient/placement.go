package clusterclient

import (
	"hash/fnv"
	"log"
	"sort"
	"strings"
)

// PlacementChoice is the outcome of ChooseNode.
type PlacementChoice struct {
	Node string // short name, upper case
	// AllAvoided is set when every candidate hosts an avoided VM, so the
	// anti-affinity wish could not be honoured.
	AllAvoided bool
	// Hashed is set when the node came from the name hash rather than from a
	// preferred owner.
	Hashed bool
}

// StableHash is the placement hash: FNV-1a (32-bit) of the lower-cased VM
// name. It is deterministic across runs, platforms and Go versions.
func StableHash(vmName string) uint32 {
	h := fnv.New32a()
	_, _ = h.Write([]byte(strings.ToLower(vmName)))
	return h.Sum32()
}

// ChooseNode picks the creation host, as short upper-case node names.
//
//  1. preferred (in order): the first entry that is among candidates (Up and
//     reachable members) and not in avoid.
//  2. Otherwise the pool is the candidates not in avoid and, when preferred
//     is non-empty, additionally narrowed to preferred entries first; a VM
//     whose preferred owners are all unavailable falls through to any eligible
//     candidate. The node is pool[StableHash(name) mod len(pool)] with pool
//     sorted by name, so the choice does not depend on discovery order.
//  3. If every candidate is avoided: the first eligible preferred entry
//     ignoring avoid, else the first candidate in the given order; a warning
//     is logged and AllAvoided is set.
//
// candidates must already be filtered to Up, reachable members, in member
// order. ok is false when there are no candidates.
func ChooseNode(vmName string, preferred, candidates []string, avoid map[string]bool) (PlacementChoice, bool) {
	cand := make([]string, 0, len(candidates))
	isCand := map[string]bool{}
	for _, c := range candidates {
		u := strings.ToUpper(c)
		cand = append(cand, u)
		isCand[u] = true
	}
	if len(cand) == 0 {
		return PlacementChoice{}, false
	}
	av := map[string]bool{}
	for k, v := range avoid {
		if v {
			av[strings.ToUpper(k)] = true
		}
	}
	for _, p := range preferred {
		u := strings.ToUpper(p)
		if isCand[u] && !av[u] {
			return PlacementChoice{Node: u}, true
		}
	}
	var pool []string
	for _, c := range cand {
		if !av[c] {
			pool = append(pool, c)
		}
	}
	if len(pool) == 0 {
		log.Printf("[WARN][hyperv] every candidate node hosts a VM from avoid_hosts_of for %q; placing on the first Up node anyway", vmName)
		for _, p := range preferred {
			if u := strings.ToUpper(p); isCand[u] {
				return PlacementChoice{Node: u, AllAvoided: true}, true
			}
		}
		return PlacementChoice{Node: cand[0], AllAvoided: true}, true
	}
	sort.Strings(pool)
	return PlacementChoice{Node: pool[int(StableHash(vmName)%uint32(len(pool)))], Hashed: true}, true
}
