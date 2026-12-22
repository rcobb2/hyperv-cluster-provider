package clusterclient

import (
	"sync"
	"testing"
	"time"

	"github.com/rcobb2/hyperv-cluster-provider/cluster"
)

func testCfg() ConnConfig {
	return ConnConfig{
		Seeds: []string{"hv1.test"}, User: "u", Password: "p", Port: 5986,
		Fingerprints: map[string]string{"hv1.test": "AA:BB"}, Timeout: 120 * time.Second,
	}
}

func TestSharedSameConfigSameInstance(t *testing.T) {
	ResetShared()
	built := 0
	mk := func(cluster.Config) NodeRunner { built++; return nil }
	a := Shared(testCfg(), mk)
	// Equivalent spelling: case, pin format, defaults left unset.
	c2 := testCfg()
	c2.Seeds = []string{"HV1.test"}
	c2.Fingerprints = map[string]string{"hv1.test": "aabb"}
	c2.Port, c2.Timeout = 0, 0
	b := Shared(c2, mk)
	if a != b || built != 1 {
		t.Fatalf("same effective config must share one instance (built %d)", built)
	}
}

func TestSharedDifferentConfigDifferentInstance(t *testing.T) {
	ResetShared()
	mk := func(cluster.Config) NodeRunner { return nil }
	base := Shared(testCfg(), mk)
	for name, mut := range map[string]func(*ConnConfig){
		"seeds":    func(c *ConnConfig) { c.Seeds = []string{"hv2.test"} },
		"user":     func(c *ConnConfig) { c.User = "v" },
		"password": func(c *ConnConfig) { c.Password = "q" },
		"port":     func(c *ConnConfig) { c.Port = 5985 },
		"insecure": func(c *ConnConfig) { c.Insecure = true },
		"pins":     func(c *ConnConfig) { c.Fingerprints = map[string]string{"hv1.test": "cc"} },
		"timeout":  func(c *ConnConfig) { c.Timeout = time.Second },
	} {
		c := testCfg()
		mut(&c)
		if Shared(c, mk) == base {
			t.Errorf("changing %s must give a different instance", name)
		}
	}
}

func TestKeyDoesNotContainPassword(t *testing.T) {
	c := testCfg()
	c.Password = "hunter2-secret"
	if k := c.Key(); len(k) != 64 || contains(k, c.Password) {
		t.Fatalf("key %q", k)
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

func TestSharedConcurrent(t *testing.T) {
	ResetShared()
	var mu sync.Mutex
	built := 0
	mk := func(cluster.Config) NodeRunner { mu.Lock(); built++; mu.Unlock(); return nil }
	var wg sync.WaitGroup
	got := make([]*ClusterClient, 32)
	for i := range got {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			c := testCfg()
			if i%2 == 1 {
				c.User = "other"
			}
			got[i] = Shared(c, mk)
		}(i)
	}
	wg.Wait()
	for i := range got {
		if got[i] != got[i%2] {
			t.Fatalf("goroutine %d got a different instance", i)
		}
	}
	if got[0] == got[1] || built != 2 {
		t.Fatalf("want 2 instances, built %d", built)
	}
}
