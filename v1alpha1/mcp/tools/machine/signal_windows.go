// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

//go:build windows

package machine

import (
	"os"
	"syscall"
)

// Terminate ends the command whose subshell is pid. Windows has no SIGTERM
// and no process groups of the Unix kind to signal, so it is killed.
func Terminate(pid int) error {
	process, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return process.Kill()
}

// signalName is signal number n's name, as Windows has one.
func signalName(n int) string { return syscall.Signal(n).String() }
