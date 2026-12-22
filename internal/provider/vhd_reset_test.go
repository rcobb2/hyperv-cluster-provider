package provider

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/hashicorp/terraform-plugin-sdk/v2/helper/schema"

	"github.com/rcobb2/hyperv-cluster-provider/api"
	"github.com/rcobb2/hyperv-cluster-provider/cluster"
)

const resetTestPath = `C:\CSV\Vol1\web01\web01.vhdx`

// resetFake records the VHD create path in order. The embedded sdFake supplies
// VhdAttachments (cluster mode); GetVhd returns an empty disk for the read.
type resetFake struct {
	*sdFake
	resetErr error
}

func (f *resetFake) VhdExists(context.Context, string) (api.VhdExists, error) {
	f.rec("VhdExists")
	return api.VhdExists{}, nil
}
func (f *resetFake) CreateOrUpdateVhd(context.Context, string, string, string, int, api.VhdType, string, uint64, uint32, uint32, uint32) error {
	f.rec("CreateOrUpdateVhd")
	return nil
}
func (f *resetFake) ResizeVhd(context.Context, string, uint64) error {
	f.rec("ResizeVhd")
	return nil
}
func (f *resetFake) GetVhd(context.Context, string) (api.Vhd, error) {
	f.rec("GetVhd")
	return api.Vhd{Path: resetTestPath}, nil
}
func (f *resetFake) ResetVhdDiskIdentifier(context.Context, string) error {
	f.rec("ResetVhdDiskIdentifier")
	return f.resetErr
}

func createVhd(t *testing.T, f *resetFake, reset bool) (*schema.ResourceData, error) {
	t.Helper()
	r := resourceHyperVVhd()
	d := schema.TestResourceDataRaw(t, r.Schema, map[string]interface{}{
		"path":                  resetTestPath,
		"size":                  1073741824,
		"reset_disk_identifier": reset,
	})
	diags := r.CreateContext(context.Background(), d, f)
	if diags.HasError() {
		return d, errors.New(diags[0].Summary)
	}
	return d, nil
}

func TestVhdCreateResetRunsAfterCreateAndSetsId(t *testing.T) {
	f := &resetFake{sdFake: &sdFake{}}
	d, err := createVhd(t, f, true)
	if err != nil {
		t.Fatal(err)
	}
	want := "CreateOrUpdateVhd,ResizeVhd,VhdAttachments,ResetVhdDiskIdentifier,GetVhd"
	if got := f.order(); got != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
	if d.Id() != resetTestPath {
		t.Fatalf("id = %q", d.Id())
	}
}

func TestVhdCreateResetRefusedWhenAttachedKeepsIdSoItTaints(t *testing.T) {
	f := &resetFake{sdFake: &sdFake{atts: []cluster.VhdAttachment{{VM: "web01", State: "Running", Node: "HV2"}}}}
	d, err := createVhd(t, f, true)
	if err == nil || !strings.Contains(err.Error(), `"web01"`) || !strings.Contains(err.Error(), "HV2") {
		t.Fatalf("got %v", err)
	}
	if strings.Contains(f.order(), "ResetVhdDiskIdentifier") {
		t.Fatal("reset an attached disk")
	}
	if d.Id() != resetTestPath {
		t.Fatalf("id not set before the reset, the disk would be orphaned: %q", d.Id())
	}
}

func TestVhdCreateResetFailureKeepsId(t *testing.T) {
	f := &resetFake{sdFake: &sdFake{}, resetErr: errors.New("Set-VHD failed")}
	d, err := createVhd(t, f, true)
	if err == nil || !strings.Contains(err.Error(), "Set-VHD failed") {
		t.Fatalf("got %v", err)
	}
	if d.Id() != resetTestPath {
		t.Fatalf("id = %q", d.Id())
	}
}

func TestVhdCreateResetNotRunWhenFalse(t *testing.T) {
	f := &resetFake{sdFake: &sdFake{}}
	if _, err := createVhd(t, f, false); err != nil {
		t.Fatal(err)
	}
	if got := f.order(); strings.Contains(got, "ResetVhdDiskIdentifier") || strings.Contains(got, "VhdAttachments") {
		t.Fatalf("got %s", got)
	}
}

func TestVhdResetDiskIdentifierCreateOnly(t *testing.T) {
	r := resourceHyperVVhd()
	s := r.Schema["reset_disk_identifier"]
	if s.ForceNew || s.Computed {
		t.Fatal("must not be ForceNew or Computed")
	}
	st := stateFor(t, r, resetTestPath, vhdRawPath(), map[string]string{"vhd_type": "Dynamic", "size": "1073741824"})
	// Existing disk (imported, reset flag left false in state): turning it on or
	// off plans nothing.
	for _, v := range []bool{true, false} {
		assertNoDiff(t, r, st, map[string]interface{}{"path": resetTestPath, "size": 1073741824, "reset_disk_identifier": v})
	}
	// On create it is part of the diff.
	d := diffOf(t, r, nil, map[string]interface{}{"path": resetTestPath, "reset_disk_identifier": true})
	if d == nil || d.Attributes["reset_disk_identifier"] == nil {
		t.Fatalf("reset_disk_identifier must be present on create: %+v", d)
	}
}

func vhdRawPath() map[string]interface{} { return map[string]interface{}{"path": resetTestPath} }
