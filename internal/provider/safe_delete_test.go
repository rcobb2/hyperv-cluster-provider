package provider

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"

	"github.com/rcobb2/hyperv-cluster-provider/api"
	"github.com/rcobb2/hyperv-cluster-provider/cluster"
	"github.com/rcobb2/hyperv-cluster-provider/clusterclient"
)

func init() {
	safeDeleteSleep = func(context.Context, time.Duration) {}
}

// sdFake is a cluster-mode client for the delete paths: it records calls in
// order and models a VM that lingers for `lingers` VmExists polls after
// Remove-VM.
type sdFake struct {
	clusterclient.Ext
	calls   []string
	state   string
	exists  bool
	lingers int
	polls   int
	atts    []cluster.VhdAttachment
	attsErr error
	vhdErr  error
}

func (f *sdFake) rec(s string)  { f.calls = append(f.calls, s) }
func (f *sdFake) order() string { return strings.Join(f.calls, ",") }

func (f *sdFake) RemoveRole(context.Context, string) error { f.rec("RemoveRole"); return nil }
func (f *sdFake) PowerState(context.Context, string) (string, bool, error) {
	f.rec("PowerState:" + f.state)
	return f.state, f.exists, nil
}
func (f *sdFake) StopVM(_ context.Context, _ string, timeout int) error {
	f.rec("StopVM")
	f.state = "Off"
	return nil
}
func (f *sdFake) DeleteVm(context.Context, string) error {
	f.rec("DeleteVm")
	return nil
}
func (f *sdFake) VmExists(context.Context, string) (api.VmExists, error) {
	f.rec("VmExists")
	f.polls++
	if f.polls > f.lingers {
		f.exists = false
	}
	return api.VmExists{Exists: f.exists}, nil
}
func (f *sdFake) VhdAttachments(context.Context, string) ([]cluster.VhdAttachment, error) {
	f.rec("VhdAttachments")
	return f.atts, f.attsErr
}
func (f *sdFake) DeleteVhd(context.Context, string) error {
	f.rec("DeleteVhd")
	return f.vhdErr
}

func TestSafeDeleteClusterStopsThenDeletesThenWaitsUntilGone(t *testing.T) {
	f := &sdFake{state: "Running", exists: true, lingers: 2}
	if err := safeDeleteVm(context.Background(), f, "vm1", 30, 5); err != nil {
		t.Fatal(err)
	}
	want := "RemoveRole,PowerState:Running,StopVM,PowerState:Off,DeleteVm,VmExists,VmExists,VmExists"
	if got := f.order(); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestSafeDeleteClusterSkipsStopWhenOffAndWhenGone(t *testing.T) {
	f := &sdFake{state: "Off", exists: true}
	if err := safeDeleteVm(context.Background(), f, "vm1", 30, 5); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(f.order(), "StopVM") {
		t.Fatalf("stopped an Off VM: %s", f.order())
	}
	g := &sdFake{exists: false}
	if err := safeDeleteVm(context.Background(), g, "vm1", 30, 5); err != nil || strings.Contains(g.order(), "DeleteVm") {
		t.Fatalf("already-gone VM: %v %s", err, g.order())
	}
}

func TestSafeDeleteErrorsWhenVmNeverGoes(t *testing.T) {
	f := &sdFake{state: "Off", exists: true, lingers: 1000}
	err := safeDeleteVm(context.Background(), f, "vm1", 10, 5)
	if err == nil || !strings.Contains(err.Error(), "still exists") {
		t.Fatalf("got %v", err)
	}
	if f.polls != 3 { // timeout/poll + 1 attempts
		t.Fatalf("polled %d times", f.polls)
	}
}

// ---- single-host mode ---------------------------------------------------------

type sdSingle struct {
	api.Client
	calls   []string
	stopErr error
	stayOn  bool // UpdateVmStatus "succeeds" but the VM is not Off
	state   api.VmState
	exists  bool
}

func (s *sdSingle) UpdateVmStatus(context.Context, string, uint32, uint32, api.VmState) error {
	s.calls = append(s.calls, "Status:Off")
	if s.stopErr == nil && !s.stayOn {
		s.state = api.VmState_Off
	}
	return s.stopErr
}
func (s *sdSingle) GetVmStatus(context.Context, string) (api.VmStatus, error) {
	return api.VmStatus{State: s.state}, nil
}
func (s *sdSingle) DeleteVm(context.Context, string) error {
	s.calls = append(s.calls, "DeleteVm")
	s.exists = false
	return nil
}
func (s *sdSingle) VmExists(context.Context, string) (api.VmExists, error) {
	return api.VmExists{Exists: s.exists}, nil
}

type sdSingleWithTurnOff struct{ *sdSingle }

func (s sdSingleWithTurnOff) TurnOffVm(context.Context, string) error {
	s.calls = append(s.calls, "TurnOff")
	return nil
}

func TestSafeDeleteSingleHostGracefulStopHasNoFallback(t *testing.T) {
	s := &sdSingle{state: api.VmState_Running, exists: true}
	if err := safeDeleteVm(context.Background(), sdSingleWithTurnOff{s}, "vm1", 30, 5); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(s.calls, ","); got != "Status:Off,DeleteVm" {
		t.Fatal(got)
	}
}

func TestSafeDeleteSingleHostTurnOffFallbackOrder(t *testing.T) {
	for name, s := range map[string]*sdSingle{
		"stop failed":     {state: api.VmState_Running, exists: true, stopErr: errors.New("timeout")},
		"stop left it on": {state: api.VmState_Running, exists: true, stayOn: true},
	} {
		if err := safeDeleteVm(context.Background(), sdSingleWithTurnOff{s}, "vm1", 30, 5); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := strings.Join(s.calls, ","); got != "Status:Off,TurnOff,DeleteVm" {
			t.Fatalf("%s: %s", name, got)
		}
	}
}

func TestSafeDeleteSingleHostWithoutTurnOffReturnsStopError(t *testing.T) {
	s := &sdSingle{state: api.VmState_Running, exists: true, stopErr: errors.New("boom")}
	if err := safeDeleteVm(context.Background(), s, "vm1", 30, 5); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("got %v", err)
	}
	if strings.Contains(strings.Join(s.calls, ","), "DeleteVm") {
		t.Fatal("deleted a VM that could not be stopped")
	}
}

