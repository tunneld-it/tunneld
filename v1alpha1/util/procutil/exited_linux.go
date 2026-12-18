// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

package procutil

import (
	"bytes"
	"os"
	"strconv"
)

// Exited is whether process pid has ended: gone, or a zombie its parent has
// not yet collected, which a signal of 0 still reaches.
func Exited(pid int) bool {
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return true
	}
	end := bytes.LastIndexByte(stat, ')')
	if end < 0 || end+2 >= len(stat) {
		return true
	}
	state := stat[end+2]
	return state == 'Z' || state == 'X'
}
