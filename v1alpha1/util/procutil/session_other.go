// SPDX-License-Identifier: GPL-2.0-or-later
// Copyright (C) 2026 TunnelD Ltd

//go:build !linux && !darwin

package procutil

import "errors"

// Session cannot list a session's processes here; a signal meant for one goes
// to the program's process group instead.
func Session(int) ([]int, error) { return nil, errors.ErrUnsupported }
