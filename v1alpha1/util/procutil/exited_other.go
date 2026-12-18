// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

//go:build !linux && !darwin

package procutil

import (
	"errors"
	"os"
	"syscall"
)

// Exited is whether process pid has ended, as far as a signal of 0 can tell:
// here a zombie still counts as running.
func Exited(pid int) bool {
	process, err := os.FindProcess(pid)
	if err != nil {
		return true
	}
	err = process.Signal(syscall.Signal(0))
	return errors.Is(err, os.ErrProcessDone) || errors.Is(err, syscall.ESRCH)
}
