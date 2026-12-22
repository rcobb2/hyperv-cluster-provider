package winrm_helper

import (
	"context"
	"errors"

	"github.com/masterzen/winrm"

	"github.com/rcobb2/hyperv-cluster-provider/cluster"
	"github.com/rcobb2/hyperv-cluster-provider/powershell"
)

// Executor runs one rendered PowerShell script and returns its output. It is
// the seam behind RunScriptWithResult / RunFireAndForgetScript. A non-nil err
// means the script failed (connection, non-zero exit, or stderr errors).
type Executor interface {
	Execute(ctx context.Context, script string) (exitStatus int, stdout, stderr string, err error)
}

// legacyExecutor is the upstream behaviour: borrow a pooled WinRM client,
// upload a .ps1 in chunks, run it (optionally via an elevated scheduled
// task), delete it. Used in single-host mode, unchanged.
type legacyExecutor struct{ c *ClientConfig }

func (e legacyExecutor) Execute(ctx context.Context, script string) (int, string, string, error) {
	c := e.c
	winrmClient, err := c.WinRmClientPool.BorrowObject(ctx)
	if err != nil {
		return 0, "", "", err
	}
	exitStatus, stdout, stderr, err := powershell.RunPowershell(winrmClient.(*winrm.Client), c.ElevatedUser, c.ElevatedPassword, c.Vars, script)
	err2 := c.WinRmClientPool.ReturnObject(ctx, winrmClient)
	if err != nil {
		return exitStatus, stdout, stderr, err
	}
	return exitStatus, stdout, stderr, err2
}

// InlineRunner runs a script on a node with the script on stdin
// (*cluster.WinRMRunner implements it).
type InlineRunner interface {
	RunInline(ctx context.Context, node, script string) (stdout, stderr string, err error)
}

// InlineExecutor is the cluster-mode executor: no file upload and no
// scheduled task. The full script goes to one fixed node over stdin of a
// `powershell -EncodedCommand <bootstrap>` process, so script size is not
// limited by the command line. Elevation settings are ignored.
type InlineExecutor struct {
	Node   string
	Runner InlineRunner
}

func (e *InlineExecutor) Execute(ctx context.Context, script string) (int, string, string, error) {
	stdout, stderr, err := e.Runner.RunInline(ctx, e.Node, script)
	if err != nil {
		if pe, ok := asPSError(err); ok {
			return pe.ExitCode, stdout, stderr, err
		}
		return 0, stdout, stderr, err
	}
	// Exit 0: only CLIXML Error records (or plain stderr text) are failures;
	// warnings/progress records are not.
	if cluster.StderrIsError(stderr) {
		return 0, stdout, stderr, &cluster.PSError{Node: e.Node, Stderr: stderr, Stdout: stdout}
	}
	return 0, stdout, stderr, nil
}

func asPSError(err error) (*cluster.PSError, bool) {
	var pe *cluster.PSError
	return pe, errors.As(err, &pe)
}
