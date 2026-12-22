package cluster

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// Member is a cluster node found by Discover.
type Member struct {
	Name string // short name as reported by Get-ClusterNode
	FQDN string // dial name: short name + the seeds' domain suffix
	Up   bool   // State == Up
}

// Members is the discovered membership, in Get-ClusterNode order.
type Members struct {
	All      []Member
	Warnings []string // members skipped (no pin) etc.
	// Unusable are members we will not connect to (no pin). They are kept so
	// "VM not found" can never be concluded while an Up member was not
	// checked: a VM hosted there would otherwise look absent and Terraform
	// would plan to recreate it.
	Unusable []Member
}

// Reachable returns the dial names of all members (Up or not) that are
// usable (pinned), in order. Used for inventory scans.
func (m *Members) Reachable() []string {
	out := make([]string, 0, len(m.All))
	for _, x := range m.All {
		out = append(out, x.FQDN)
	}
	return out
}

// UpNodes returns the dial names of members in State Up, in order.
func (m *Members) UpNodes() []string {
	var out []string
	for _, x := range m.All {
		if x.Up {
			out = append(out, x.FQDN)
		}
	}
	return out
}

// ScriptListNodes lists cluster nodes. No -Cluster: runs on the node's own
// cluster. State is stringified so JSON carries "Up", not an enum number.
const ScriptListNodes = "$ErrorActionPreference='Stop';$ProgressPreference='SilentlyContinue'\n" +
	"ConvertTo-Json -Compress -InputObject @(Get-ClusterNode | Select-Object Name, @{n='State';e={[string]$_.State}})"

// DomainSuffix returns the ".domain" part of the first seed that is an FQDN
// (e.g. ".example.com"), or "".
func DomainSuffix(seeds []string) string {
	for _, s := range seeds {
		if i := strings.IndexByte(s, '.'); i > 0 {
			return s[i:]
		}
	}
	return ""
}

// Discover runs Get-ClusterNode through the first reachable seed and derives
// the members. A member with no pin in pins is skipped with a warning unless
// insecure (fail closed, consistent with the pinning transport).
func Discover(ctx context.Context, r Runner, seeds []string, pins map[string]string, insecure bool) (*Members, error) {
	out, err := New(r, seeds).Any(ctx, ScriptListNodes)
	if err != nil {
		return nil, fmt.Errorf("cluster member discovery: %w", err)
	}
	return ParseMembers(out, seeds, pins, insecure)
}

// ParseMembers converts Get-ClusterNode JSON (array, or a single object) into
// Members. Split from Discover for testing.
func ParseMembers(stdout string, seeds []string, pins map[string]string, insecure bool) (*Members, error) {
	var raw json.RawMessage
	if err := ParseJSON(stdout, &raw); err != nil {
		return nil, err
	}
	type node struct {
		Name  string `json:"Name"`
		State string `json:"State"`
	}
	var nodes []node
	if len(raw) > 0 && raw[0] == '{' {
		var n node
		if err := json.Unmarshal(raw, &n); err != nil {
			return nil, err
		}
		nodes = []node{n}
	} else if err := json.Unmarshal(raw, &nodes); err != nil {
		return nil, fmt.Errorf("parsing Get-ClusterNode output: %w", err)
	}
	suffix := DomainSuffix(seeds)
	m := &Members{}
	for _, n := range nodes {
		if err := ValidateNodeName(n.Name); err != nil {
			return nil, fmt.Errorf("Get-ClusterNode returned %w", err)
		}
		fqdn := n.Name + suffix
		for _, s := range seeds { // a seed with the same short name wins verbatim
			if strings.EqualFold(strings.SplitN(s, ".", 2)[0], n.Name) {
				fqdn = s
				break
			}
		}
		if !hasPin(pins, fqdn) && !insecure {
			m.Warnings = append(m.Warnings, fmt.Sprintf("cluster member %s skipped: no tls_fingerprints pin (set one, or insecure = true)", fqdn))
			m.Unusable = append(m.Unusable, Member{Name: n.Name, FQDN: fqdn, Up: strings.EqualFold(n.State, "Up")})
			continue
		}
		m.All = append(m.All, Member{Name: n.Name, FQDN: fqdn, Up: strings.EqualFold(n.State, "Up")})
	}
	if len(m.All) == 0 {
		return nil, fmt.Errorf("cluster discovery found no usable members (%d skipped)", len(m.Warnings))
	}
	return m, nil
}

func hasPin(pins map[string]string, node string) bool {
	for k := range pins {
		if strings.EqualFold(k, node) {
			return true
		}
	}
	return false
}
