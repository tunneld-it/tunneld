// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2006 TunnelD Ltd

package procutil

import "golang.org/x/sys/unix"

// Session lists the processes in session sid: every process the system
// reports, asked for its session one at a time, since what the listing
// carries is a pointer to the session rather than its id.
func Session(sid int) ([]int, error) {
	procs, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return nil, err
	}
	var pids []int
	for _, p := range procs {
		pid := int(p.Proc.P_pid)
		if s, err := unix.Getsid(pid); err == nil && s == sid {
			pids = append(pids, pid)
		}
	}
	return pids, nil
}
