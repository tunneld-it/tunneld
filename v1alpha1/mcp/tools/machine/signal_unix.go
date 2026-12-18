// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

//go:build !windows

package machine

import (
	"os"
	"syscall"

	"github.com/tunneld-it/tunneld/v1alpha1/util/procutil"
	"golang.org/x/sys/unix"
)

// Terminate asks the command whose subshell is pid to end, SIGTERM to its
// job's process group, which the subshell leads, so what it started ends
// with it.
func Terminate(pid int) error {
	process, err := os.FindProcess(pid)
	if err != nil {
		return err
	}
	return procutil.SignalSession(process, syscall.SIGTERM)
}

// signalName is signal number n's name, as OpenCode gives it: SIGTERM.
func signalName(n int) string {
	if name := unix.SignalName(syscall.Signal(n)); name != "" {
		return name
	}
	return syscall.Signal(n).String()
}
