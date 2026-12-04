//go:build unix

package hooks

import (
	"io/fs"
	"os"
	"os/exec"
	"syscall"

	"github.com/tunnel-pizza/tunneld/v1alpha1/util/procutil"
)

// session has cmd lead a session of its own, so ending it ends what it
// started.
func session(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true} }

// signal sends cmd's session SIGTERM, or SIGKILL when kill is set.
func signal(cmd *exec.Cmd, kill bool) error {
	sig := syscall.SIGTERM
	if kill {
		sig = syscall.SIGKILL
	}
	return procutil.SignalSession(cmd.Process, sig)
}

// exitCode is how a process ended: its code, or 128 plus the signal that
// ended it.
func exitCode(ps *os.ProcessState) int {
	if ws, ok := ps.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal())
	}
	return ps.ExitCode()
}

// executable is whether anyone may run the file.
func executable(info fs.FileInfo) bool { return info.Mode().Perm()&0o111 != 0 }
