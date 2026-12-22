package clusterclient

import (
	"context"
	"errors"
	"testing"
)

func TestLazyInitOnceErrorCachedAndNoEarlyContact(t *testing.T) {
	n := 0
	cc := NewLazy(func(context.Context) (Options, []string, error) {
		n++
		return Options{}, nil, errors.New("boom")
	})
	if n != 0 {
		t.Fatal("constructing must not run discovery")
	}
	if got := cc.GetNoVmFirmwares(context.Background()); got == nil || n != 0 {
		t.Fatal("pure method must not trigger discovery")
	}
	for i := 0; i < 3; i++ {
		if _, err := cc.GetVmStatus(context.Background(), "vm1"); err == nil || err.Error() != "cluster discovery: boom" {
			t.Fatalf("call %d: %v", i, err)
		}
	}
	if _, err := cc.PlanCreation(context.Background(), "vm1", nil, nil); err == nil {
		t.Fatal("ext call must return the cached error")
	}
	if n != 1 {
		t.Fatalf("discovery ran %d times, want 1", n)
	}
}

func TestLazyWarningsHandedOutOnce(t *testing.T) {
	e := newEnv(t, map[string][]string{"hv1.test": {"a"}}, nil)
	cc := NewLazy(func(context.Context) (Options, []string, error) { return e.cc.opts, []string{"member x skipped"}, nil })
	if _, err := cc.GetVmStatus(context.Background(), "a"); err != nil {
		t.Fatal(err)
	}
	if w := cc.TakeWarnings(); len(w) != 1 || w[0] != "member x skipped" {
		t.Fatalf("%v", w)
	}
	if w := cc.TakeWarnings(); len(w) != 0 {
		t.Fatalf("%v", w)
	}
}
