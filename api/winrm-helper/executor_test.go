package winrm_helper

import (
	"context"
	"errors"
	"strings"
	"testing"
	"text/template"

	"github.com/rcobb2/hyperv-cluster-provider/cluster"
)

type fakeInline struct {
	stdout, stderr     string
	err                error
	gotNode, gotScript string
}

func (f *fakeInline) RunInline(_ context.Context, node, script string) (string, string, error) {
	f.gotNode, f.gotScript = node, script
	return f.stdout, f.stderr, f.err
}

func TestExecutorSelection(t *testing.T) {
	if _, ok := (&ClientConfig{}).executor().(legacyExecutor); !ok {
		t.Fatal("nil Executor must select the legacy upload path")
	}
	in := &InlineExecutor{Node: "n"}
	if (&ClientConfig{Executor: in}).executor() != Executor(in) {
		t.Fatal("explicit Executor must be used")
	}
}

func TestRunScriptWithResultInline(t *testing.T) {
	f := &fakeInline{stdout: " {\"Exists\":true}\r\n"}
	c := &ClientConfig{Executor: &InlineExecutor{Node: "hv1", Runner: f}}
	var res struct{ Exists bool }
	big := template.Must(template.New("t").Parse(strings.Repeat("# pad\n", 5000) + "{{.}}"))
	if err := c.RunScriptWithResult(context.Background(), big, "X", &res); err != nil || !res.Exists {
		t.Fatalf("%+v %v", res, err)
	}
	if f.gotNode != "hv1" || !strings.HasSuffix(f.gotScript, "X") || len(f.gotScript) < 20000 {
		t.Fatalf("node %s, script %d bytes", f.gotNode, len(f.gotScript))
	}
}

func TestInlineExecutorErrorHandling(t *testing.T) {
	run := func(f *fakeInline) error {
		_, _, _, err := (&InlineExecutor{Node: "n", Runner: f}).Execute(context.Background(), "x")
		return err
	}
	if err := run(&fakeInline{stderr: "#< CLIXML\n<Objs><S S=\"warning\">careful</S></Objs>"}); err != nil {
		t.Fatalf("CLIXML warning is not a failure: %v", err)
	}
	if err := run(&fakeInline{stderr: "#< CLIXML\n<Objs><S S=\"Error\">boom</S></Objs>"}); !cluster.IsPSError(err) {
		t.Fatalf("CLIXML Error record must fail: %v", err)
	}
	if err := run(&fakeInline{err: &cluster.PSError{Node: "n", ExitCode: 1}}); !cluster.IsPSError(err) {
		t.Fatalf("exit code must fail: %v", err)
	}
	if err := run(&fakeInline{err: &cluster.ConnError{Node: "n", Err: errors.New("x")}}); !cluster.IsConnError(err) {
		t.Fatalf("conn error must pass through: %v", err)
	}
}
