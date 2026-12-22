package clusterclient

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"

	"github.com/rcobb2/hyperv-cluster-provider/cluster"
)

// VhdAttachments implements Ext. Like the MAC scan it asks every Up member in
// parallel, and for the same reason an Up member that cannot be read (failed
// call, unreachable earlier in the run, skipped for a missing pin) is an
// error: the disk could be attached to one of its VMs, so "not attached"
// cannot be claimed.
func (cc *ClusterClient) VhdAttachments(ctx context.Context, path string) ([]cluster.VhdAttachment, error) {
	if err := cc.ready(ctx); err != nil {
		return nil, err
	}
	script, err := cluster.ScriptVhdAttachments(path)
	if err != nil {
		return nil, err
	}
	var problems []string
	for _, m := range cc.opts.Members.Unusable {
		if m.Up {
			problems = append(problems, m.FQDN+" (skipped: no tls_fingerprints pin)")
		}
	}
	var ups []cluster.Member
	for _, m := range cc.opts.Members.All {
		if m.Up {
			ups = append(ups, m)
		}
	}
	type res struct {
		atts []cluster.VhdAttachment
		err  error
	}
	rs := make([]res, len(ups))
	var wg sync.WaitGroup
	for i, m := range ups {
		if cc.opts.Cluster.IsDead(m.FQDN) {
			rs[i].err = errors.New("unreachable earlier in this run")
			continue
		}
		wg.Add(1)
		go func(i int, node string) {
			defer wg.Done()
			out, err := cc.opts.Cluster.On(ctx, node, script)
			if err == nil {
				rs[i].atts, err = cluster.ParseVhdAttachments(out)
			}
			cc.noteConn(node, err)
			rs[i].err = err
		}(i, m.FQDN)
	}
	wg.Wait()
	var all []cluster.VhdAttachment
	for i, r := range rs {
		if r.err != nil {
			problems = append(problems, fmt.Sprintf("%s (%v)", ups[i].FQDN, r.err))
			continue
		}
		for _, a := range r.atts {
			a.Node = strings.ToUpper(ups[i].Name)
			all = append(all, a)
		}
	}
	if len(problems) > 0 {
		return nil, fmt.Errorf("cannot confirm that %s is not attached to a VM because these Up cluster members could not be read: %s", path, strings.Join(problems, "; "))
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].Node != all[j].Node {
			return all[i].Node < all[j].Node
		}
		return all[i].VM < all[j].VM
	})
	return all, nil
}
