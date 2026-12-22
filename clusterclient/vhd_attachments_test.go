package clusterclient

import (
	"strings"
	"testing"

	"github.com/rcobb2/hyperv-cluster-provider/cluster"
)

const testVhd = `C:\ClusterStorage\Vol1\web01\web01.vhdx`

func attachmentRunner(hits map[string]string) func(node, script string) (string, bool) {
	return func(node, script string) (string, bool) {
		if !strings.Contains(script, "Get-VMHardDiskDrive") {
			return "", false
		}
		if h, ok := hits[node]; ok {
			return h, true
		}
		return `[]`, true
	}
}

func TestVhdAttachmentsScansEveryUpMemberAndNamesNode(t *testing.T) {
	cc, run, _ := newExtEnv(t, func(r *scriptedRunner, _ *Options) {
		r.extra = attachmentRunner(map[string]string{"hv2.test": `[{"vm":"web01","state":"Running"}]`})
	})
	atts, err := cc.VhdAttachments(ctx, testVhd)
	if err != nil {
		t.Fatal(err)
	}
	if len(atts) != 1 || atts[0].VM != "web01" || atts[0].Node != "HV2" || atts[0].State != "Running" {
		t.Fatalf("%+v", atts)
	}
	if got := len(run.find("Get-VMHardDiskDrive")); got != 3 {
		t.Fatalf("asked %d members, want all 3 Up members", got)
	}
}

func TestVhdAttachmentsNoneIsEmpty(t *testing.T) {
	cc, _, _ := newExtEnv(t, func(r *scriptedRunner, _ *Options) { r.extra = attachmentRunner(nil) })
	atts, err := cc.VhdAttachments(ctx, testVhd)
	if err != nil || len(atts) != 0 {
		t.Fatalf("%+v %v", atts, err)
	}
}

// An Up member that cannot be read makes the answer unknowable: error, never
// "not attached".
func TestVhdAttachmentsErrorWhenAnUpMemberCannotBeRead(t *testing.T) {
	cc, run, _ := newExtEnv(t, func(r *scriptedRunner, _ *Options) { r.extra = attachmentRunner(nil) })
	run.failS["Get-VMHardDiskDrive"] = "hv3.test"
	_, err := cc.VhdAttachments(ctx, testVhd)
	if err == nil || !strings.Contains(err.Error(), "hv3.test") {
		t.Fatalf("expected an error naming hv3.test, got %v", err)
	}
}

func TestVhdAttachmentsErrorForUnpinnedUpMember(t *testing.T) {
	cc, _, _ := newExtEnv(t, func(r *scriptedRunner, o *Options) {
		r.extra = attachmentRunner(nil)
		o.Members.Unusable = []cluster.Member{{Name: "HV9", FQDN: "hv9.test", Up: true}}
	})
	if _, err := cc.VhdAttachments(ctx, testVhd); err == nil || !strings.Contains(err.Error(), "hv9.test") {
		t.Fatalf("got %v", err)
	}
}
