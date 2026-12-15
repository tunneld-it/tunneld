// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2006 TunnelD Ltd

//go:build !windows

// Package procutil reaches the processes a program started: its session.
package procutil

import (
	"os"
	"syscall"

	"golang.org/x/sys/unix"
)

// SignalSession signals every process in p's session. Where the
// session cannot be listed, or the program does not lead one, it falls back
// to the program's group, and to the program alone if it does not lead a
// group either — a signal aimed at our own session or group would be aimed
// at us.
func SignalSession(p *os.Process, sig syscall.Signal) error {
	if sid, err := unix.Getsid(p.Pid); err == nil && sid == p.Pid {
		if pids, err := Session(sid); err == nil && len(pids) > 0 {
			for _, pid := range pids {
				_ = syscall.Kill(pid, sig)
			}
			return nil
		}
	}
	if pgid, err := syscall.Getpgid(p.Pid); err == nil && pgid == p.Pid {
		return syscall.Kill(-p.Pid, sig)
	}
	return p.Signal(sig)
}
