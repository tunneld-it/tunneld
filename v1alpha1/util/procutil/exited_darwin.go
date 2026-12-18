// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

package procutil

import "golang.org/x/sys/unix"

// szomb is a process's state once it has exited and is waiting for its parent
// to collect it, <sys/proc.h>'s SZOMB.
const szomb = 5

// Exited is whether process pid has ended: gone, or a zombie its parent has
// not yet collected, which a signal of 0 still reaches.
func Exited(pid int) bool {
	process, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	return err != nil || process.Proc.P_pid != int32(pid) || process.Proc.P_stat == szomb
}
