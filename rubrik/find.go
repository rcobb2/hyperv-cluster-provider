package rubrik

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// Finder looks a VM up in RSC, optionally rescanning its host first when a
// brand-new VM is not yet in the inventory.
type Finder struct {
	C *Client
	// Sleep waits d or until ctx is done; tests inject a fake. Nil sleeps for real.
	Sleep func(ctx context.Context, d time.Duration)
	// Now is the clock for the timeout; nil is time.Now.
	Now func() time.Time
	// Warn, when set, receives non-fatal problems (a failed host rescan).
	Warn func(format string, args ...any)
}

// A failed rescan is retried this many more times while polling (RSC has
// answered refreshHypervServer with a transient internal error).
const refreshRetries = 2

// Poll backoff: 5s, doubling to a 60s cap.
const (
	pollStart = 5 * time.Second
	pollMax   = 60 * time.Second
)

func (f *Finder) sleep(ctx context.Context, d time.Duration) {
	if f.Sleep != nil {
		f.Sleep(ctx, d)
		return
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
	case <-ctx.Done():
	}
}

func (f *Finder) now() time.Time {
	if f.Now != nil {
		return f.Now()
	}
	return time.Now()
}

func shortName(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if i := strings.IndexByte(s, '.'); i >= 0 {
		s = s[:i]
	}
	return s
}

// hostMatches accepts a short name or FQDN on either side.
func hostMatches(a, b string) bool {
	return strings.EqualFold(a, b) || shortName(a) == shortName(b)
}

func (f *Finder) lookup(ctx context.Context, name, host string) (*VM, error) {
	vms, err := f.C.LookupVMs(ctx, name)
	if err != nil {
		return nil, err
	}
	switch len(vms) {
	case 0:
		return nil, nil
	case 1:
		return &vms[0], nil
	}
	ids := make([]string, len(vms))
	for i, v := range vms {
		ids[i] = fmt.Sprintf("%s (%s)", v.Name, v.ID)
	}
	// RSC's VM node exposes no usable host field in the verified query, so
	// host cannot disambiguate.
	return nil, fmt.Errorf("Rubrik has %d Hyper-V VMs named %q: %s; the name must be unique in RSC",
		len(vms), name, strings.Join(ids, ", "))
}

// Find returns the VM named name. When it is missing and refresh is true, the
// Hyper-V server matching host is rescanned and the lookup is polled with
// backoff until the VM appears or timeout elapses.
func (f *Finder) Find(ctx context.Context, name, host string, refresh bool, timeout time.Duration) (*VM, error) {
	vm, err := f.lookup(ctx, name, host)
	if err != nil || vm != nil {
		return vm, err
	}
	if !refresh {
		return nil, fmt.Errorf("VM %q not found in Rubrik (refresh_if_missing is false)", name)
	}
	if strings.TrimSpace(host) == "" {
		return nil, fmt.Errorf("VM %q not found in Rubrik and no host was given to rescan; set `host` (e.g. hyperv_machine_instance.<name>.host)", name)
	}
	servers, err := f.C.ListHypervServers(ctx)
	if err != nil {
		return nil, err
	}
	var srv *Named
	var known []string
	for i := range servers {
		known = append(known, servers[i].Name)
		if srv == nil && hostMatches(servers[i].Name, host) {
			srv = &servers[i]
		}
	}
	if srv == nil {
		return nil, fmt.Errorf("Hyper-V host %q is not registered in Rubrik (registered: %s)", host, strings.Join(known, ", "))
	}
	deadline := f.now().Add(timeout)
	// The rescan only speeds discovery up: a failure is retried a few times
	// while polling and reported, but only the timeout fails the lookup.
	var refreshErr error
	retries := refreshRetries
	rescan := func() {
		if refreshErr = f.C.RefreshHypervServer(ctx, srv.ID); refreshErr != nil && f.Warn != nil {
			f.Warn("Rubrik rescan of %s failed (will keep looking for %s): %v", srv.Name, name, refreshErr)
		}
	}
	rescan()
	wait := pollStart
	for {
		if vm, err = f.lookup(ctx, name, host); err != nil || vm != nil {
			return vm, err
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !f.now().Add(wait).Before(deadline) {
			msg := fmt.Sprintf("VM %s not visible in Rubrik after host refresh of %s (waited %s)", name, host, timeout)
			if refreshErr != nil {
				msg += fmt.Sprintf("; the last rescan failed: %v", refreshErr)
			}
			return nil, fmt.Errorf("%s", msg)
		}
		f.sleep(ctx, wait)
		if wait *= 2; wait > pollMax {
			wait = pollMax
		}
		if refreshErr != nil && retries > 0 {
			retries--
			rescan()
		}
	}
}