// ---- hyperv_vhd delete ----------------------------------------------------------

func deleteVhd(t *testing.T, f *sdFake) error {
	t.Helper()
	r := resourceHyperVVhd()
	d := schema.TestResourceDataRaw(t, r.Schema, map[string]interface{}{"path": `C:\CSV\Vol1\web01\web01.vhdx`})
	d.SetId(`C:\CSV\Vol1\web01\web01.vhdx`)
	diags := r.DeleteContext(context.Background(), d, f)
	if diags.HasError() {
		return errors.New(diags[0].Summary)
	}
	return nil
}

func TestVhdDeleteRefusedWhenAttachedToRunningVm(t *testing.T) {
	f := &sdFake{atts: []cluster.VhdAttachment{{VM: "web01", State: "Running", Node: "HV2"}}}
	err := deleteVhd(t, f)
	if err == nil || !strings.Contains(err.Error(), `"web01"`) || !strings.Contains(err.Error(), "HV2") || !strings.Contains(err.Error(), "Running") {
		t.Fatalf("got %v", err)
	}
	if strings.Contains(f.order(), "DeleteVhd") {
		t.Fatal("deleted a disk in use")
	}
}

func TestVhdDeleteRefusedWhenAttachedToOffVm(t *testing.T) {
	f := &sdFake{atts: []cluster.VhdAttachment{{VM: "web01", State: "Off", Node: "HV1"}}}
	err := deleteVhd(t, f)
	if err == nil || !strings.Contains(err.Error(), "still exists") || !strings.Contains(err.Error(), "HV1") {
		t.Fatalf("got %v", err)
	}
	if strings.Contains(f.order(), "DeleteVhd") {
		t.Fatal("deleted a disk that belongs to an existing VM")
	}
}

func TestVhdDeleteRefusedWhenAnUpMemberCannotBeRead(t *testing.T) {
	f := &sdFake{attsErr: errors.New("hv3.test (dial timeout)")}
	if err := deleteVhd(t, f); err == nil || !strings.Contains(err.Error(), "hv3.test") {
		t.Fatalf("got %v", err)
	}
	if strings.Contains(f.order(), "DeleteVhd") {
		t.Fatal("deleted a disk although a member could not be read")
	}
}

func TestVhdDeleteProceedsWhenUnattached(t *testing.T) {
	f := &sdFake{}
	if err := deleteVhd(t, f); err != nil {
		t.Fatal(err)
	}
	if got := f.order(); got != "VhdAttachments,DeleteVhd" {
		t.Fatal(got)
	}
}
