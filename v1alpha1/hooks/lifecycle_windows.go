package hooks

import (
	"io/fs"
	"os"
	"os/exec"
)

// session leaves cmd as it is: Windows has no sessions to lead.
func session(*exec.Cmd) {}

// signal ends cmd itself, whichever is asked: Windows has no SIGTERM.
func signal(cmd *exec.Cmd, _ bool) error { return cmd.Process.Kill() }

// exitCode is how a process ended.
func exitCode(ps *os.ProcessState) int { return ps.ExitCode() }

// executable is true: Windows keeps no bit for it.
func executable(fs.FileInfo) bool { return true }
